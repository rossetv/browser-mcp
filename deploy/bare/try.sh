#!/bin/sh
# Tries the browser from a phone on the same Wi-Fi, then deletes all of it.
#
#   sh deploy/bare/try.sh [address of the first page]
#   sh deploy/bare/try.sh --self-test
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)

firewall=${BARE_FIREWALL:-/usr/libexec/ApplicationFirewall/socketfilterfw}
port=8443
project=browser-mcp-bare
started_docker=
was_blocking=
was_docker=
watchdog=
hour_up=
selftest=
files="-f $here/compose.yaml"
first=https://www.airbnb.com/login

case ${1:-} in
--self-test)
    selftest=1
    files="$files -f $here/compose.selftest.yaml"
    first=http://harbourstays.example/
    ;;
?*) first=$1 ;;
esac

# shellcheck disable=SC2086
compose() { docker compose --progress quiet --project-directory "$here" $files "$@"; }

say() { printf '%s\n' "$*"; }

# A Return pressed while the script was busy would answer the next question.
forget_typed() { [ ! -t 0 ] || perl -MPOSIX -e 'tcflush(0, TCIFLUSH)'; }

press_return() {
    forget_typed
    printf 'Then press Return here. '
    read -r answer
}

pause() {
    printf '\n%s\n' "$1"
    press_return || exit 1
}

blocking() { "$firewall" --getglobalstate 2>/dev/null | grep -q 'State = 2'; }
# Docker can be shut out on its own, which turning off "Block all" does not change.
docker_blocked() { "$firewall" --getappblocked /Applications/Docker.app 2>/dev/null | grep -q 'is blocked'; }

# What is still to be put back the way it was.
to_restore() {
    { [ -n "$was_blocking" ] && ! blocking; } || { [ -n "$was_docker" ] && ! docker_blocked; }
}

restore_steps() {
    say "System Settings, Network, Firewall, Options:"
    [ -z "$was_docker" ] || say "set Docker back to Block incoming connections,"
    [ -z "$was_blocking" ] || say "turn Block all incoming connections back on."
}

running_log() { compose logs --no-log-prefix --no-color gate 2>/dev/null; }

# A page that does not open must not end the run, and with it the sign-ins.
open_next() {
    compose exec -T gate bare open "$1" || say "That page did not open. Please note that."
}

gate_stopped() { [ -z "$(compose ps -q --status running gate)" ]; }

# Fails when Docker cannot say, which is not the same as nothing being left.
left_over() {
    filter=label=com.docker.compose.project=$project
    docker ps -aq --filter "$filter" &&
        docker volume ls -q --filter "$filter" &&
        docker network ls -q --filter "$filter"
}

cleanup() {
    status=$?
    trap '' INT TERM HUP USR1
    set +e
    # A signal during a redirected command leaves its redirect on the trap.
    exec >&3 2>&4
    [ -z "$hour_up" ] || { say ""; say "The hour is up, so this stops now."; }
    [ -z "$watchdog" ] || kill "$watchdog" 2>/dev/null
    if docker info >/dev/null 2>&1; then
        say ""
        say "Stopping, and deleting everything, the sign-ins too..."
        compose down -v --remove-orphans --timeout 30 >/dev/null 2>&1
    fi
    if left=$(left_over 2>/dev/null) && [ -z "$left" ]; then
        say "Nothing is left: no container, volume or network."
    else
        say ""
        say "The sign-ins could not be deleted."
        say "Start Docker, then run this script again."
        status=1
    fi
    if [ -n "$started_docker" ]; then
        say "Stopping Docker Desktop, which this script started."
        docker desktop stop >/dev/null 2>&1
    fi
    trap 'say ""; say "Remember to put the firewall back."; restore_steps; exit 1' INT TERM HUP
    while to_restore; do
        say ""
        say "Now put your firewall back as it was."
        restore_steps
        press_return || {
            say "Remember to do it."
            break
        }
    done
    exit "$status"
}

# The port is on the Wi-Fi address alone. The self-test's phone is this computer, whose
# firewall may refuse even its own connections there, so it stays on the loopback.
ip=${BARE_IP:-}
[ -z "$selftest" ] || ip=127.0.0.1
if [ -z "$ip" ]; then
    wifi=$(networksetup -listallhardwareports | awk '/Hardware Port: Wi-Fi/ { getline; print $2 }')
    ip=$(ipconfig getifaddr "$wifi" 2>/dev/null || true)
fi
if [ -z "$ip" ]; then
    say "This computer is not on Wi-Fi. Connect it, then run this again."
    exit 1
fi
# What compose.yaml asks for, also to take down what an earlier run left.
BARE_ADDR=$ip:$port
BARE_SECRET=$(openssl rand -hex 16)
BARE_FIRST=$first
export BARE_ADDR BARE_SECRET BARE_FIRST

exec 3>&1 4>&2
trap cleanup EXIT
trap 'exit 1' INT TERM HUP
trap 'hour_up=1; exit 1' USR1

if ! docker info >/dev/null 2>&1; then
    say "Starting Docker Desktop..."
    started_docker=1
    open -a Docker
    i=0
    until docker info >/dev/null 2>&1; do
        i=$((i + 1))
        [ "$i" -lt 90 ] || { say "Docker Desktop did not start."; exit 1; }
        sleep 2
    done
