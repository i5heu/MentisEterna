# syntax=docker/dockerfile:1

FROM node:22-bookworm-slim AS frontend-builder
WORKDIR /src/frontend

COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci

COPY frontend/ ./
RUN npm run build

FROM golang:1.27-bookworm AS go-builder
WORKDIR /src

RUN apt-get update \
    && apt-get install -y --no-install-recommends gcc libc6-dev \
    && rm -rf /var/lib/apt/lists/*

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY pkg/ ./pkg/
COPY lib/ ./lib/
COPY --from=frontend-builder /src/FrontEndDist ./FrontEndDist/

RUN CGO_ENABLED=1 go build \
    -trimpath \
    -ldflags="-s -w" \
    -o /out/mentis-server \
    ./cmd/server

FROM debian:bookworm-slim
WORKDIR /app

RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        ca-certificates \
        sqlite3 \
        ffmpeg \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --system --uid 10001 --home-dir /app --shell /usr/sbin/nologin mentis

COPY --from=go-builder /out/mentis-server /app/mentis-server
COPY --from=go-builder /src/FrontEndDist /app/FrontEndDist
COPY --from=go-builder /src/lib /app/lib
# Baked default non-secret config (override by mounting config.toml here).
COPY config.container.toml /app/config.toml
# Overridable copy of the fully-documented template for reference.
COPY config.default.toml /app/config.default.toml

# The server runs as an unprivileged user; /data holds the database and media
# cache. Bind-mounts must be writable by uid 10001 (see compose.yaml).
RUN mkdir -p /data && chown -R mentis:mentis /app /data

USER mentis

EXPOSE 8080
VOLUME ["/data"]

ENTRYPOINT ["/app/mentis-server", "-config", "/app/config.toml"]
