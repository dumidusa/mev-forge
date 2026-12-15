# syntax=docker/dockerfile:1
# liqbot: the Base liquidation bot as one small static image (docs/DEPLOY.md).
#   build:  docker compose build            (or: docker build -t liqbot .)
#   run:    docker compose up -d            (DRY RUN by default; keys come from .env, never baked into the image)
# GO_IMAGE: override with a mirror if Docker Hub rate-limits you (e.g. mirror.gcr.io/library/golang:1.27.5-bookworm)
ARG GO_IMAGE=golang:1.27.5-bookworm

# ---- stage 1: build a static binary --------------------------------------------------------------------------
FROM ${GO_IMAGE} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev
# static binary: no libc in the final image (liqbot does not use sqlite / cgo); caches make rebuilds fast
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/liqbot ./cmd/liqbot

# ---- stage 2: run ----------------------------------------------------------------------------------------------
# distroless: CA certificates only - no shell, no package manager; runs as a non-root user (uid 65532)
FROM gcr.io/distroless/static-debian12:nonroot
ARG VERSION=dev
LABEL org.opencontainers.image.title="liqbot" \
      org.opencontainers.image.description="Base liquidation bot: detect -> simulate -> build (dry run by default)" \
      org.opencontainers.image.source="https://github.com/dumidusa/mev-forge" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.version="${VERSION}"
WORKDIR /app
COPY --from=build /out/liqbot /app/liqbot
COPY config /app/config
# data/ (caches, kill state) and results/ (reports) are volumes: they survive a new image
VOLUME ["/app/data", "/app/results"]
EXPOSE 9108
# healthy = the /metrics server answers; the first start can take minutes (market discovery), hence start-period
HEALTHCHECK --interval=30s --timeout=5s --start-period=10m --retries=3 CMD ["/app/liqbot", "healthcheck"]
ENTRYPOINT ["/app/liqbot"]
# no -live flag = dry run: decides and builds, never sends a transaction
CMD ["detect", "-duration", "168h", "-modules", "m1", "-metrics-addr", "0.0.0.0:9108"]
