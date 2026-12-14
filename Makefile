# onehop — build, test, cross-compile.
#
# Targets that matter:
#   make test          hermetic unit tests (no core, no network)
#   make dist          static linux-amd64 + linux-arm64 binaries in dist/
#   make core          fetch and gzip mihomo cores into coreassets/
#   make dist-bundled  single-file binaries that carry their own core
#   make integration   run the tests that need a real mihomo

SHELL      := /bin/sh
BINARY     := onehop
DIST       := dist
CMD        := ./cmd/onehop
VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.1.0)

# Core used when bundling. Override with make CORE_VERSION=vX.Y.Z.
CORE_VERSION ?= v1.19.35
CORE_MODULE  := github.com/metacubex/mihomo@$(CORE_VERSION)
COREDIR      := internal/backend/mihomo/coreassets
BUNDLE_TAG   := onehop_bundled

LDFLAGS := -s -w -X main.version=$(VERSION)
GOFLAGS := -trimpath

.PHONY: all test vet fmt build dist dist-bundled core clean integration clean-cores

all: test dist

test:
	go test ./... -count=1

# Tests that spawn a real mihomo. Looks for bin/mihomo first, then $HOME/.local/bin.
integration:
	@if [ -z "$$MIHOMO_TEST_BIN" ] && [ -x ./bin/mihomo ]; then \
		MIHOMO_TEST_BIN=$$(pwd)/bin/mihomo go test ./internal/backend/mihomo/ -count=1 -v; \
	else \
		go test ./internal/backend/mihomo/ -count=1 -v; \
	fi

vet:
	go vet ./...

fmt:
	gofmt -l -w .

build:
	CGO_ENABLED=0 go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BINARY) $(CMD)

dist: dist-linux-amd64 dist-linux-arm64

dist-linux-amd64:
	@mkdir -p $(DIST)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY)-linux-amd64 $(CMD)

dist-linux-arm64:
	@mkdir -p $(DIST)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY)-linux-arm64 $(CMD)

# Fetch each architecture's mihomo and store it gzipped, ready to be embedded.
core:
	@mkdir -p $(COREDIR)
	@./scripts/fetch-core.sh $(CORE_VERSION) amd64 $(COREDIR)/mihomo-linux-amd64.gz
	@./scripts/fetch-core.sh $(CORE_VERSION) arm64 $(COREDIR)/mihomo-linux-arm64.gz

# Self-contained builds: one file per architecture, no host mihomo needed.
dist-bundled: core
	@mkdir -p $(DIST)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build $(GOFLAGS) -tags $(BUNDLE_TAG) -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY)-linux-amd64-bundled $(CMD)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build $(GOFLAGS) -tags $(BUNDLE_TAG) -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY)-linux-arm64-bundled $(CMD)

clean:
	rm -rf $(DIST) $(BINARY)

clean-cores:
	rm -rf $(COREDIR)
