# Load .env so DATABASE_URL is available to goose.
-include .env
export

GOOSE = go run github.com/pressly/goose/v3/cmd/goose@latest -dir migrations postgres "$(DATABASE_URL)"
# sqlc runs in Docker so it works on Windows too. MSYS_NO_PATHCONV stops Git Bash
# from turning /src into a Windows path (C:/Program Files/Git/src); elsewhere it does nothing.
export MSYS_NO_PATHCONV = 1
SQLC = docker run --rm -v "$(CURDIR):/src" -w /src sqlc/sqlc:1.29.0

.PHONY: up down run build test test-db tidy migrate-up migrate-down migrate-status migrate-new sqlc

up:            ## start Postgres + Redis
	docker compose up -d

down:          ## stop Postgres + Redis
	docker compose down

run:           ## start the API
	go run ./cmd/api

build:
	go build -o bin/study ./cmd/api

test:
	go test ./...

# A target-specific exported variable instead of `VAR=x cmd`, so it works in cmd.exe too.
# -count=1: never reuse a cached pass, the database may have changed since.
test-db: export TEST_DATABASE_URL = $(DATABASE_URL)
test-db:       ## all tests, plus those against the real database (needs make up + migrate-up)
	go test -count=1 ./...

tidy:
	go mod tidy

migrate-up:
	$(GOOSE) up

migrate-down:
	$(GOOSE) down

migrate-status:
	$(GOOSE) status

migrate-new:   ## usage: make migrate-new name=create_workspaces
	go run github.com/pressly/goose/v3/cmd/goose@latest -dir migrations create $(name) sql

sqlc:          ## regenerate internal/db from migrations/ and queries/ (never edit internal/db by hand)
	$(SQLC) generate