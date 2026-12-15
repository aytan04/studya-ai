# Load .env so DATABASE_URL is available to goose.
-include .env
export

GOOSE = go run github.com/pressly/goose/v3/cmd/goose@latest -dir migrations postgres "$(DATABASE_URL)"

.PHONY: up down run build test tidy migrate-up migrate-down migrate-status migrate-new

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