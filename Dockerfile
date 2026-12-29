FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
ARG TARGETOS
ARG TARGETARCH
ENV GOTOOLCHAIN=local CGO_ENABLED=0
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o /out/browser-mcp ./cmd/browser-mcp

FROM --platform=$BUILDPLATFORM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979 AS extension
RUN apt-get update && apt-get install -y --no-install-recommends openssl python3
COPY image /image
RUN python3 -I /image/pack.py /image /out

# Chrome is not in the image: the updater fetches it from Google into /chrome. The libraries it needs are.
FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979 AS base
RUN apt-get update && apt-get install -y --no-install-recommends \
        ca-certificates tzdata \
        tigervnc-standalone-server openbox \
        fonts-liberation fonts-dejavu-core fonts-noto-cjk fonts-noto-color-emoji \
        libasound2t64 libatk-bridge2.0-0t64 libatk1.0-0t64 libatspi2.0-0t64 libcairo2 libcups2t64 libcurl4t64 \
        libdbus-1-3 libexpat1 libgbm1 libglib2.0-0t64 libgtk-3-0t64 libnspr4 libnss3 libpango-1.0-0 libudev1 \
        libvulkan1 libx11-6 libxcb1 libxcomposite1 libxdamage1 libxext6 libxfixes3 libxkbcommon0 libxrandr2 \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --uid 10001 --user-group --no-create-home --home-dir /tmp browser \
    && install -d -o 10001 -g 10001 /profile /chrome /data
COPY image/google-linux-signing-key.asc /usr/share/keyrings/google-chrome.asc
COPY image/openbox.xml /etc/xdg/openbox/rc.xml
COPY --chmod=755 image/native /usr/local/lib/browser-mcp/native
COPY --from=extension /out/ /
# The root is read-only; what Chrome keeps in a home directory need not outlive the container.
ENV HOME=/tmp
USER 10001:10001

# Only for image/test.sh: stand-ins for the program's `native`, for hand and for egress.
FROM base AS test
USER root
RUN apt-get update && apt-get install -y --no-install-recommends python3 python3-websocket xdotool \
    && rm -rf /var/lib/apt/lists/*
COPY image/test /opt/test
COPY --chmod=755 image/test/native.py /usr/local/bin/browser-mcp
RUN python3 -I /opt/test/allow.py
USER 10001:10001

# The first version's gate, to try from a phone on the same Wi-Fi: deploy/bare/try.sh.
FROM build AS bare-build
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -buildvcs=false -ldflags="-s -w -buildid=" -o /out/bare ./cmd/bare

FROM base AS bare
USER root
RUN apt-get update && apt-get install -y --no-install-recommends qrencode && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/browser-mcp /usr/local/bin/browser-mcp
COPY --from=bare-build /out/bare /usr/local/bin/bare
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/bare"]

FROM base
COPY --from=build /out/browser-mcp /usr/local/bin/browser-mcp
ENTRYPOINT ["/usr/local/bin/browser-mcp"]
