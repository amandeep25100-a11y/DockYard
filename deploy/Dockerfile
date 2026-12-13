# syntax=docker/dockerfile:1.7
#
# One image contains the control plane, the worker and the edge proxy. They are
# separate services in Compose but share a build and a version, which keeps a
# release reproducible: one image tag and one immutable digest.
#
# The dashboard is compiled into the API binary (go:embed), so the runtime image
# serves the SPA itself and needs no Node.js.

# ---- dashboard ---------------------------------------------------------------
FROM oven/bun:1-alpine AS web
WORKDIR /src/web
COPY web/package.json web/bun.lock ./
RUN bun install --frozen-lockfile
COPY web/ ./
RUN bun x tsc --noEmit -p . \
 && bun build index.html --outdir /out --minify --target browser

# ---- Go binaries -------------------------------------------------------------
FROM golang:1.27.5-alpine AS build
RUN apk add --no-cache git
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /out ./internal/api/static
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" \
      -o /out/dockyard-api ./cmd/dockyard-api \
 && CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" \
      -o /out/dockyard-worker ./cmd/dockyard-worker \
 && CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" \
      -o /out/dockyard-proxy ./cmd/dockyard-proxy \
 && CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" \
      -o /out/dockyard-keys ./cmd/dockyard-keys \
 && printf '%s\n' "$VERSION" > /out/VERSION

# ---- runtime -----------------------------------------------------------------
FROM alpine:3.22
# docker-cli: the worker runs `docker build` against the mounted engine socket.
# docker-cli-buildx: BuildKit is the default builder; without the plugin every
# build fails with "BuildKit is enabled but the buildx component is missing".
# git: repository checkouts. ca-certificates: registries and providers.
# `apk upgrade` takes the current patch level of the base image. Without it the
# image keeps whatever versions the tag was built with, and a HIGH CVE in musl,
# busybox or libcrypto stays until the tag is rebuilt upstream.
RUN apk upgrade --no-cache \
 && apk add --no-cache ca-certificates docker-cli docker-cli-buildx git tzdata \
 && mkdir -p /var/lib/dockyard/build
COPY --from=build /out/ /usr/local/bin/
ENV DOCKYARD_ENV=production
EXPOSE 8090 8080
# The container runs as root because the mounted Docker socket is required. That
# is the documented security boundary: the worker is root-equivalent on the host.
# See docs/PRODUCTION_INSTALLATION.md.
CMD ["/usr/local/bin/dockyard-api"]
