# Benchmarks and measurements

Every number below was produced on the machine described here by running Dockyard
and its own tooling. Nothing is extrapolated, and no vendor or cloud figure is
reused. Raw commands are included so the run can be repeated.

## Environment

| Item | Value |
|---|---|
| CPU | Intel Core Ultra 7 155H, 22 logical CPUs |
| Memory | 14 GiB total (≈5 GiB available during the run) |
| Kernel | Linux 7.0.0-44-generic |
| Docker Engine | 29.9.2 |
| PostgreSQL | 16.16 (`postgres:16-alpine`, loopback `127.0.0.1:55432`) |
| Go | 1.27.4 at measurement time (the current `go.mod` requires Go 1.27.5) |
| Bun | 1.4.2 (dashboard bundle only) |
| Dockyard | 3 processes: API, worker, proxy; 1 worker with 2 build slots |
| Application under test | `examples/go-api` (example module declares Go 1.23), static binary, 1 CPU / 512 MiB limits |

The database, proxy, API, worker and application container all share this host.
Latency figures are therefore **loopback** figures with a warm page cache; they are
not a claim about a network deployment, another machine or TLS.

## Methodology

`benchmarks/loadtest` is a dependency-free Go load generator. It keeps `c`
connections hot, issues `n` GET requests, records each observed latency, and
reports p50/p95/p99/max plus throughput over the whole run. No warm-up requests are
discarded; each run is short and executed twice, with the second run reported (the
first showed the same shape).

```bash
go build -o bin/loadtest ./benchmarks/loadtest

# application through the edge proxy
./bin/loadtest -url http://127.0.0.1:8080/version -host go-api.localhost -n 3000 -c 32

# control-plane liveness endpoint
./bin/loadtest -url http://127.0.0.1:8090/api/health -host "" -n 3000 -c 32

# authenticated dashboard query (reads several tables)
./bin/loadtest -url http://127.0.0.1:8090/api/overview -host "" -n 600 -c 16 \
  -cookie "dockyard_session=<session token>"
```

## Results: HTTP

| Target | Requests | Concurrency | Throughput | p50 | p95 | p99 | Max | Failures |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| Edge proxy → `GET /version` | 3000 | 32 | 13,401 req/s | 1.37 ms | 3.24 ms | 40.99 ms | 45.18 ms | 0 |
| API `GET /api/health` | 3000 | 32 | 14,451 req/s | 2.13 ms | 2.82 ms | 4.28 ms | 11.16 ms | 0 |
| API `GET /api/overview` (auth, DB) | 600 | 16 | 13,596 req/s | 1.13 ms | 1.61 ms | 1.88 ms | 2.32 ms | 0 |

The edge p99 is dominated by Go's client-side connection setup/GC tail; the median
is ~1.4 ms including the proxy hop, the container hop and the JSON response. The
authenticated overview query is fast because PostgreSQL is local and the working
set is tiny (one project in this database); this is a small-instance measurement,
not a claim about a database with thousands of projects.

## Results: deployment pipeline

Measured from `deployments` timestamps of real runs (27 builds, 23 successful
promotions) after the warm Docker/BuildKit cache was populated. The first build of
the Go example took ~48 s because it pulled the `golang` base image; cache-warm
builds do not.

| Phase | Samples | Median | p95 | Notes |
|---|---:|---:|---:|---|
| Queue wait (`created_at → build_started_at`) | 23 | 1.64 s avg | 10.33 s max | Worker polls every 1.5 s; 2 build slots |
| Image build (`BUILDING`) | 27 | 6.34 s | — | Max 48.4 s = cold base-image pull |
| Promotion (`STARTING → RUNNING`) | 23 | 159 ms | 185 ms | Container start, HTTP health probe, route switch |
| Health probe latency | 110 | 0.65 ms avg | 69 ms max | Loopback HTTP GET `/healthz` |
| Rollback (no rebuild) | 1 | ~3 s end-to-end | — | Includes API queue + container start + probe |

Concurrent deploys (scenario E) with three requests issued within 16 ms: all three
built, exactly one ended `RUNNING`, one was `SUPERSEDED`, and the reported build
times were 6.2–7.2 s with deploy phases of 146–184 ms.

## Resource overhead

Idle, with one application deployed and one request stream:

| Process | RSS |
|---|---:|
| `dockyard-api` (with embedded dashboard) | 148.3 MiB |
| `dockyard-worker` | 18.1 MiB |
| `dockyard-proxy` | 17.9 MiB |
| Application container (idle) | 2.53 MiB of 512 MiB limit |

Under a controlled CPU-bound workload (24 concurrent requests to `/work?ms=800`,
1 CPU limit), the container's CPU measured by `docker stats` was **89.75 %** of one
core. Dockyard's stored 10-second samples recorded a **3.05–9.36 %** interval
average across runs, because each 10 s window also contains idle time before and
after the workload; the sample is an interval average, not an instantaneous peak.
The dashboard labels the sampling interval next to the metric.

## What was not measured

- **Log streaming latency.** SSE delivery is real but no end-to-end timestamp
  measurement was made; it is therefore not reported.
- **Disk I/O and build-cache growth.** Not instrumented.
- **Multi-node scheduling, autoscaling, sustained load over hours.** Not
  implemented / not run.
- **TLS termination.** Not implemented.
- **Cold-start from a clean image registry** beyond the one 48 s observation.

These are listed as limitations rather than estimated.
