# syntax=docker/dockerfile:1
FROM debian:bookworm-slim AS project-tool
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates clang-16 cmake git libstdc++-12-dev ninja-build pkg-config \
    libasound2-dev libfreetype6-dev libfontconfig1-dev libx11-dev libxext-dev \
    libxrandr-dev libxinerama-dev libxcursor-dev libxcomposite-dev libgl1-mesa-dev
ENV CC=clang-16 CXX=clang++-16
WORKDIR /ayotbi
# Build the renderer and validator from the same pinned Ayotbi sources.
ARG AYOTBI_REVISION=b234f0f7a83effb9488898877ebe975a12dad1be
RUN --mount=type=secret,id=ayotbi_source_read_token,required=true \
    set -eu; \
    printf '%s\n' '#!/bin/sh' 'exec cat /run/secrets/ayotbi_source_read_token' > /tmp/ayotbi-askpass; \
    chmod 0700 /tmp/ayotbi-askpass; \
    git init; \
    GIT_TERMINAL_PROMPT=0 GIT_ASKPASS=/tmp/ayotbi-askpass git -c credential.username=x-access-token \
        fetch --depth=1 https://github.com/whizzkid1452/Ayotbi.git "$AYOTBI_REVISION"; \
    git checkout --detach FETCH_HEAD; \
    test "$(git rev-parse HEAD)" = "$AYOTBI_REVISION"; \
    rm /tmp/ayotbi-askpass
RUN cmake -S . -B build -G Ninja -DAYOTBI_BUILD_DESKTOP=OFF -DAYOTBI_BUILD_RENDER_WORKER=ON \
    -DBUILD_TESTING=OFF -DCMAKE_BUILD_TYPE=Release && \
    cmake --build build --target ayotbi-project AyotbiRenderWorker --parallel 2

FROM golang:1.25-bookworm AS build
WORKDIR /src
COPY services/collaboration/go.mod services/collaboration/go.sum ./
RUN go mod download
COPY services/collaboration/ ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ayotbi-collaboration ./cmd/ayotbi-collaboration

FROM caddy:2.10.2-alpine AS proxy

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates ffmpeg git libasound2 libatomic1 libfontconfig1 libfreetype6 && rm -rf /var/lib/apt/lists/* && \
    useradd --system --create-home --home-dir /home/samtdi samtdi
WORKDIR /app
COPY --from=project-tool /ayotbi/build/ayotbi-project /usr/local/bin/ayotbi-project
COPY --from=project-tool ["/ayotbi/build/AyotbiRenderWorker_artefacts/Release/Ayotbi Render Worker", "/usr/local/bin/ayotbi-render-worker"]
COPY --from=build /out/ayotbi-collaboration /usr/local/bin/ayotbi-collaboration
COPY --from=proxy /usr/bin/caddy /tmp/caddy-upstream
# Render runs without privileged-port capabilities. Install a fresh binary inode
# so the upstream image's file capabilities are not carried into the runtime.
RUN install -m 0755 /tmp/caddy-upstream /usr/local/bin/caddy && rm /tmp/caddy-upstream
COPY ops/render/Caddyfile /app/Caddyfile
COPY ops/render/start.sh /app/start.sh
ENV PORT=10000 AYOTBI_LISTEN=127.0.0.1:8080 GOMEMLIMIT=160MiB GOMAXPROCS=2
ENV AYOTBI_GIT_ROOT=/tmp/samtdi-git AYOTBI_GIT_EXECUTABLE=/usr/bin/git \
    AYOTBI_PROJECT_TOOL=/usr/local/bin/ayotbi-project AYOTBI_RENDER_WORKER=/usr/local/bin/ayotbi-render-worker \
    SAMTDI_DURABLE_GIT=1
USER samtdi
# Verify the proxy is executable as the actual unprivileged runtime user.
RUN /usr/local/bin/caddy version
EXPOSE 10000
ENTRYPOINT ["bash", "/app/start.sh"]
