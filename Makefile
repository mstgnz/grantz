# Convenience targets. Nothing in the library needs make: `go test ./...` is the whole
# story for a consumer, and the module requires nothing at all.
#
# What this file is for is running what CI runs, before CI runs it. CI calls `make check`
# and `make vuln` from .github/workflows/ci.yml, so a green `make ci` locally means a green
# pipeline, and the two cannot drift without one of them failing. The one CI step make does
# not run is scripts/coverage-floor-not-lowered.sh, because it needs the base commit.
#
# The DSNs default to the ports in docker-compose.yml, which are deliberately not the
# default ones so the containers do not fight with a local install. Override either on the
# command line, to point at another throwaway database; the suite drops and recreates its
# tables, and refuses a database that holds any other table:
#
#	make test-integration MYSQL_DSN='user:pass@tcp(127.0.0.1:3306)/grantz'

.DEFAULT_GOAL := help

GO              ?= go
INTEGRATION_DIR := sqlstore/integration
COVER_DIR       := coverage
BIN_DIR         := bin
GOMOD_FILES     := go.mod $(INTEGRATION_DIR)/go.mod

# Every package of the library, main packages (the examples) left out, so a package added
# later is counted the day it lands. Recursive, so only the coverage recipes run go list.
COVERPKG = $(shell $(GO) list -f '{{if ne .Name "main"}}{{.ImportPath}}{{end}}' ./... | grep . | paste -sd, -)

# := and not ?=, which would let an exported POSTGRES_DSN or MYSQL_DSN from another project
# replace these. Only the command line overrides them.
POSTGRES_DSN := postgres://grantz:grantz@localhost:5433/grantz?sslmode=disable
MYSQL_DSN    := grantz:grantz@tcp(localhost:3307)/grantz

# The suite reads its DSNs from the environment. Exported per target, so they reach the
# tests without appearing in the command make echoes; a DSN can carry a password.
cover test-integration test-postgres: export GRANTZ_TEST_DSN := $(POSTGRES_DSN)
cover test-integration test-mysql: export GRANTZ_TEST_MYSQL_DSN := $(MYSQL_DSN)

