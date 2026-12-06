# Demonstration scenarios

`scripts/demo.sh` drives a live Dockyard instance through the six scenarios below
and **asserts** on observed state; it exits non-zero if any expectation fails. The
captured console output of the last run is [demo-output.txt](demo-output.txt). This
document explains what each assertion actually proves and what it does not.

Prerequisites: the stack from `scripts/dev.sh` is running, the demo operator
account exists, and `examples/go-api` is a Git repository (bootstrap creates it).

| Scenario | What the script does | What was observed |
|---|---|---|
| **A. Successful deployment** | Queues a deployment of `master`, polls until `RUNNING`, requests `/version` through the edge | Deployment reached `RUNNING` in 9 s (warm cache), edge returned HTTP 200 with `2.0.0` |
| **B. Failed build** | Commits a real syntax error on branch `broken-build`, deploys that branch, then checks the live deployment | Deployment reached `FAILED` in 6 s; build log contained `undefined: handleRequest`; previous deployment stayed `RUNNING`; edge still served `2.0.0` |
| **C. Container crash** | `docker kill`s the container of the live deployment, waits for detection | Deployment became `FAILED` with `container exited with code 137`; edge returned `503` (not a 200, not a proxy crash); container row marked unhealthy |
| **D. Rollback** | Rolls back to the earliest superseded deployment with an image | New deployment reached `RUNNING` in 3 s, served `1.0.0`, and recorded `rollback_of` pointing at the source deployment; no rebuild |
| **E. Concurrent deployment** | Fires three deployments within 16 ms | All three settled; exactly **one** ended `RUNNING`, the others `SUPERSEDED`; build 6.2–7.2 s, deploy 146–184 ms; the database invariant (partial unique index) held |
| **F. Resource monitoring** | Sends 24 concurrent CPU-bound requests (`/work?ms=800`) and reads stored samples | 24 requests completed; a 10 s sample recorded 3.05 % CPU for the deployment in the latest run (9.36 % in an earlier run). This is an interval average while the 1-CPU container was busy |

## What these results do and do not show

- The build failure in B is the **Go compiler's own output**, persisted from the
  BuildKit stream; the script greps for the exact symbol. It is not a simulated
  failure state.
- C proves detection by the 10 s Docker inspection loop and the edge's health-aware
  routing. It does **not** prove restart-on-crash: the documented policy is
  `restart=no`, so a crash is reported as `FAILED`. This is deliberate and stated
  in the README.
- D proves traffic moved to a new container built from the **same image digest** as
  the earlier deployment. The served version changed from `2.0.0` to `1.0.0`,
  which is observable truth, not a state label.
- E proves the concurrency fix: before it, two deployments could both be `RUNNING`
  (the run that exposed the race is described in `CHANGELOG.md`). The assertion
  counts `RUNNING` rows through the API, not just local variables.
- F is a controlled workload, clearly separated from ordinary traffic: it hits
  `/work`, a CPU-bound demo endpoint. The recorded 3.05–9.36 % is a 10 s interval
  average that includes idle time before and after the burst; `docker stats`
  sampled during a shorter dedicated burst showed ~90 % of one core. The dashboard
  does not present the interval average as a peak.
- The script **modifies the example repository** (a 2.0.0 commit and a
  `broken-build` branch). This is intentional: the demonstration must use real
  commits. Re-running is supported; the commit step is skipped if `VERSION` is
  already `2.0.0`.

## Reproducing

```bash
./scripts/bootstrap.sh
./scripts/dev.sh            # in one terminal
./scripts/demo.sh           # in another
```

If the demo operator does not exist, the script registers it (only the first
account can register; set `DOCKYARD_ALLOW_REGISTRATION=true` beforehand on a
non-empty instance). Credentials come from `DEMO_EMAIL` / `DEMO_PASSWORD`, defaulting
to the local demo account used during development.
