"""Application that listens somewhere other than the port the image declares."""

from fastapi import FastAPI

app = FastAPI(title="port-mismatch")


@app.get("/")
def index():
    return {"status": "ok", "listening": 8080}


@app.get("/api/health")
def health():
    return {"status": "ok"}
