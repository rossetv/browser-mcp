#!/bin/sh
# Starts the whole stack with made-up sites and a pretend Cloudflare Access.
set -eu
cd "$(dirname "$0")/.."
docker build -q --target dev -t browser-mcp-dev:local . >/dev/null
docker compose -p browser-mcp-dev --env-file e2e/dev.env -f deploy/compose.yml -f e2e/compose.yml up -d --wait
port=$(sed -n 's/^DEV_PORT=//p' e2e/dev.env)
cat <<END
Your page:    https://browser.localhost:${DEV_PORT:-$port}/
Claude's door: https://browser.localhost:${DEV_PORT:-$port}/mcp
The certificate is made for this image alone, so your browser will warn once.
The sample account is sam@example.com, password harbour-lantern-7.
Chrome is fetched at the first start, which takes some minutes.
Stop it with: docker compose -p browser-mcp-dev --env-file e2e/dev.env -f deploy/compose.yml -f e2e/compose.yml down
END
