# syntax=docker/dockerfile:1

# ---- build ----
FROM golang:1.26-trixie AS build
RUN apt-get update && apt-get install -y --no-install-recommends curl unzip pkg-config && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

# libdave (Discord voice E2EE) via godave's install script, which ships in the module cache.
# The libdave version must match what the godave version expects (see godave's libdave/release.txt).
ARG LIBDAVE_VERSION=v1.1.0
ENV PKG_CONFIG_PATH=/root/.local/lib/pkgconfig
RUN GODAVE_DIR="$(go list -m -f '{{.Dir}}' github.com/disgoorg/godave)" && \
    NON_INTERACTIVE=1 SHELL=/bin/sh sh "$GODAVE_DIR/scripts/libdave_install.sh" "$LIBDAVE_VERSION" && \
    pkg-config --exists dave

COPY . .
RUN CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o /out/bot ./cmd/bot

# ---- runtime ----
FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates ffmpeg curl && rm -rf /var/lib/apt/lists/*

# yt-dlp changes often to keep up with YouTube; rebuild the image to update it.
RUN curl -fsSL -o /usr/local/bin/yt-dlp https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp_linux && \
    chmod +x /usr/local/bin/yt-dlp
# yt-dlp needs a JavaScript runtime for full YouTube support.
COPY --from=denoland/deno:bin /deno /usr/local/bin/deno

COPY --from=build /root/.local/lib/libdave.so /usr/local/lib/
RUN ldconfig
COPY --from=build /out/bot /usr/local/bin/bot

RUN useradd --system --create-home --home-dir /data bot
USER bot
WORKDIR /data
ENV DB_PATH=/data/bot.db WEB_ADDR=:8080
EXPOSE 8080
VOLUME ["/data"]
ENTRYPOINT ["/usr/local/bin/bot"]
