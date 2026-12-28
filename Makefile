# MentisEterna — one-command development tasks (mirrors .github/workflows/ci.yml).
#
#   make check      build + vet + lint + tests + frontend/extension builds (CI also checks E2E imports)
#   make test       Go + frontend + browser-extension tests only
#   make build      Go server binary + frontend + browser-extension packages

GO      ?= go
NPM     ?= npm
FRONTEND = frontend
EXTENSION = browser-extension

.PHONY: help check build test test-go test-fe test-ext check-ext build-ext e2e-ext lint lint-fe vet build-go build-fe

help: ## Show available targets
	@grep -E '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-12s %s\n", $$1, $$2}'

## Go --------------------------------------------------------------------------

build-go: ## Build all Go packages (including the server binary)
	$(GO) build ./...

vet: ## Run go vet
	$(GO) vet ./...

lint: ## Run golangci-lint (config: .golangci.yml — zero findings expected)
	golangci-lint run

test-go: ## Run all Go tests
	$(GO) test ./... -count=1

## Frontend --------------------------------------------------------------------

test-fe: ## Run frontend Jest test suites
	cd $(FRONTEND) && $(NPM) test

lint-fe: ## Lint frontend sources (ESLint)
	cd $(FRONTEND) && $(NPM) run lint

build-fe: ## Build the frontend into ../FrontEndDist (served by the Go server)
	cd $(FRONTEND) && $(NPM) run build

## Browser extension -----------------------------------------------------------

test-ext: ## Run browser-extension unit tests (zero dependencies)
	node --test $(EXTENSION)/tests/*.test.js

check-ext: ## Check extension syntax, manifests, references, and git tracking
	node $(EXTENSION)/scripts/check.mjs

build-ext: ## Package Chrome and Firefox extensions into browser-extension/dist
	node $(EXTENSION)/scripts/package.mjs

e2e-ext: build-ext ## Run the real-Chromium clipper E2E (needs Chromium + frontend npm dependencies)
	node $(EXTENSION)/scripts/e2e.mjs

## Browser E2E ------------------------------------------------------------------

.PHONY: e2e
e2e: ## Headless-Chromium E2E feature suite (120 cases; needs a Chromium binary + fresh FrontEndDist)
	cd $(FRONTEND) && $(NPM) run test:e2e

## Combined --------------------------------------------------------------------

build: build-go build-fe build-ext ## Build Go + frontend + browser-extension output

test: test-go test-fe test-ext ## Run all tests (Go + frontend + browser extension)

check: build-go vet lint test-go test-fe test-ext check-ext lint-fe build-fe build-ext ## Build, lint, and test all components

## Local run -------------------------------------------------------------------

.PHONY: dev
dev: ## Run the dev server (Go on :8080; use `make dev-fe` for the Vite proxy)
	$(GO) run ./cmd/server/

.PHONY: dev-fe
dev-fe: ## Run the Vite dev server (proxies API to :8080)
	cd $(FRONTEND) && $(NPM) run dev
