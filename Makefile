# Dockyard development targets. The canonical setup remains scripts/bootstrap.sh.
GO ?= $(shell command -v go 2>/dev/null || echo .toolchain/go/bin/go)

.PHONY: help build test test-integration web fmt vet run demo clean

help:
	@echo "build             compile api, worker, proxy and loadtest"
	@echo "test              go test ./internal/..."
	@echo "test-integration  integration tests (needs DOCKYARD_TEST_DATABASE_URL)"
	@echo "web               typecheck and bundle the dashboard"
	@echo "fmt               gofmt the Go tree"
	@echo "vet               go vet ./..."
	@echo "run               start all three processes (scripts/dev.sh)"
	@echo "demo              run the end-to-end scenario script"

build:
	$(GO) build -o bin/dockyard-api ./cmd/dockyard-api
	$(GO) build -o bin/dockyard-worker ./cmd/dockyard-worker
	$(GO) build -o bin/dockyard-proxy ./cmd/dockyard-proxy
	$(GO) build -o bin/loadtest ./benchmarks/loadtest

test:
	$(GO) test ./internal/...

test-integration:
	@test -n "$(DOCKYARD_TEST_DATABASE_URL)" || (echo "set DOCKYARD_TEST_DATABASE_URL" >&2; exit 1)
	$(GO) test ./tests/integration/... -count=1

web:
	./scripts/build-web.sh

fmt:
	gofmt -w cmd internal tests benchmarks

vet:
	$(GO) vet ./...

run:
	./scripts/dev.sh

demo:
	./scripts/demo.sh

clean:
	rm -rf bin .run
