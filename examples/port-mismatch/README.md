# port-mismatch

The container really starts, but on `8080` while the image declares `EXPOSE 8000`
and the project's build configuration says `8000`. Every health probe is refused
until the port is corrected.

Expected DIR behaviour:

1. `HEALTH_CHECKING` fails with `connection_refused`.
2. The container's own log line `Uvicorn running on http://0.0.0.0:8080` is
   captured as evidence.
3. `Diagnose` classifies `wrong_port`; `remediate.Propose` proposes
   `container_port_corrected` (automatic: the evidence is the process's own
   listen address).
4. The repair is applied, the container is recreated on the corrected port and
   health verification passes.

Nothing is guessed: without that log line the port is never changed and the
deployment asks for intervention instead.
