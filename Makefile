ifeq (,$(wildcard .env))
$(error .env not found: copy .env.example to .env)
endif
include .env
export

# The migrate CLI is run at a pinned version instead of being added to go.mod,
# which keeps its database drivers out of the module's dependency graph.
MIGRATE := go run -tags postgres github.com/golang-migrate/migrate/v4/cmd/migrate@v4.20.1

.PHONY: up down migrate test run-api run-worker

up:
	docker compose up --detach --wait

down:
	docker compose down

migrate:
	$(MIGRATE) -path migrations -database "$(CURSUS_MIGRATE_DATABASE_URL)" up

test:
	go test -race -count=1 ./...

# The service processes are started without the credential of the migration
# role, which .env exports to every other target.
run-api:
	env -u CURSUS_MIGRATE_DATABASE_URL go run ./cmd/api

run-worker:
	env -u CURSUS_MIGRATE_DATABASE_URL go run ./cmd/worker
