GO      ?= go
PKG     ?= ./...
BIN     ?= lipstick
CLI     ?= ./apps/cli
COVER   ?= coverage.out
# golangci-lint is usually installed via `go install`, which lands in
# GOPATH/bin — not always on PATH. The lint recipe resolves PATH first and
# falls back to $(go env GOPATH)/bin. (Portable across GNU and BSD make.)
LINT    = golangci-lint

.PHONY: all build test test-race cover vet lint fmt fmt-check tidy clean ci help

all: fmt-check vet test build

help:
	@echo "build      compile $(BIN) from $(CLI)"
	@echo "test       run unit tests"
	@echo "test-race  run tests with the race detector"
	@echo "cover      run tests and write $(COVER), then summarize"
	@echo "vet        go vet"
	@echo "fmt        gofmt -w the tree"
	@echo "fmt-check  fail if any file is not gofmt'd"
	@echo "tidy       go mod tidy + verify no diff"
	@echo "lint       $(LINT) (errcheck/govet/staticcheck/... + gofmt/goimports)"
	@echo "ci         fmt-check + tidy + vet + lint + test-race + build"
	@echo "clean      remove build and coverage output"

build:
	$(GO) build -trimpath -o $(BIN) $(CLI)

test:
	$(GO) test $(PKG)

test-race:
	$(GO) test -race -count=1 $(PKG)

cover:
	$(GO) test -coverprofile=$(COVER) -covermode=atomic $(PKG)
	$(GO) tool cover -func=$(COVER) | tail -1

vet:
	$(GO) vet $(PKG)

lint:
	@bin="$(LINT)"; \
	if ! command -v "$$bin" >/dev/null 2>&1 && [ ! -x "$$bin" ]; then \
		bin="$$($(GO) env GOPATH)/bin/$$bin"; \
	fi; \
	if [ ! -x "$$bin" ]; then \
		echo "golangci-lint not found; install with:" >&2; \
		echo "  go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest" >&2; \
		exit 1; \
	fi; \
	"$$bin" run $(PKG)

fmt:
	gofmt -w .

fmt-check:
	@out="$$(gofmt -l .)"; \
	if [ -n "$$out" ]; then echo "not gofmt'd:"; echo "$$out"; exit 1; fi
	@echo "gofmt: ok"

tidy:
	$(GO) mod tidy
	@git diff --quiet -- go.mod go.sum || { echo "go.mod/go.sum changed by go mod tidy"; exit 1; }

clean:
	$(GO) clean
	rm -f $(BIN) $(COVER)

ci: fmt-check tidy vet lint test-race build
	@echo "ci: ok"
