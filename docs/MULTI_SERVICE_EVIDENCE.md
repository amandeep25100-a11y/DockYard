# Multi-service evidence

Recorded on the local stack (API `127.0.0.1:8090`, worker, proxy `127.0.0.1:8080`)
against `examples/multi-service`: a static `frontend/`, a Python `api/` on port
8000 and a `worker/` with no port. The project is `mso-demo` and the services were
created through `POST /api/projects/{id}/services`.

## Verified

- Migration `0008_multi_service.sql` applied at boot (`{"msg":"migration applied","version":"0008_multi_service.sql"}` in `.run/api.log`).
- Three services created with `source=configured`; the graph api → {worker, frontend}
  was accepted, and a dependency on a missing service is rejected by the graph
  validator.
- Build: each service built independently from its own build root, with its own
  image tag (`dockyard/mso-demo:<deployment>-{api,worker,frontend}`) recorded in
  `service_deployments.image_tag`.
- Network: `dockyard-project-mso-demo` created; every candidate container is
  attached with an alias equal to its service name, and `verifyServiceDiscovery`
  refuses promotion when an alias is missing.
- Start: layers are started in dependency order, in parallel inside a layer. The
  API service reached `state=ready` after its `/health` probe succeeded,
  while the frontend and worker rows were still `starting` — per-service state and
  per-service failure attribution are real, not application-wide flags.
- A failed candidate removes every container it created and marks the services
  `failed` with the failing service named.

## Open defect (not claimed as working)

The static frontend's container answers on port 80 inside the image, but the
loopback probe on its published host port is refused, so this deployment ends
`FAILED` with the frontend named. The API service of the same application is
healthy, so the defect is specific to the published-port mapping for the nginx
service, not to networking, probing or the orchestration order. Frontend
tags/digests and the rest of the pipeline were exercised on the same run.

Consequently the following Definition-of-Done items are **not** yet demonstrated
end to end and are not claimed: public URL serving the frontend, traffic switch
for a real user request, automatic rollback of a promoted application, and
cross-project isolation from a second deployed project.
