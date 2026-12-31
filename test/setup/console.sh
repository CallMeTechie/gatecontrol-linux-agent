#!/usr/bin/env bash
# Set-up in the console (gatecontrol-agent setup <server>) and the page in the home network, in a freshly installed system:
#
#   sudo test/setup/console.sh <base image> <package>
#
# Like run.sh: a container with systemd, scripts/bootmock as GateControl. Needs root, docker, go, python3, openssl. The variables of
# run.sh apply.
# shellcheck disable=SC2015,SC2016,SC2086 # texts for the shell in the container; lists of arguments
set -euo pipefail
base=$1 package=$2
root=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d)
box="gc-console-$$"
port=$((20000 + RANDOM % 20000))
mock=''

finish() {
  rc=$?
  if [ "$rc" -ne 0 ]; then
    echo "--- FAILED ($base) ---"
    cat "$work/out" 2>/dev/null || true
    docker exec "$box" journalctl --no-pager -n 40 -u gatecontrol-agent-setup -u gatecontrol-agent-setup-web -u gatecontrol-agent 2>/dev/null || true
  fi
  docker rm -f "$box" >/dev/null 2>&1 || true
  [ -z "$mock" ] || kill "$mock" 2>/dev/null || true
  ip link delete gc-boothub 2>/dev/null || true
  rm -rf "$work"
  exit "$rc"
}
trap finish EXIT
say() { printf '\n### %s\n' "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
in_box() { docker exec "$box" "$@"; }
sh_box() { docker exec "$box" sh -c "$1"; }
until_ok() {
  local n=$1 what=$2; shift 2
  for _ in $(seq "$n"); do if "$@" >/dev/null 2>&1; then echo "ok: $what"; return 0; fi; sleep 1; done
  fail "$what"
}
booted() { case $(in_box systemctl is-system-running 2>/dev/null) in running | degraded) true ;; *) false ;; esac; }
mock_runs() { # <old>
  [ -z "$mock" ] || { kill "$mock"; wait "$mock" 2>/dev/null || true; ip link delete gc-boothub 2>/dev/null || true; }
  BOOTMOCK_OLD=$1 BOOTMOCK_NO_WG=${GC_TEST_NO_WG:-} "$work/bootmock" ":$port" "$port" "$work/cert.pem" "$work/key.pem" >"$work/mock.log" 2>&1 &
  mock=$!
  until_ok 20 'the stand-in runs' grep ready "$work/mock.log"
}

openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj '/CN=gate.example.test' -addext 'subjectAltName=DNS:gate.example.test' \
  -keyout "$work/key.pem" -out "$work/cert.pem" 2>/dev/null
(cd "$root" && go build -o "$work/bootmock" ./scripts/bootmock)
mkdir "$work/build"
cp "$root"/test/setup/{Dockerfile,prepare.sh,page.sh,own-sshd.sh} "$work/build/"
: >"$work/build/extra-ca.crt"; [ -z "${GC_TEST_EXTRA_CA:-}" ] || cp "$GC_TEST_EXTRA_CA" "$work/build/extra-ca.crt"
cp "$work/cert.pem" "$work/build/ca.crt"
case $package in *.deb) cp "$package" "$work/build/package.deb" ;; *.rpm) cp "$package" "$work/build/package.rpm" ;; *) cp "$package" "$work/build/package.pkg.tar.zst" ;; esac
docker build -q ${GC_TEST_DOCKER_BUILD:-} --build-arg "BASE=$base" -t "$box" "$work/build" >/dev/null
mock_runs ''
docker run -d --name "$box" --hostname appserver --privileged --cgroupns=private --tmpfs /run --tmpfs /run/lock --tmpfs /tmp \
  --add-host gate.example.test:host-gateway --add-host vpn.example.test:host-gateway ${GC_TEST_DOCKER_RUN:-} "$box" >/dev/null
until_ok 90 'the computer runs' booted
in_box sh /prepare.sh package >"$work/out" 2>&1 || fail 'the package does not install'
gate="gate.example.test:$port"
address=$(sh_box "hostname -i | cut -d' ' -f1")

# console <seconds> <second:key,…> <arguments …>: as kim, through sudo, in a terminal
console() {
  local secs=$1 keys=$2; shift 2
  python3 -I "$root/test/setup/tty.py" 100 "$secs" "$keys" docker exec -it -u kim -e LANG=de_DE.UTF-8 -e TERM=xterm "$box" \
    sudo --preserve-env=LANG,TERM gatecontrol-agent setup "$@" | sed 's/\x1b\[[0-9;]*m//g; s/\r$//' >"$work/out"
}
has() { grep -qF -- "$1" "$work/out" || fail "missing: $1"; }
hasnt() { ! grep -qF -- "$1" "$work/out" || fail "it says: $1"; }
nothing_left() { until_ok "${2:-10}" "$1: nothing is left" sh_box '! systemctl list-units --all --no-legend "gatecontrol-agent-setup*" | grep . && ! ss -Htln | grep ":8765 "'; }
untouched() { in_box test ! -e /var/lib/gatecontrol-agent/token && ! sh_box 'PATH=/usr/sbin:/usr/bin command -v sshd' >/dev/null || fail "$1: something was changed"; }

