DATABASE_URL ?= postgres://bealhouse:bealhouse@localhost:5432/bealhouse?sslmode=disable
MIGRATIONS   := internal/db/migrations
BINARY       := bin/bealhouse

.DEFAULT_GOAL := help

## help: list targets
help:
	@grep -E '^## ' $(MAKEFILE_LIST) | sed 's/## //'

## dev: build the SPA, build the binary, and run it
dev: web build run

## web: build the Vite bundle that the Go binary embeds
web:
	cd web && npm install --no-fund --no-audit && npm run build

## build: compile the single binary (SPA must be built first)
build:
	go build -o $(BINARY) ./cmd/server

## run: run the compiled binary
run:
	./$(BINARY)

## test: run the Go test suite
test:
	go test ./...

## stress: the concurrency suite, hard — run this after touching occupancy or booking
stress:
	go test ./internal/occupancy/ ./internal/booking/ ./internal/console/ -count=100 -timeout 20m

## deploy: build, ship, migrate and restart on BEAL_HOST
deploy:
	./deploy/deploy.sh

## db-up: start local Postgres
db-up:
	docker compose up -d postgres

## db-down: stop local Postgres (keeps the volume)
db-down:
	docker compose down

## db-reset: destroy the local database and its data, then re-migrate
db-reset:
	docker compose down -v && docker compose up -d postgres && sleep 3 && $(MAKE) migrate

## migrate: apply all pending migrations
migrate:
	go tool goose -dir $(MIGRATIONS) postgres "$(DATABASE_URL)" up

## migrate-down: roll back the most recent migration
migrate-down:
	go tool goose -dir $(MIGRATIONS) postgres "$(DATABASE_URL)" down

## migrate-status: show which migrations have run
migrate-status:
	go tool goose -dir $(MIGRATIONS) postgres "$(DATABASE_URL)" status

## migration: scaffold a migration, e.g. `make migration name=add_rooms`
migration:
	go tool goose -dir $(MIGRATIONS) -s create $(name) sql

## seed: load the seven rooms and the rate grid the tests need (re-runnable)
seed:
	docker compose exec -T postgres psql -U bealhouse -d bealhouse -v ON_ERROR_STOP=1 -f - < internal/db/seed/rooms.sql
	docker compose exec -T postgres psql -U bealhouse -d bealhouse -v ON_ERROR_STOP=1 -f - < internal/db/seed/rates.sql

## gen: regenerate type-safe query code from SQL
gen:
	go tool sqlc generate

## tidy: tidy Go modules
tidy:
	go mod tidy

.PHONY: help dev web build run test stress deploy db-up db-down db-reset migrate migrate-down migrate-status migration seed gen tidy