fi

if [ -z "$selftest" ]; then
    say "This puts a browser on your Wi-Fi for at most an hour, and then deletes it."
    say "Press Ctrl-C at any time to stop and delete it."
    say "If this window dies or is closed, run this script again to delete what is left."
    while blocking || docker_blocked; do
        say ""
        say "Your Mac's firewall blocks the phone. For now, in"
        say "System Settings, Network, Firewall, Options:"
        if blocking; then
            was_blocking=1
            say "turn off Block all incoming connections,"
        fi
        if docker_blocked; then
            was_docker=1
            say "and set Docker to Allow incoming connections."
        fi
        press_return || exit 1
    done
    pause "Connect your phone to the same Wi-Fi as this Mac, and turn off any VPN on it.
Only do this on your own home Wi-Fi, not a guest or public one."
    # The hour.
    (
        n=0
        while [ "$n" -lt 360 ]; do
            sleep 10
            kill -0 $$ 2>/dev/null || exit 0
            n=$((n + 1))
        done
        kill -USR1 $$
    ) >/dev/null 2>&1 &
    watchdog=$!
fi

compose down -v --remove-orphans >/dev/null 2>&1 || true
say ""
say "Getting ready. The first time takes a few minutes."
compose build -q >/dev/null
compose up -d >/dev/null
say "Fetching Chrome from Google (more than 100 MB)..."
waited=0
until running_log | grep -q '^bare: ready'; do
    if compose logs --no-color updater 2>/dev/null | grep -q 'Chrome was not updated'; then
        say "Chrome could not be fetched from Google. What the updater wrote:"
        compose logs --no-color --tail 5 updater
        say "Check this Mac's internet connection, then run this script again."
        exit 1
    fi
    if gate_stopped || [ "$waited" -ge 900 ]; then
        say "It did not start. What it wrote:"
        compose logs --no-color --tail 15 gate updater browser
        exit 1
    fi
    sleep 3
    waited=$((waited + 3))
done
running_log | grep '^bare: the first page did not load' || true
link=https://$BARE_ADDR/k/$BARE_SECRET
say "Ready, after $waited seconds."

if [ -n "$selftest" ]; then
    cd "$repo"
    go run ./cmd/bare phone -link "$link" -shots "${BARE_SHOTS:-}"
    say ""
    say "Self-test passed."
    exit 0
fi

say ""
compose exec -T gate qrencode -t ANSIUTF8 -m 2 "$link"
say ""
say "Point your phone's camera at this code and open it in Safari."
say "Or type this address into Safari. It works once:"
say ""
say "  $link"
say ""
say "If it does not open, check the phone is on the same Wi-Fi, with no VPN."
say "If the page is blank or not found, the link was already used:"
say "press Ctrl-C and run this script again."
say ""
say "Safari says the connection is not private. That is this Mac's own certificate."
say "Tap Show Details, then \"visit this website\", then Visit Website."
say "Only do this on your own home Wi-Fi, not a guest or public one."

pause "On the phone, sign in to Airbnb with an emailed code or your password.
If the keyboard does not open, tap the field once more.
Do not tap \"Give back to Claude\" until this window tells you to.
If you already did, reload the page on your phone to take control again."
open_next https://accounts.google.com/
pause "Google's sign-in page is now on your phone. Sign in to Google."
open_next https://www.airbnb.com/login
pause "Airbnb is on your phone again. If it shows you signed in, log out in its menu.
Then tap \"Continue with Google\" and finish signing in."

# Only what is written from here on counts: the button may have been tapped before.
before=$(running_log | grep -c '^bare: gave back' || true)
say ""
say "Now tap \"Give back to Claude\" on your phone."
say "If you do not see that button, reload the page first."
while :; do
    log=$(running_log)
    given=$(printf '%s\n' "$log" | grep -c '^bare: gave back' || true)
    outcomes=$(printf '%s\n' "$log" | grep '^bare: \(attached\|could not attach\)' || true)
    # One outcome follows each hand-back, so an earlier one is not taken for this one.
    [ "$given" -le "$before" ] || [ "$(printf '%s\n' "$outcomes" | grep -c .)" -lt "$given" ] || break
    if gate_stopped; then
        say "The browser stopped before the hand-back was done, so this cannot go on."
        exit 1
    fi
    sleep 2
done
outcome=$(printf '%s\n' "$outcomes" | tail -n 1)
case $outcome in
"bare: could not attach"*)
    say "$outcome"
    say "Claude's side could not connect to the browser. Please note that."
    ;;
*) say "Claude's side connected to the browser and loaded the page again." ;;
esac
say ""
say "Reload the page on your phone (the round arrow next to the address)."
forget_typed
printf 'Are you still signed in? Type y or n, then press Return. '
read -r answer || answer=
case $answer in
y* | Y*) say "Noted: still signed in." ;;
n*  | N*) say "Noted: not signed in. Please write down what the phone shows." ;;
*) say "Noted: not checked." ;;
esac
pause "All done. Look around for as long as you like."
