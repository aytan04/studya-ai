# syntax=docker/dockerfile:1

# The two images of Studya, from one file:
#
#   docker build -t studya-api .                        the API (the default)
#   docker build --target migrate -t studya-migrate .   goose and the migrations
#
# docker compose --profile app up builds and runs both (docker-compose.yml).
# --build-arg VERSION=... names the build, as make build does: GET /health,
# Sentry and Swagger show it. The two base images are pinned, so that every
# build gets the same ones.

ARG GO_IMAGE=golang:1.27.5-alpine3.25
ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian13:nonroot

# ---- build: compiles the API ----
FROM ${GO_IMAGE} AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev
# CGO_ENABLED=0: a static binary, which needs no C library in the image.
# -trimpath: no folder of the build machine inside the binary. -s -w: no
# symbol table and no debug information (a quarter smaller). -tags
# nomsgpack: gin without its MessagePack code (6 MB); this API reads only
# JSON and query strings, so the tag also leaves out an input format. The
# cache mounts keep the downloaded modules and the compiled packages from
# one build to the next; they are not part of any image.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -tags nomsgpack \
        -ldflags "-s -w -X main.version=${VERSION}" -o /out/studya ./cmd/api
# The folder for uploaded files, empty: the api stage gives it to the user
# that the API runs as.
RUN mkdir -p /out/data/uploads

# ---- goose: builds the migration tool, with its Postgres driver only ----
FROM ${GO_IMAGE} AS goose
ARG GOOSE_VERSION=v3.30.2
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOBIN=/out go install -trimpath -ldflags "-s -w" \
        -tags no_clickhouse,no_libsql,no_mssql,no_mysql,no_sqlite3,no_vertica,no_ydb \
        github.com/pressly/goose/v3/cmd/goose@${GOOSE_VERSION}

# ---- migrate: runs the migrations that the database lacks, then stops ----
# It needs GOOSE_DBSTRING, the database's URL: docker-compose.yml gives it.
FROM ${RUNTIME_IMAGE} AS migrate
COPY --from=goose /out/goose /goose
COPY migrations /migrations
ENV GOOSE_DRIVER=postgres \
    GOOSE_MIGRATION_DIR=/migrations
USER 65532:65532
ENTRYPOINT ["/goose"]
CMD ["up"]

# ---- api: runs the API. The last stage, so the default image ----
# Distroless static: no shell, no package manager, only CA certificates
# (for HTTPS to Gemini, Brevo, Sentry and Google), time zones and the
# nonroot user. Every setting comes from the environment when the container
# starts (see .env.example): no secret is in the image.
FROM ${RUNTIME_IMAGE} AS api
COPY --from=build /out/studya /studya
COPY --from=build --chown=65532:65532 /out/data /data
# The two fonts of the PDF export are inside the binary; their license goes
# with them.
COPY internal/pdfexport/fonts/LICENSE /licenses/DejaVu-fonts-LICENSE
# production unless the container is told otherwise: then config.Load makes
# every production check, Swagger is off, and the logs are JSON.
# docker-compose.yml sets development.
ENV APP_ENV=production \
    PORT=3000 \
    UPLOAD_DIR=/data/uploads
EXPOSE 3000
# nonroot, a user without rights, by its number: Kubernetes' runAsNonRoot
# can only check a number.
USER 65532:65532
# studya healthcheck asks GET /health (cmd/api/healthcheck.go). While the
# container starts, every 2 seconds; then every 30 seconds.
HEALTHCHECK --interval=30s --timeout=6s --start-period=30s --start-interval=2s --retries=3 \
    CMD ["/studya", "healthcheck"]
ENTRYPOINT ["/studya"]
