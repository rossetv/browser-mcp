#!/bin/sh
# Builds the image and checks it with Docker. Chrome is fetched once into a volume that later runs reuse.
set -eu
cd "$(dirname "$0")/.."

released=browser-mcp-image-test:released
tested=browser-mcp-image-test:test
volume=browser-mcp-test-chrome
net=browser-mcp-image-test-$$
egress=$net-egress
browser=$net-browser

cleanup() {
    docker rm -f -v "$egress" "$browser" >/dev/null 2>&1 || true
    docker network rm "$net" >/dev/null 2>&1 || true
}
trap cleanup EXIT
trap 'exit 1' INT TERM

docker build -q -t "$released" . >/dev/null
docker build -q --target test -t "$tested" . >/dev/null

confined="--read-only --tmpfs /tmp --tmpfs /run:mode=1777 --cap-drop ALL --security-opt no-new-privileges"

# openbox brings python3, so the stand-ins are looked for by name.
# shellcheck disable=SC2086
docker run --rm $confined --network none --entrypoint sh "$released" -ec '
    [ "$(id -u)" = 10001 ]
    [ "$(head -c 4 /usr/local/bin/browser-mcp | tail -c 3)" = ELF ]
    if [ -e /opt/test ] || command -v xdotool; then echo "test files"; exit 1; fi
    if grep -r -l "PRIVATE KEY" /usr/local /etc/opt /usr/share/google-chrome; then echo "a key"; exit 1; fi
    if ls -d /etc/apt/sources.list.d/*google* /chrome/* 2>/dev/null; then echo "Chrome or its apt source"; exit 1; fi
'
[ "$(docker image inspect -f '{{json .Config.Entrypoint}}' "$released")" = '["/usr/local/bin/browser-mcp"]' ]
echo "ok   the released image holds no test file, key or Chrome"

# shellcheck disable=SC2086
docker run --rm -i $confined -v "$volume:/chrome" --entrypoint sh "$released" -s <image/test/fetch.sh

# The two Qt shims are for a KDE desktop and are loaded only there.
# shellcheck disable=SC2086
docker run --rm $confined --network none -v "$volume:/chrome:ro" --entrypoint sh "$released" -ec '
    cd /chrome/current/opt/google/chrome
    for file in chrome chrome_crashpad_handler *.so; do
        case $file in libqt*) continue ;; esac
        found=$(ldd "$file" 2>&1)
        case $found in *"not found"*) echo "$file: $found"; exit 1 ;; esac
    done
'
echo "ok   every library Chrome needs is there"

docker network create --internal "$net" >/dev/null
docker run -d --name "$egress" --network "$net" --network-alias egress --entrypoint python3 "$tested" -I /opt/test/egress.py >/dev/null
# shellcheck disable=SC2086
docker run --rm --name "$browser" --network "$net" --hostname browser $confined \
    --security-opt seccomp=deploy/seccomp.json --shm-size 512m --pids-limit 512 \
    -v /profile -v "$volume:/chrome:ro" --entrypoint python3 "$tested" -I /opt/test/hand.py
echo "image: all checks passed"
