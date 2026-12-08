"""Minimal API used by the monorepo regression scenario.

When STATIC_DIR is set (the generated multi-stage image provides it), the built
frontend is served from the same container, so the UI and the API share an
origin.
"""

import os
from pathlib import Path

from fastapi import FastAPI
from fastapi.responses import FileResponse
from fastapi.staticfiles import StaticFiles

app = FastAPI(title="monorepo-split")


@app.get("/api/health")
def health():
    return {"status": "ok"}


@app.get("/api/greet")
def greet(name: str = "world"):
    return {"message": f"hello {name}", "service": "backend"}


STATIC_DIR = os.environ.get("STATIC_DIR", "")
if STATIC_DIR and Path(STATIC_DIR).is_dir():
    _index = Path(STATIC_DIR) / "index.html"

    @app.get("/")
    def index_page():
        return FileResponse(_index)

    app.mount(
        "/assets",
        StaticFiles(directory=str(Path(STATIC_DIR) / "assets"), check_dir=False),
        name="assets",
    )
