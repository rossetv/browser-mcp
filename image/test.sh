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
gate=$net-gate

cleanup() {
    docker rm -f -v "$egress" "$browser" "$hand" "$gate" >/dev/null 2>&1 || true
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

# hand shares a network with the gate and one that leads out, and the gate is on both too: which of
# the two it comes by is Docker's choice, so hand is asked by name, as the gate asks it.
ask='
import urllib.request
try:
    urllib.request.urlopen("http://browser:7000/state", timeout=3)
    print("answered")
except OSError:
    print("nothing")'
neighbour() {
    docker run --rm --network "$1" --entrypoint python3 "$tested" -I -c "$ask"
}
refused() {
    [ "$(neighbour "$wheel")$(neighbour "$out")" = nothingnothing ] || { echo "hand answers who is not the gate $1"; exit 1; }
}
docker network create --internal "$wheel" >/dev/null
docker network create --internal "$out" >/dev/null
# shellcheck disable=SC2086
docker create --name "$hand" --hostname browser --network "$wheel" $confined \
    --security-opt seccomp=deploy/seccomp.json -v /profile "$released" hand >/dev/null
docker network connect "$out" "$hand"
docker start "$hand" >/dev/null
refused "while there is no gate"
docker create --name "$gate" --network "$wheel" --network-alias gate --entrypoint sleep "$tested" infinity >/dev/null
docker network connect --alias gate "$out" "$gate"
docker start "$gate" >/dev/null
for again in start restart; do
    tries=0
    until [ "$(docker exec "$gate" python3 -I -c "$ask")" = answered ]; do
        tries=$((tries + 1))
        [ "$tries" -lt 15 ] || { echo "no answer to the gate after a $again"; docker logs "$hand"; exit 1; }
        sleep 1
    done
    refused "after a $again"
    docker exec "$hand" /usr/local/bin/browser-mcp health hand
    [ "$again" = restart ] || docker restart "$hand" "$gate" >/dev/null
done
echo "ok   hand answers the gate and this machine alone"

docker network create --internal "$net" >/dev/null
docker run -d --name "$egress" --network "$net" --network-alias egress --entrypoint python3 "$tested" -I /opt/test/egress.py >/dev/null
# shellcheck disable=SC2086
docker run --rm --name "$browser" --network "$net" --hostname browser $confined \
    --security-opt seccomp=deploy/seccomp.json --shm-size 512m --pids-limit 512 \
    -v /profile -v "$volume:/chrome:ro" --entrypoint python3 "$tested" -I /opt/test/hand.py
echo "image: all checks passed"
