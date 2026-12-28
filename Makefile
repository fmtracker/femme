# Outside this project's shell, also in the shell of another project, commands go through devenv.
run := $(if $(filter $(CURDIR),$(DEVENV_ROOT)),,devenv shell -- )

.DEFAULT_GOAL := help
.PHONY: help dev build fmt generate fast test check psql bench load mutations clean

help: ## List the commands
	@awk -F ':.*## ' '/^[a-z]+:.*## / { printf "make %-10s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

dev: ## Run everything until Ctrl+C: PostgreSQL, migrations, serve and worker
	devenv up

build: ## Compile to bin/femme
	$(run)go build -o bin/femme ./cmd/femme

fmt: ## Format the Go code
	$(run)gofmt -w cmd internal openapi tests

generate: ## Write the Go code of the queries in internal/db/queries
	$(run)sqlc generate

fast: ## Check the format and compile, without tests
	$(run)scripts/check.sh fast

test: ## Run the tests, or some: make test FILTER="part of a name"
	$(run)scripts/with-postgres.sh go test $(if $(FILTER),-run "$(FILTER)") ./...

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
	rm -rf bin