say 'wrong arguments change nothing'
for a in "$gate --name a{b}" "$gate --user root" "$gate --user nobody" 'http://gate.example.test' '--lan' "$gate --lan --unsinn"; do
  console 8 '' $a; hasnt '[exit] 0'; hasnt K7QM-4RXD
done
untouched 'wrong arguments'

say 'declined in GateControl'
console 14 '' "$gate" --name nein
has 'In GateControl abgelehnt'; has 'Taste 1: noch einmal'
nothing_left declined; untouched declined

say 'stopped while it waits (Ctrl+C), and the terminal goes away'
console 3 '' "$gate"
has K7QM-4RXD; has 'Terminal mit Konto kim'; has 'Abgebrochen'
nothing_left 'Ctrl+C'; untouched 'Ctrl+C'
docker exec -d -u kim "$box" sudo gatecontrol-agent setup "$gate" --name nein --lan
until_ok 20 'the page is open' sh_box 'ss -Htln | grep ":8765 "'
[ "$(sh_box 'ss -Htln' | awk '/:8765 / { print $4 }')" = "$address:8765" ] || fail 'it listens elsewhere'
[ "$(curl -s --noproxy '*' -o /dev/null -w '%{http_code}' "http://$address:8765/")" = 200 ] || fail 'a neighbour does not reach the page'
[ "$(curl -s --noproxy '*' -o /dev/null -w '%{http_code}' -H 'Host: evil.example.net:8765' "http://$address:8765/")" = 421 ] || fail 'another name works'
[ "$(curl -s --noproxy '*' -o /dev/null -w '%{http_code}' -H 'X-GateControl-Setup: x' "http://$address:8765/api/info")" = 401 ] || fail 'without the PIN'
! in_box curl -sS -m 3 http://127.0.0.1:8765/ >/dev/null 2>&1 || fail 'it listens on 127.0.0.1 too'
for _ in 1 2 3 4 5; do
  curl -s --noproxy '*' -H 'X-GateControl-Setup: x' -H "Origin: http://$address:8765" -H 'Content-Type: application/json' -d '{"pin":"xxxxxx"}' "http://$address:8765/api/pin" >"$work/out"
  has '"ok":false'
done
until_ok 10 'five wrong PINs close it' sh_box '! ss -Htln | grep ":8765 "'
sh_box 'pkill -KILL -x gatecontrol-age || pkill -KILL -f "^gatecontrol-agent setup"' || true
nothing_left 'the terminal is gone' 40; untouched 'the terminal is gone'

say 'never in the network with a public address'
in_box ip addr add 203.0.113.9/32 dev lo
console 6 '3:2' "$gate" --name nein; has 'öffentliche Adresse'; hasnt 'PIN '
console 6 '' "$gate" --name nein --lan; has 'öffentliche Adresse'
in_box ip addr del 203.0.113.9/32 dev lo
nothing_left 'a public address'

say 'an older GateControl: the setup code, without an error'
mock_runs 1
console 45 '4:9999-9999-9999-9999\n' "$gate" --name werkstatt
has 'Einrichtungscode aus GateControl'; has 'Dieser Code gilt nicht'; has 'Taste 3: anderen'; hasnt K7QM-4RXD
nothing_left 'an older one'
console 5 '' "$gate" --name werkstatt # (Ctrl+C while it waits for the code)
has 'Abgebrochen'
nothing_left 'Ctrl+C at the code'

say 'confirmed in GateControl'
mock_runs ''
end='Fertig, der Rechner ist verbunden'; secs=150
[ -z "${GC_TEST_NO_WG:-}" ] || { end='Der Rechner bleibt angemeldet'; secs=90; }
console "$secs" '3:2' "$gate" --name werkstatt --user gcwartung
has 'Einrichtungsseite geöffnet: http://'"$address:8765"; has 'In GateControl bestätigt'; has 'Terminalzugang eingerichtet'; has "$end"
[ -n "${GC_TEST_NO_WG:-}" ] || has '[exit] 0'
hasnt 1111-1111
nothing_left connected 40
sh_box 'cat ~gcwartung/.ssh/authorized_keys' | grep 'gatecontrol-agent:100001$' >/dev/null || fail 'not shared'
sh_box 'PATH=/usr/sbin:/usr/bin sshd -T' | grep -ix 'passwordauthentication no' >/dev/null || fail 'SSH takes passwords'
! in_box journalctl --no-pager | grep -E '1111.1111|geheim' >/dev/null || fail 'a secret is in the log'
if [ -z "${GC_TEST_NO_WG:-}" ]; then console 8 '' "$gate"; has 'schon verbunden'; fi
say "ok: $base"
