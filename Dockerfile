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

# Debian's newest source of Xvnc with TigerVNC's own fix, which no Debian package has yet. Once one does, the
# patch no longer applies and stops the build: this stage, the patch and the COPY of its result can then go.
FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979 AS xvnc
RUN sed -i 's/^Types: deb$/Types: deb deb-src/' /etc/apt/sources.list.d/debian.sources \
    && apt-get update && apt-get build-dep -y --no-install-recommends tigervnc
COPY image/xvnc-mouse.patch /
WORKDIR /build
RUN apt-get source tigervnc && cd tigervnc-*/ && patch -p1 </xvnc-mouse.patch \
    && DEB_BUILD_OPTIONS="nocheck nodoc parallel=$(nproc)" dpkg-buildpackage -b -uc -us \
    && cp debian/tigervnc-standalone-server/usr/bin/Xtigervnc /

# Chrome is not in the image: the updater fetches it from Google into /chrome. The libraries it needs are.
FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979 AS base
RUN apt-get update && apt-get install -y --no-install-recommends \
        ca-certificates tzdata \
        tigervnc-standalone-server openbox \
        fonts-liberation fonts-dejavu-core fonts-noto-core fonts-noto-cjk fonts-noto-color-emoji \
        fonts-crosextra-carlito fonts-crosextra-caladea \
        libasound2t64 libatk-bridge2.0-0t64 libatk1.0-0t64 libatspi2.0-0t64 libcairo2 libcups2t64 libcurl4t64 \
        libdbus-1-3 libexpat1 libgbm1 libglib2.0-0t64 libgtk-3-0t64 libnspr4 libnss3 libpango-1.0-0 libudev1 \
        libvulkan1 libx11-6 libxcb1 libxcomposite1 libxdamage1 libxext6 libxfixes3 libxkbcommon0 libxrandr2 \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --uid 10001 --user-group --no-create-home --home-dir /tmp browser \
    && install -d -o 10001 -g 10001 /profile /chrome /data
COPY image/google-linux-signing-key.asc /usr/share/keyrings/google-chrome.asc
COPY --from=xvnc /Xtigervnc /usr/bin/Xtigervnc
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

FROM build AS devbuild
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -buildvcs=false -o /out/browser-mcp-dev ./cmd/dev

# Only for `make dev` and the end-to-end tests: pretend Cloudflare Access and made-up web sites, behind
# certificates of an authority that only this image trusts and whose key does not outlive this step.
FROM base AS dev
USER root
RUN mkdir /dev-tls && cd /tmp \
    && openssl req -x509 -newkey rsa:2048 -noenc -days 3650 -subj "/CN=browser-mcp development" \
        -keyout ca.key -out /usr/local/share/ca-certificates/browser-mcp-dev.crt \
        -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign" \
    && printf '%s\n' "basicConstraints=CA:FALSE" "extendedKeyUsage=serverAuth" \
        "subjectAltName=DNS:browser.localhost,DNS:harbour.cloudflareaccess.com,DNS:harbourstays.example,DNS:signin.lighthouse.example,DNS:pay.tidepay.example,DNS:ferrytimes.example,DNS:harbourstays.example.secure-sign-in.account-check.example" >san \
    && openssl req -newkey rsa:2048 -noenc -subj "/CN=browser-mcp development sites" -keyout /dev-tls/leaf.key -out leaf.csr \
    && openssl x509 -req -in leaf.csr -CA /usr/local/share/ca-certificates/browser-mcp-dev.crt -CAkey ca.key \
        -set_serial 1 -days 3650 -extfile san -out /dev-tls/leaf.crt \
    && rm ca.key leaf.csr san && chmod 644 /dev-tls/leaf.key \
    && update-ca-certificates \
    && printf '{"CACertificates":["%s"]}\n' "$(openssl x509 -in /usr/local/share/ca-certificates/browser-mcp-dev.crt -outform DER | base64 -w0)" \
        >/etc/opt/chrome/policies/managed/browser-mcp-dev.json
COPY --from=build /out/browser-mcp /usr/local/bin/browser-mcp
COPY --from=devbuild /out/browser-mcp-dev /usr/local/bin/browser-mcp-dev
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/browser-mcp"]

FROM base
COPY --from=build /out/browser-mcp /usr/local/bin/browser-mcp
ENTRYPOINT ["/usr/local/bin/browser-mcp"]
