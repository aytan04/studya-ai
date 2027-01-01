# Load .env so DATABASE_URL is available to the targets. A variable that .env sets
# wins over one set before make in the shell: APP_ENV=production make run
# still gets the APP_ENV of .env. Put it after the target instead:
# make run APP_ENV=production.
-include .env
export

# The migrations run with cmd/migrate, which has them inside (package
# migrations) and uses goose as a library: see migrate-up below. The goose
# tool itself, pinned like every tool here, is only for migrate-new and
# migrate-cycle.
GOOSE_VERSION = v3.30.2
GOOSE_CMD = go run github.com/pressly/goose/v3/cmd/goose@$(GOOSE_VERSION) -dir migrations
MIGRATE = go run ./cmd/migrate
# sqlc runs in Docker so it works on Windows too. MSYS_NO_PATHCONV stops Git Bash
# from turning /src into a Windows path (C:/Program Files/Git/src); elsewhere it does nothing.
export MSYS_NO_PATHCONV = 1
SQLC = docker run --rm -v "$(CURDIR):/src" -w /src sqlc/sqlc:1.29.0

.PHONY: up down stack-up stack-down stack-logs docker-build docker-size run build test test-db test-race fuzz cover lint vuln tidy migrate-up migrate-down migrate-status migrate-new migrate-cycle sqlc sqlc-check swagger swagger-check

up:            ## start Postgres + Redis, for make run
	docker compose up -d

# --profile app, so that the containers of stack-up stop too: a plain
# docker compose down leaves them running.
down:          ## stop everything that up or stack-up started (as stack-down)
	docker compose --profile app down

# The whole stack in containers (docker-compose.yml): Postgres, Redis, the
# migrations and the API at http://localhost:3000, built from your code with
# the version from git. --wait returns once the API is healthy.
stack-up:      ## build and start the whole stack in Docker
	docker compose --profile app up -d --build --wait

stack-down:    ## stop the whole stack, and remove its containers
	docker compose --profile app down

stack-logs:    ## follow the logs of the whole stack (Ctrl+C stops following)
	docker compose --profile app logs -f

run:           ## start the API
	go run ./cmd/api

# The build's version: the newest git tag, or the commit when there is none
# ("dev" without git). GET /health shows it, and Sentry and Swagger name the
# build with it. Give one by hand with: make build VERSION=v1.2.0
VERSION ?= $(shell git describe --tags --always 2>/dev/null || echo dev)
# The commit, for the Docker image's label org.opencontainers.image.revision.
REVISION ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
IMAGE ?= studya:local

docker-build:  ## build the Docker image studya:local (the API, migrate, healthcheck)
	docker build --build-arg VERSION=$(VERSION) --build-arg REVISION=$(REVISION) -t $(IMAGE) .

# Compressed is what a registry keeps and a pull downloads: the budget of 40
# MB is for it (CI checks it too). Unpacked is the image's files. (docker
# images shows both too, as CONTENT SIZE and DISK USAGE; DISK USAGE also
# counts the compressed layers.)
docker-size:   ## the size of the Docker image, compressed and unpacked
	@container=$$(docker create $(IMAGE)) && \
	unpacked=$$(docker export $$container | wc -c) && \
	compressed=$$(docker export $$container | gzip -c | wc -c) && \
	docker rm $$container >/dev/null && \
	echo "$(IMAGE): $$((compressed / 1000000)) MB compressed (at most 40 MB), $$((unpacked / 1000000)) MB unpacked"

build:         ## build bin/study, with the version from git
	go build -ldflags "-X main.version=$(VERSION)" -o bin/study ./cmd/api

# The tests run with GEMINI_API_KEY, RUN_GEMINI_TESTS and SENTRY_DSN empty,
# whatever .env and the shell say: then no test calls the real Gemini API,
# and none can send to your Sentry project (sentry.Init reads SENTRY_DSN
# when it is given no DSN).
test test-db cover: export GEMINI_API_KEY =
test test-db cover: export RUN_GEMINI_TESTS =
test test-db cover: export SENTRY_DSN =

test:          ## all tests; those against the database skip without it
	go test ./...

# A target-specific exported variable instead of `VAR=x cmd`, so it works in cmd.exe too.
# -count=1: never reuse a cached pass, the database may have changed since.
# TEST_REDIS_URL runs the few tests that need the real Redis (most use
# miniredis); they use keys of their own, and delete them.
test-db: export TEST_DATABASE_URL = $(DATABASE_URL)
test-db: export TEST_REDIS_URL = $(REDIS_URL)
test-db:       ## all tests, plus those against the real database and Redis (needs make up + migrate-up)
	go test -count=1 ./...

# The race detector needs cgo and a C compiler, which Windows often lacks: so
# the tests run in the golang image instead, on the compose network, against
# the compose Postgres (named "postgres" there). The two volumes keep the
# downloaded modules and the build cache from one run to the next.
GO_IMAGE ?= golang:1.27.5
COMPOSE_NETWORK ?= studya_default
RACE_DATABASE_URL ?= postgres://study:study@postgres:5432/study?sslmode=disable
# The compose Redis's password: REDIS_PASSWORD, as in docker-compose.yml.
REDIS_PASSWORD ?= devpassword
RACE_REDIS_URL ?= redis://:$(REDIS_PASSWORD)@redis:6379/0

