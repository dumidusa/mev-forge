# W5.6: the liquidation bot as one small static image (docs/DEPLOY.md).
#   build:  docker build -t liqbot .
#   run:    docker compose up -d        (keys from .env, never baked into the image)
# GO_IMAGE: override with a mirror if Docker Hub rate-limits you (e.g. mirror.gcr.io/library/golang:1.24.7-bookworm)
ARG GO_IMAGE=golang:1.24.7-bookworm
FROM ${GO_IMAGE} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
# static binary: no libc in the final image (liqbot does not use sqlite / cgo)
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/liqbot ./cmd/liqbot

# distroless: CA certificates, no shell, no package manager; runs as a non-root user
FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/liqbot /app/liqbot
COPY config /app/config
# data/ (caches, kill state) and results/ (reports) are volumes: they survive a new image
VOLUME ["/app/data", "/app/results"]
EXPOSE 9108
ENTRYPOINT ["/app/liqbot"]
CMD ["detect", "-duration", "168h", "-modules", "m1", "-metrics-addr", "0.0.0.0:9108"]
