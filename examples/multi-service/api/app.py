import json, os
from http.server import BaseHTTPRequestHandler, HTTPServer

PORT = int(os.environ.get("PORT", "8000"))
VERSION = os.environ.get("APP_VERSION", "a")


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/version":
            payload = {"service": "api", "version": VERSION}
        elif self.path == "/health":
            payload = {"service": "api", "status": "ok"}
        else:
            payload = {"service": "api", "status": "ok", "path": self.path}
        body = json.dumps(payload).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.send_header("X-App-Version", VERSION)
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, fmt, *args):
        print("%s - %s" % (self.address_string(), fmt % args), flush=True)


HTTPServer(("0.0.0.0", PORT), Handler).serve_forever()
