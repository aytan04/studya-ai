# syntax=docker/dockerfile:1

# The Docker image of Studya: one image with three programs in /app.
#
#   /app/studya       the API, which the image starts (ENTRYPOINT)
#   /app/migrate      the migrations (cmd/migrate): docker-compose.yml's
#                     migrate service runs "/app/migrate up" before the API
#   /app/healthcheck  the HEALTHCHECK (cmd/healthcheck): asks GET /health
#
#   make docker-build
#   docker build --build-arg VERSION=$(git describe --tags --always) \
#     --build-arg REVISION=$(git rev-parse HEAD) -t studya:local .
#
# VERSION names the build, as make build does: GET /health, Sentry and
# Swagger show it. REVISION is the git commit, for the image's label. The
# two base images are written out in the FROM lines, so that Dependabot can
# update them (.github/dependabot.yml); the Go one must stay the version of
# go.mod, or newer.

# ---- build: compiles the three programs ----
FROM golang:1.27.5-alpine3.25 AS build
WORKDIR /src
# The modules first, in a layer of their own: Docker reuses it until go.mod
# or go.sum change, so a change of the code does not download them again.
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY migrations ./migrations
ARG VERSION=dev
# CGO_ENABLED=0: static programs, which need no C library in the image.
# -trimpath: no folder of the build machine inside them. -s -w: no symbol
# table and no debug information (a quarter smaller). -tags nomsgpack: gin
# without its MessagePack code (6 MB); this API reads only JSON and query
# strings, so the tag also leaves out an input format. The cache mount keeps
# the compiled packages from one build to the next; it is not part of the
# image.
ENV CGO_ENABLED=0
RUN --mount=type=cache,target=/root/.cache/go-build \
    flags="-s -w -X main.version=${VERSION}" && \
    go build -trimpath -tags nomsgpack -ldflags "$flags" -o /out/app/studya ./cmd/api && \
    go build -trimpath -ldflags "$flags" -o /out/app/migrate ./cmd/migrate && \
    go build -trimpath -ldflags "$flags" -o /out/app/healthcheck ./cmd/healthcheck
# The folder for uploaded files, empty: the final stage gives it to the user
# that the API runs as, and a new volume mounted there takes that owner. The
# two fonts of the PDF export are inside the API; their license goes with
# them, readable by everyone.
RUN mkdir -p /out/data/uploads /out/licenses && \
    install -m 0644 internal/pdfexport/fonts/LICENSE /out/licenses/DejaVu-fonts-LICENSE

# ---- final: the image that runs ----
# Distroless static: no shell, no package manager, only CA certificates (for
# HTTPS to Gemini, Brevo, Sentry and Google), time zones and the user
# nonroot (65532). Every setting comes from the environment when the
# container starts (see .env.example): no secret is in the image.
FROM gcr.io/distroless/static-debian13:nonroot AS final
ARG VERSION=dev
ARG REVISION=unknown
LABEL org.opencontainers.image.title="studya" \
      org.opencontainers.image.source="https://github.com/aytan04/studya-ai" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}"
# /app and its programs belong to root, so the user that runs them can
# neither change nor replace them. Only /data, with the uploads, belongs to
# that user. (COPY makes /app as root; WORKDIR would make it as nonroot.)
COPY --from=build /out/app /app
COPY --from=build --chown=65532:65532 /out/data /data
COPY --from=build /out/licenses /licenses
WORKDIR /app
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
# While the container starts, every 2 seconds; then every 30 seconds. The
# check gives up after 3 seconds itself.
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --start-interval=2s --retries=3 \
    CMD ["/app/healthcheck"]
ENTRYPOINT ["/app/studya"]
