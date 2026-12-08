# monorepo-split

A fixture that reproduces the layout that originally broke Dockyard's
deployment: **no build definition at the repository root**, a Python API in
`backend/` and a Node frontend in `frontend/`.

It is used by the deployment-intelligence regression scenario and by the
integration demo. Nothing here is specific to Dockyard: the detector finds the
two services from their manifests, derives the build and runtime commands, and
proposes a configuration that serves the compiled frontend and the API from one
container.

```
monorepo-split/
  backend/
    requirements.txt        fastapi, uvicorn
    app/main.py             FastAPI app, /api/health, serves STATIC_DIR if set
  frontend/
    package.json            "build": "node build.mjs"
    package-lock.json       empty lockfile so `npm ci` works offline
    build.mjs               writes dist/index.html from src/index.html
    src/index.html          calls /api/greet
```

The API mounts `STATIC_DIR` at `/` when the environment variable is set, which
is exactly what the generated multi-stage Dockerfile provides.