test-race:     ## all tests with the race detector, in Docker (needs make up + migrate-up)
	docker run --rm --network $(COMPOSE_NETWORK) -v "$(CURDIR):/src" -w /src \
		-v studya-gomod:/go/pkg/mod -v studya-gobuild:/root/.cache/go-build \
		-e TEST_DATABASE_URL="$(RACE_DATABASE_URL)" -e TEST_REDIS_URL="$(RACE_REDIS_URL)" -e GEMINI_API_KEY= \
		$(GO_IMAGE) go test -race -count=1 ./...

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
	$(FUZZ) -fuzz='^FuzzGrade$$' ./internal/quiz
	$(FUZZ) -fuzz='^FuzzClean$$' ./internal/contact

# All tests with the database. -coverpkg counts, in every package, what every
# test runs: code that only the router tests reach counts too. Open
# coverage.html in a browser: each file, what ran in green, the rest in red.
cover: export TEST_DATABASE_URL = $(DATABASE_URL)
cover: export TEST_REDIS_URL = $(REDIS_URL)
cover:         ## coverage of all tests: coverage.out and coverage.html (needs make up + migrate-up)
	go test -count=1 -coverpkg=./... -coverprofile=coverage.out ./...
	go tool cover -html=coverage.out -o coverage.html

# golangci-lint is a tool, not a dependency of the module: go run builds the
# pinned version with your Go, so it understands this module's Go version (a
# release binary built with an older Go refuses it). The first run downloads
# it into the module cache. .golangci.yml says which linters run.
GOLANGCI = go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0

lint:          ## the linters of .golangci.yml
	$(GOLANGCI) run ./...

# govulncheck knows the published vulnerabilities of Go and of every module,
# and fails when this code calls (or may call) one of the vulnerable
# functions. The fix is usually a newer version of the module it names.
GOVULNCHECK = go run golang.org/x/vuln/cmd/govulncheck@v1.11.0

vuln:          ## known vulnerabilities in the modules and in Go itself
	$(GOVULNCHECK) ./...

tidy:
	go mod tidy

# cmd/migrate reads DATABASE_URL (.env). It holds a Postgres advisory lock
# while it works, so two at once take turns.
migrate-up:    ## run the migrations that the database does not have yet
	$(MIGRATE) up

migrate-down:  ## roll back the last migration (one step)
	$(MIGRATE) down

migrate-status: ## list the migrations: applied, or pending
	$(MIGRATE) status

migrate-new:   ## usage: make migrate-new name=create_workspaces
	$(GOOSE_CMD) create $(name) sql

# Up, down to 0, and up again, from an empty database: each migration's Down
# must undo its Up, or the second up fails (no migration uses IF NOT EXISTS).
# Never on DATABASE_URL, since down to 0 drops every table: the cycle runs on
# a throwaway database in the compose Postgres, made and dropped here.
CYCLE_DB = studya_migrate_cycle
CYCLE_URL = postgres://study:study@localhost:5432/$(CYCLE_DB)?sslmode=disable
PSQL = docker compose exec -T postgres psql -U study -d study -v ON_ERROR_STOP=1 -q

migrate-cycle: ## migrations up, down to 0 and up again, on a throwaway database
	$(PSQL) -c "DROP DATABASE IF EXISTS $(CYCLE_DB)" -c "CREATE DATABASE $(CYCLE_DB)"
	$(GOOSE_CMD) postgres "$(CYCLE_URL)" up
	$(GOOSE_CMD) postgres "$(CYCLE_URL)" down-to 0
	$(GOOSE_CMD) postgres "$(CYCLE_URL)" up
	$(PSQL) -c "DROP DATABASE $(CYCLE_DB)"

sqlc:          ## regenerate internal/db from migrations/ and queries/ (never edit internal/db by hand)
	$(SQLC) generate

sqlc-check:    ## fail if internal/db is not what sqlc makes from migrations/ and queries/
	$(SQLC) diff

# Swagger: swag reads the general info in cmd/api/main.go and the comment of
# every handler, and writes internal/docs: docs.go, which the server serves
# at /swagger/index.html when SWAGGER_ENABLED is on, and swagger.json. Commit
# what it writes. The swag CLI must be the version of github.com/swaggo/swag
# in go.mod, the library that docs.go uses.
SWAG = go run github.com/swaggo/swag/cmd/swag@v1.16.6

swagger:       ## regenerate internal/docs from the handlers' comments
	$(SWAG) init -g cmd/api/main.go -d ./ -o internal/docs --outputTypes go,json

# git diff sees only the files git knows: a new file of swag is caught by
# the second line.
swagger-check: swagger ## fail if internal/docs is not what the comments make
	git diff --exit-code -- internal/docs
	@test -z "$$(git ls-files --others --exclude-standard -- internal/docs)" || (echo "internal/docs has new files: commit them"; exit 1)