# Pinned, so a tool release cannot change the gate without a change here. go run builds
# them at that version, so nothing enters go.mod and CI runs the same binaries.
GOLANGCI_LINT_VERSION := v2.15.0
GOVULNCHECK_VERSION   := v1.10.0
GOLANGCI_LINT         := $(GO) run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
GOVULNCHECK           := $(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

.PHONY: help test test-race cover cover-html fmt fmt-check vet lint vuln deps-check check \
        db-up db-down test-integration test-postgres test-mysql ci tidy example demo clean

help: ## Show this help
	@echo "grantz make targets:"
	@echo ""
	@awk 'BEGIN {FS = ":.*?## "} /^[a-zA-Z0-9_-]+:.*?## / {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)
	@echo ""
	@echo "make check and the SQL suite need databases: make db-up first."

test: ## Run the unit tests (no database needed)
	$(GO) test ./...

test-race: ## Run the unit tests with the race detector, as CI does
	$(GO) test -race ./...

# Coverage over every library package, counted as unit tests plus the SQL suite with the
# profiles merged. Fails under .coverage-floor, which only ever rises. Needs db-up.
# Both DSNs are required: the suite skips an engine whose DSN is empty, and one engine
# alone still clears the floor, because the store's Go code is the same on both.
cover: ## Unit tests and the SQL suite, coverage merged and held to .coverage-floor
	@if [ -z "$$GRANTZ_TEST_DSN" ] || [ -z "$$GRANTZ_TEST_MYSQL_DSN" ]; then \
		echo "cover runs the SQL suite on both engines: set POSTGRES_DSN and MYSQL_DSN"; \
		exit 1; \
	fi
	mkdir -p $(COVER_DIR)
	$(GO) test -race -shuffle=on -count=1 -coverpkg=$(COVERPKG) -coverprofile=$(COVER_DIR)/unit.out ./...
	cd $(INTEGRATION_DIR) && \
	$(GO) test -tags=integration -shuffle=on -count=1 -coverpkg=$(COVERPKG) -coverprofile=$(CURDIR)/$(COVER_DIR)/integration.out ./...
	./scripts/coverage-merge.sh --floor "$$(cat .coverage-floor)" $(COVER_DIR)/unit.out $(COVER_DIR)/integration.out

cover-html: ## Open the unit tests' coverage in a browser (no database)
	mkdir -p $(COVER_DIR)
	$(GO) test -coverpkg=$(COVERPKG) -coverprofile=$(COVER_DIR)/unit.out ./...
	$(GO) tool cover -html=$(COVER_DIR)/unit.out

fmt: ## Format every package
	gofmt -w .
	cd $(INTEGRATION_DIR) && gofmt -w .

fmt-check: ## Fail if anything needs gofmt, as CI does
	@unformatted=$$(gofmt -l . $(INTEGRATION_DIR)); \
	if [ -n "$$unformatted" ]; then \
		echo "These files need gofmt:"; \
		echo "$$unformatted"; \
		exit 1; \
	fi

vet: ## Vet both modules, the integration one behind its build tag
	$(GO) vet ./...
	cd $(INTEGRATION_DIR) && $(GO) vet -tags=integration ./...

lint: ## golangci-lint on both modules, at the pinned version (.golangci.yml)
	$(GOLANGCI_LINT) run ./...
	cd $(INTEGRATION_DIR) && $(GOLANGCI_LINT) run --config $(CURDIR)/.golangci.yml --build-tags integration ./...

# The SQL suite is scanned as its test binary: source mode drops an in-package test variant,
# and with it the drivers only the tests import. The vulnerability database is live.
vuln: ## govulncheck on the library and on the SQL suite's test binary, at the pinned version
	$(GOVULNCHECK) ./...
	mkdir -p $(BIN_DIR)
	cd $(INTEGRATION_DIR) && $(GO) test -c -tags=integration -o $(CURDIR)/$(BIN_DIR)/sqlsuite.test .
	$(GOVULNCHECK) -mode binary $(BIN_DIR)/sqlsuite.test

# A require line in a library is forced onto every consumer through minimal version
# selection, so a test-only driver here would silently upgrade the driver of a project
# that already used one. That is why the integration suite is its own module, and why
# this check exists rather than being left to review. The second half keeps the pinned
# tools out of both go.mod files: a tool directive or a tool's require is how they creep in.
deps-check: ## Fail on any dependency of the library, or a lint or vuln tool in either go.mod
	@modules=$$($(GO) list -m all | grep -v '^github.com/mstgnz/grantz$$' || true); \
	if [ -n "$$modules" ]; then \
		echo "The module gained dependencies:"; \
		echo "$$modules"; \
		exit 1; \
	fi
	@for mod in $(GOMOD_FILES); do \
		json=$$($(GO) mod edit -json $$mod) || exit 1; \
		if printf '%s\n' "$$json" | grep -qE '"Tool"|"Path": "(github.com/golangci/golangci-lint|golang.org/x/vuln)'; then \
			echo "$$mod declares a tool or requires golangci-lint or govulncheck; the Makefile pins them and runs them through go run"; \
			exit 1; \
		fi; \
	done
	@echo "no dependencies, no tools in go.mod"

check: fmt-check vet lint deps-check cover ## The gate CI runs: format, vet, lint, no dependencies, coverage floor

db-up: ## Start Postgres and MySQL and wait for both to be healthy
	docker compose up -d --wait

db-down: ## Stop the databases and remove their volumes
	docker compose down -v

test-integration: ## Run the SQL suite against both engines
	cd $(INTEGRATION_DIR) && $(GO) test -tags=integration ./...

# Each target exports only its own engine's DSN (see the exports at the top).
test-postgres: ## Run the SQL suite against Postgres only
	cd $(INTEGRATION_DIR) && $(GO) test -tags=integration -run TestPostgres -v ./...

test-mysql: ## Run the SQL suite against MySQL only
	cd $(INTEGRATION_DIR) && $(GO) test -tags=integration -run TestMySQL -v ./...

# Sub-makes in order rather than prerequisites, so make -j cannot start cover before db-up
# has both databases healthy. Command-line DSNs reach them through MAKEFLAGS.
ci: ## The whole pipeline, databases included
	$(MAKE) db-up
	$(MAKE) check
	$(MAKE) vuln

tidy: ## Tidy both modules
	$(GO) mod tidy
	cd $(INTEGRATION_DIR) && $(GO) mod tidy

example: ## Run the database-free example
	$(GO) run ./examples/basic

demo: ## Run the example HTTP server in a container, on :8090
	docker compose --profile demo up demo

clean: ## Remove build and coverage artifacts
	rm -rf $(COVER_DIR) $(BIN_DIR)
	$(GO) clean -testcache
