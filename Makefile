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
# Every go.mod in the tree. deps-check fails on one this list does not name, because the
# per-module targets below would skip it.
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

# require-dsn stops a suite target whose DSN is empty: the suite skips an engine without one
# and still passes. $(1) is the variable the suite reads, $(2) the make variable that sets
# it. require-coverpkg stops a coverage run with an empty package list: -coverpkg= with
# nothing after it measures each package on its own.
require-dsn      = @if [ -z "$$$(1)" ]; then echo "$(2) is empty: the SQL suite would skip that engine and pass"; exit 1; fi
require-coverpkg = @if [ -z "$(COVERPKG)" ]; then echo "COVERPKG is empty: go list found no library package to count"; exit 1; fi

# Pinned, so a tool release cannot change the gate without a change here. go run builds
# them at that version, so nothing enters go.mod and CI runs the same binaries.
GOLANGCI_LINT_VERSION := v2.15.0
GOVULNCHECK_VERSION   := v1.10.0
GOLANGCI_LINT         := $(GO) run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
GOVULNCHECK           := $(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

.PHONY: help test test-race cover cover-html fmt fmt-check vet lint vuln deps-check dsn-check \
        check db-up db-down test-integration test-postgres test-mysql ci tidy example demo clean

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
	$(call require-dsn,GRANTZ_TEST_DSN,POSTGRES_DSN)
	$(call require-dsn,GRANTZ_TEST_MYSQL_DSN,MYSQL_DSN)
	$(require-coverpkg)
	mkdir -p $(COVER_DIR)
	$(GO) test -race -shuffle=on -count=1 -coverpkg=$(COVERPKG) -coverprofile=$(COVER_DIR)/unit.out ./...
	cd $(INTEGRATION_DIR) && \
	$(GO) test -tags=integration -shuffle=on -count=1 -coverpkg=$(COVERPKG) -coverprofile=$(CURDIR)/$(COVER_DIR)/integration.out ./...
	./scripts/coverage-merge.sh --floor "$$(cat .coverage-floor)" $(COVER_DIR)/unit.out $(COVER_DIR)/integration.out

cover-html: ## Open the unit tests' coverage in a browser (no database)
	$(require-coverpkg)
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
# this check exists rather than being left to review. The second part keeps the pinned
# tools out of every go.mod: a tool directive or a tool in the build list is how they creep
# in. The last part fails on a go.mod that GOMOD_FILES does not name.
deps-check: ## Fail on any dependency of the library, a lint or vuln tool in a go.mod, or an unnamed module
	@all=$$($(GO) list -m all) || exit 1; \
	modules=$$(printf '%s\n' "$$all" | grep -v '^github.com/mstgnz/grantz$$' || true); \
	if [ -n "$$modules" ]; then \
		echo "The module gained dependencies:"; \
		echo "$$modules"; \
		exit 1; \
	fi
	@for mod in $(GOMOD_FILES); do \
		json=$$($(GO) mod edit -json $$mod) || exit 1; \
		if printf '%s\n' "$$json" | grep -q '"Tool":'; then \
			echo "$$mod declares a tool; the Makefile pins golangci-lint and govulncheck and runs them through go run"; \
			exit 1; \
		fi; \
		required=$$($(GO) -C $$(dirname $$mod) list -m all) || exit 1; \
		if printf '%s\n' "$$required" | grep -qE '^(github.com/golangci/golangci-lint(/v[0-9]+)?|golang.org/x/vuln) '; then \
			echo "$$mod requires golangci-lint or govulncheck; the Makefile pins them and runs them through go run"; \
			exit 1; \
		fi; \
	done
	@found=$$(find . -name go.mod -not -path './.git/*' | sed 's|^\./||' | sort | tr '\n' ' '); \
	named=$$(printf '%s\n' $(GOMOD_FILES) | sort | tr '\n' ' '); \
	if [ "$$found" != "$$named" ]; then \
		echo "go.mod files in the tree: $$found"; \
		echo "GOMOD_FILES names:       $$named"; \
		echo "Name a new module in GOMOD_FILES and give it to the fmt, vet, lint, vuln and tidy targets."; \
		exit 1; \
	fi
	@echo "no dependencies, no tools in go.mod, every module named"

# The DSN rule above, walked over every target: scripts/makefile-dsn-check.sh says how.
dsn-check: ## Fail if a target prints a DSN, or the environment can set one
	./scripts/makefile-dsn-check.sh

check: fmt-check vet lint deps-check dsn-check cover ## The gate CI runs: format, vet, lint, dependency and DSN checks, coverage floor

db-up: ## Start Postgres and MySQL and wait for both to be healthy
	docker compose up -d --wait

db-down: ## Stop the databases and remove their volumes
	docker compose down -v

test-integration: ## Run the SQL suite against both engines
	$(call require-dsn,GRANTZ_TEST_DSN,POSTGRES_DSN)
	$(call require-dsn,GRANTZ_TEST_MYSQL_DSN,MYSQL_DSN)
	cd $(INTEGRATION_DIR) && $(GO) test -tags=integration ./...

# Each target exports only its own engine's DSN (see the exports at the top). TestPostgres
# also matches TestPostgresPgx, the same suite through pgx.
test-postgres: ## Run the SQL suite against Postgres only, through lib/pq and pgx
	$(call require-dsn,GRANTZ_TEST_DSN,POSTGRES_DSN)
	cd $(INTEGRATION_DIR) && $(GO) test -tags=integration -run TestPostgres -v ./...

test-mysql: ## Run the SQL suite against MySQL only
	$(call require-dsn,GRANTZ_TEST_MYSQL_DSN,MYSQL_DSN)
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
