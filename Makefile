# MentisEterna — one-command development tasks (mirrors .github/workflows/ci.yml).
#
#   make check      everything CI runs: build + vet + lint + tests (Go & frontend) + frontend build
#   make test       Go + frontend tests only
#   make build      Go server binary + frontend production build

GO      ?= go
NPM     ?= npm
FRONTEND = frontend

.PHONY: help check build test test-go test-fe lint vet build-go build-fe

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

## Browser E2E ------------------------------------------------------------------

.PHONY: e2e
e2e: ## Headless-Chromium E2E feature suite (120 cases; needs a Chromium binary + fresh FrontEndDist)
	cd $(FRONTEND) && $(NPM) run test:e2e

## Combined --------------------------------------------------------------------

build: build-go build-fe ## Build Go + frontend production output

test: test-go test-fe ## Run all tests (Go + frontend)

check: build-go vet lint test-go test-fe lint-fe build-fe ## Everything CI runs

## Local run -------------------------------------------------------------------

.PHONY: dev
dev: ## Run the dev server (Go on :8080; use `make dev-fe` for the Vite proxy)
	$(GO) run ./cmd/server/

.PHONY: dev-fe
dev-fe: ## Run the Vite dev server (proxies API to :8080)
	cd $(FRONTEND) && $(NPM) run dev
