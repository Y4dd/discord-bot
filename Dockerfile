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

# yt-dlp changes often to keep up with YouTube; rebuild the image to update it.
# This is the unpacked version: the single file unpacks itself into 85 MB of temporary files for every song.
RUN curl -fsSL -o /tmp/yt-dlp.zip https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp_linux.zip && \
    unzip -q /tmp/yt-dlp.zip -d /opt/yt-dlp && chmod -R a+rX /opt/yt-dlp && chmod a+x /opt/yt-dlp/yt-dlp_linux

COPY . .
RUN CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o /out/bot ./cmd/bot

# ---- runtime ----
FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates ffmpeg curl && rm -rf /var/lib/apt/lists/*

COPY --from=build /opt/yt-dlp /opt/yt-dlp
RUN ln -s /opt/yt-dlp/yt-dlp_linux /usr/local/bin/yt-dlp && yt-dlp --version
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
