# Load .env so DATABASE_URL is available to goose.
-include .env
export

GOOSE = go run github.com/pressly/goose/v3/cmd/goose@latest -dir migrations postgres "$(DATABASE_URL)"
# sqlc runs in Docker so it works on Windows too. MSYS_NO_PATHCONV stops Git Bash
# from turning /src into a Windows path (C:/Program Files/Git/src); elsewhere it does nothing.
export MSYS_NO_PATHCONV = 1
SQLC = docker run --rm -v "$(CURDIR):/src" -w /src sqlc/sqlc:1.29.0

.PHONY: up down run build test test-db fuzz tidy migrate-up migrate-down migrate-status migrate-new sqlc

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

# Each fuzz test runs on random input for FUZZTIME (make fuzz FUZZTIME=1m for
# longer). go test fuzzes one test of one package at a time. An input that
# fails is saved in that package's testdata/fuzz: commit it, and go test runs
# it from then on. ($$ is how a Makefile writes $.)
FUZZTIME ?= 10s
FUZZ = go test -run='^$$' -fuzztime=$(FUZZTIME)

fuzz:          ## each fuzz test for FUZZTIME (default 10s)
	$(FUZZ) -fuzz='^FuzzNormalize$$' ./internal/question
	$(FUZZ) -fuzz='^FuzzContentDisposition$$' ./internal/question
	$(FUZZ) -fuzz='^FuzzDetectType$$' ./internal/resource
	$(FUZZ) -fuzz='^FuzzResetToken$$' ./internal/auth
	$(FUZZ) -fuzz='^FuzzAcceptToken$$' ./internal/invite
	$(FUZZ) -fuzz='^FuzzFromPDF$$' ./internal/extract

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