"""Demo Python service for Dockyard (standard library only)."""

import json
import os
import socketserver
import time
from http.server import BaseHTTPRequestHandler

with open("VERSION", encoding="utf-8") as handle:
    VERSION = handle.read().strip()

STARTED = time.time()


class Handler(BaseHTTPRequestHandler):
    server_version = "dockyard-python-api/" + VERSION

    def do_GET(self):  # noqa: N802 - stdlib naming
        path = self.path.split("?", 1)[0]
        if path == "/healthz":
            return self._send(200, "ok\n", "text/plain")
        if path == "/version":
            return self._send(200, json.dumps({"service": "python-api", "version": VERSION}))
        if path == "/work":
            ms = 100
            if "ms=" in self.path:
                try:
                    ms = max(1, min(int(self.path.split("ms=", 1)[1].split("&", 1)[0]), 5000))
                except ValueError:
                    ms = 100
            deadline = time.time() + ms / 1000.0
            acc = 0
            while time.time() < deadline:
                acc += 1
            return self._send(200, json.dumps({"worked_ms": ms, "loops": acc}))
        return self._send(
            200,
            json.dumps(
                {
                    "service": "python-api",
                    "version": VERSION,
                    "uptime_seconds": int(time.time() - STARTED),
                    "python": os.sys.version.split()[0],
                }
            ),
        )

    def _send(self, status, body, content_type="application/json"):
        payload = body.encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def log_message(self, fmt, *args):  # keep container logs useful but quiet
        print("%s - %s" % (self.address_string(), fmt % args), flush=True)


class Server(socketserver.ThreadingTCPServer):
    allow_reuse_address = True
    daemon_threads = True


if __name__ == "__main__":
    port = int(os.environ.get("PORT", "8080"))
    print(f"python-api {VERSION} listening on :{port}", flush=True)
    with Server(("0.0.0.0", port), Handler) as httpd:
        httpd.serve_forever()
