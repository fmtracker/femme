# Outside this project's shell, also in the shell of another project, commands go through devenv.
run := $(if $(filter $(CURDIR),$(DEVENV_ROOT)),,devenv shell -- )

.DEFAULT_GOAL := help
.PHONY: help dev build fmt fast test check psql bench load mutations clean

help: ## List the commands
	@awk -F ':.*## ' '/^[a-z]+:.*## / { printf "make %-10s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

dev: ## Run everything until Ctrl+C: PostgreSQL, migrations, serve and worker
	devenv up

build: ## Compile to zig-out/bin/femme
	$(run)zig build

fmt: ## Format the Zig code
	$(run)zig fmt build.zig build.zig.zon src tests

fast: ## Check the format and compile, without tests
	$(run)scripts/check.sh fast

test: ## Run the tests, or some: make test FILTER="part of a name"
	$(run)scripts/with-postgres.sh zig build test --summary all $(if $(FILTER),-Dtest-filter="$(FILTER)")

check: ## Run the full gate, as CI does
	$(run)scripts/check.sh

psql: ## Open the development database, while make dev runs
	$(run)sh -c 'exec psql "$$FEMME_DATABASE_URL"'

bench: ## Time the reads on a large history
	$(run)scripts/bench-stats.sh

load: ## Send plays from 200 clients for a minute
	$(run)scripts/load-test.sh

mutations: ## Prove that tests catch the deliberate bugs, or one: PATCH=tests/mutations/01-...
	$(run)scripts/mutation-check.sh $(PATCH)

clean: ## Delete build output, not the database
	rm -rf zig-out .zig-cache
