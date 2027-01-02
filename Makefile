# MentisEterna — one-command development tasks (mirrors .github/workflows/ci.yml).
#
#   make check         build + vet + lint + unit/integrity tests + frontend/extension builds
#   make test-standard focused cross-project tests with a hard <5s budget
#   make test-full     static checks + all tests + both browser E2E suites
#   make test          alias for test-standard
#   make build         Go server binary + frontend + browser-extension packages

GO      ?= go
NPM     ?= npm
FRONTEND = frontend
EXTENSION = browser-extension

.PHONY: help check build test test-standard test-standard-warmup test-full test-go test-race test-fe test-ext test-scripts check-ext check-e2e-imports build-ext e2e-ext lint lint-fe vet build-go build-fe

help: ## Show available targets
	@grep -E '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-20s %s\n", $$1, $$2}'

## Go --------------------------------------------------------------------------

build-go: ## Build all Go packages (including the server binary)
	$(GO) build ./...

vet: ## Run go vet
	$(GO) vet ./...

lint: ## Run golangci-lint (config: .golangci.yml — zero findings expected)
	golangci-lint run

test-go: ## Run all Go tests
	$(GO) test ./... -count=1

test-race: ## Run the race detector over concurrent and stateful Go packages
	$(GO) test -race -count=1 ./internal/server/... ./internal/jobs/... ./internal/db/... ./internal/media/... ./internal/backup/... ./internal/llm/... ./internal/searchindex/... ./cmd/backfill/... ./cmd/restore/...

## Frontend --------------------------------------------------------------------

test-fe: ## Run frontend Jest test suites
	cd $(FRONTEND) && $(NPM) test

lint-fe: ## Lint frontend sources (ESLint)
	cd $(FRONTEND) && $(NPM) run lint

build-fe: ## Build the frontend into ../FrontEndDist (served by the Go server)
	cd $(FRONTEND) && $(NPM) run build

## Browser extension -----------------------------------------------------------

test-ext: ## Run browser-extension unit tests (zero dependencies)
	node --test "$(EXTENSION)/tests/**/*.test.js"

test-scripts: ## Run test-system self-tests
	node --test scripts/*.test.mjs

check-ext: ## Check extension syntax, manifests, references, and git tracking
	node $(EXTENSION)/scripts/check.mjs

build-ext: ## Package Chrome and Firefox extensions into browser-extension/dist
	node $(EXTENSION)/scripts/package.mjs

e2e-ext: build-ext ## Run the real-Chromium clipper E2E (needs Chromium + frontend npm dependencies)
	node $(EXTENSION)/scripts/e2e.mjs

## Browser E2E ------------------------------------------------------------------

.PHONY: e2e
e2e: ## Headless-Chromium E2E feature suite (needs a Chromium binary + fresh FrontEndDist)
	cd $(FRONTEND) && $(NPM) run test:e2e

check-e2e-imports: ## Check app E2E module, spec-list, and git-tracking integrity
	cd $(FRONTEND) && $(NPM) run check:e2e-imports

## Combined --------------------------------------------------------------------

build: build-go build-fe build-ext ## Build Go + frontend + browser-extension output

test-standard: ## Run focused cross-project tests with a hard <5s budget
	@GO="$(GO)" node scripts/test-standard.mjs

test-standard-warmup: ## Warm shared Go build/test and jest caches for the standard budget
	$(GO) build ./...
	$(GO) test -run '^$$' -count=1 ./internal/media ./internal/llm ./internal/config ./internal/tags ./internal/mcp ./pkg/notetype/example
	@node scripts/test-standard.mjs --warmup

test-full: check ## Run static checks, all tests, then both Chromium E2E suites
	$(MAKE) e2e
	$(MAKE) e2e-ext

test: test-standard ## Alias for the fast standard test suite

check: build-go vet lint test-go test-fe test-ext test-scripts check-ext check-e2e-imports lint-fe build-fe build-ext ## Build, lint, and run all unit and integrity checks

## Local run -------------------------------------------------------------------

.PHONY: dev
dev: ## Run the dev server (Go on :8080; use `make dev-fe` for the Vite proxy)
	$(GO) run ./cmd/server/

.PHONY: dev-fe
dev-fe: ## Run the Vite dev server (proxies API to :8080)
	cd $(FRONTEND) && $(NPM) run dev
