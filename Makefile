GO         ?= go
PKG        ?= ./...
BIN        ?= lipstick
CLI        ?= ./apps/cli
COVER      ?= coverage.out
VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || printf dev)
COMMIT     ?= $(shell git rev-parse --short HEAD 2>/dev/null || printf none)
BUILD_DATE ?= $(shell git log -1 --format=%cI 2>/dev/null || printf unknown)
LDFLAGS    ?= -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(BUILD_DATE)
GORELEASER ?= goreleaser
# golangci-lint is usually installed via `go install`, which lands in
# GOPATH/bin — not always on PATH. The lint recipe resolves PATH first and
# falls back to $(go env GOPATH)/bin. (Portable across GNU and BSD make.)
LINT    = golangci-lint

.PHONY: all build test test-race cover vet lint fmt fmt-check tidy clean ci help modelgw modelgw-build dist release-check

all: fmt-check vet test build

help:
	@echo "build         compile $(BIN) from $(CLI) with build metadata"
	@echo "test          run unit tests"
	@echo "test-race     run tests with the race detector"
	@echo "cover         run tests and write $(COVER), then summarize"
	@echo "vet           go vet"
	@echo "fmt           gofmt -w the tree"
	@echo "fmt-check     fail if any file is not gofmt'd"
	@echo "tidy          go mod tidy + verify no diff"
	@echo "lint          $(LINT) (errcheck/govet/staticcheck/... + gofmt/goimports)"
	@echo "arch          architecture assertions (composition root, core purity, layering)"
	@echo "ci            fmt-check + tidy + vet + lint + test-race + build + modelgw"
	@echo "modelgw       test + build the model gateway (separate module, ADR-0005)"
	@echo "dist          build all release archives in dist/ (snapshot, no publish)"
	@echo "release-check validate .goreleaser.yaml"
	@echo "clean         remove build, coverage and release output"

build:
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) $(CLI)

dist:
	$(GORELEASER) release --snapshot --clean

release-check:
	$(GORELEASER) check

test:
	$(GO) test $(PKG)

test-race:
	$(GO) test -race -count=1 $(PKG)

cover:
	$(GO) test -coverprofile=$(COVER) -covermode=atomic $(PKG)
	$(GO) tool cover -func=$(COVER) | tail -1

vet:
	$(GO) vet $(PKG)

# Architecture rules that no compiler enforces: one composition root, pure
# contract packages, no framework -> delivery imports (internal/archtest).
arch:
	$(GO) test ./internal/archtest/

lint:
	@bin=$$(command -v "$(LINT)" 2>/dev/null); \
	if [ -z "$$bin" ]; then \
		cand="$$($(GO) env GOPATH)/bin/$(LINT)"; \
		[ -x "$$cand" ] && bin="$$cand"; \
	fi; \
	if [ -z "$$bin" ]; then \
		echo "$(LINT) not found; install with:" >&2; \
		echo "  go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest" >&2; \
		exit 1; \
	fi; \
	echo "$(LINT) ($$bin)"; \
	"$$bin" run $(PKG)

fmt:
	gofmt -w .

fmt-check:
	@out="$$(gofmt -l .)"; \
	if [ -n "$$out" ]; then echo "not gofmt'd:"; echo "$$out"; exit 1; fi
	@echo "gofmt: ok"

tidy:
	@tmp=$$(mktemp -d); cp go.mod "$$tmp/go.mod"; cp go.sum "$$tmp/go.sum" 2>/dev/null || true; \
	$(GO) mod tidy; \
	if ! diff -q "$$tmp/go.mod" go.mod >/dev/null; then \
		echo "go mod tidy changed go.mod:"; diff "$$tmp/go.mod" go.mod; rm -rf "$$tmp"; exit 1; \
	fi; \
	if ! diff -q "$$tmp/go.sum" go.sum >/dev/null 2>&1; then \
		echo "go mod tidy changed go.sum"; rm -rf "$$tmp"; exit 1; \
	fi; \
	rm -rf "$$tmp"; echo "tidy: ok"

clean:
	$(GO) clean
	rm -f $(BIN) $(COVER)
	rm -rf dist

# The model gateway is a separate Go module (ADR-0005): the root module cannot
# import it, and ./... does not descend into it.
modelgw:
	cd modelgw && $(GO) test ./... && $(GO) build -trimpath -o /dev/null ./cmd/modelgw

modelgw-build:
	cd modelgw && $(GO) build -trimpath -o ../modelgw-bin ./cmd/modelgw

ci: fmt-check tidy vet lint test-race build modelgw
	@echo "ci: ok"
