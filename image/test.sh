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
wheel=$net-wheel
out=$net-out
hand=$net-hand
proxy=$net-proxy

cleanup() {
    docker rm -f -v "$egress" "$browser" "$hand" "$proxy" >/dev/null 2>&1 || true
    docker network rm "$net" "$wheel" "$out" >/dev/null 2>&1 || true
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

# What a neighbour on a network gets from hand when it asks as the gate does.
asked() {
    docker run --rm --network "$1" --entrypoint python3 "$tested" -I -c '
import urllib.request
try:
    urllib.request.urlopen("http://browser:7000/state", timeout=3)
    print("answered")
except OSError:
    print("nothing")'
}
docker network create --internal "$wheel" >/dev/null
docker network create --internal "$out" >/dev/null
# shellcheck disable=SC2086
docker create --name "$hand" --hostname browser --network "$wheel" $confined \
    --security-opt seccomp=deploy/seccomp.json -v /profile "$released" hand >/dev/null
docker network connect "$out" "$hand"
docker start "$hand" >/dev/null
sleep 2
[ "$(asked "$wheel")$(asked "$out")" = nothingnothing ] || { echo "hand serves with no egress to tell its networks apart"; exit 1; }
docker logs "$hand" 2>&1 | grep -q egress || { echo "hand does not say why it serves nobody"; exit 1; }
docker exec "$hand" /usr/local/bin/browser-mcp health hand
docker run -d --name "$proxy" --network "$out" --network-alias egress --entrypoint sleep "$released" infinity >/dev/null
for again in start restart; do
    tries=0
    until [ "$(asked "$wheel")" = answered ]; do
        tries=$((tries + 1))
        [ "$tries" -lt 15 ] || { echo "no answer to the gate's network after a $again"; docker logs "$hand"; exit 1; }
    done
    [ "$(asked "$out")" = nothing ] || { echo "hand answers the network out after a $again"; exit 1; }
    docker exec "$hand" /usr/local/bin/browser-mcp health hand
    [ "$again" = restart ] || docker restart "$hand" >/dev/null
done
echo "ok   hand answers the gate's network and this machine alone"

docker network create --internal "$net" >/dev/null
docker run -d --name "$egress" --network "$net" --network-alias egress --entrypoint python3 "$tested" -I /opt/test/egress.py >/dev/null
# shellcheck disable=SC2086
docker run --rm --name "$browser" --network "$net" --hostname browser $confined \
    --security-opt seccomp=deploy/seccomp.json --shm-size 512m --pids-limit 512 \
    -v /profile -v "$volume:/chrome:ro" --entrypoint python3 "$tested" -I /opt/test/hand.py
echo "image: all checks passed"
