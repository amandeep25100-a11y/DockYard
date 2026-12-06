# go-api

Minimal Go service used to demonstrate Dockyard. Builds with the generated Go
Dockerfile (multi-stage, non-root). Endpoints:

- `/` service metadata (version, uptime)
- `/version` machine-readable version
- `/healthz` readiness probe
- `/work?ms=250` real CPU-bound work for the resource-monitoring demo
