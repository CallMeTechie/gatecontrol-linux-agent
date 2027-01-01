#!/usr/bin/env bash
# `gatecontrol-agent update` in a real system: systemd, the real package manager, a real tunnel that the update restarts.
#
#   sudo test/update/run.sh <base image> <dir of packages.sh>
#
# Needs root, docker, go, openssl and WireGuard in the kernel. What is not real: the release page and the signature (packages.sh).
#   GC_TEST_NO_WG=1    a kernel without WireGuard: everything but the tunnel
#   GC_TEST_EXTRA_CA   another CA for the containers (a proxy); GC_TEST_DOCKER_BUILD more arguments
# shellcheck disable=SC2016,SC2086 # texts for the shell in the container; lists of arguments
set -euo pipefail
base=$1 packages=$2
root=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d)
box="gc-up-$$"
port=$((20000 + RANDOM % 20000))
mock='' page=''

finish() {
  rc=$?
  if [ "$rc" -ne 0 ]; then
    echo "--- FAILED ($base) ---"
    cat "$work/out" 2>/dev/null || true
    docker exec "$box" journalctl --no-pager -n 80 -u gatecontrol-agent-update -u gatecontrol-agent 2>/dev/null || true
    tail -n 20 "$work/mock.log" "$work/page.log" || true
  fi
  docker rm -f "$box" >/dev/null 2>&1 || true
  for p in $mock $page; do kill "$p" 2>/dev/null || true; done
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
has() { [ "$(in_box gatecontrol-agent version)" = "gatecontrol-agent $1" ]; }
connected() { in_box gatecontrol-agent status --json | grep '"registered": *true' >/dev/null && { [ -n "${GC_TEST_NO_WG:-}" ] || in_box ping -c 1 -W 2 10.98.0.1; }; }
# what may not change
mine() { sh_box 'cd / && sha256sum var/lib/gatecontrol-agent/token etc/gatecontrol-agent/agent.json'; }
# update <exit code> <what it has to say>
update() {
  local rc=0
  in_box env LANG=de_DE.UTF-8 gatecontrol-agent update >"$work/out" 2>&1 || rc=$?
  cat "$work/out"
  [ "$rc" = "$1" ] || fail "exit code $rc, not $1"
  grep -qF "$2" "$work/out" || fail "it does not say: $2"
}

openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj '/CN=gate.example.test' -addext 'subjectAltName=DNS:gate.example.test' \
  -keyout "$work/key.pem" -out "$work/cert.pem" 2>/dev/null
(cd "$root" && go build -o "$work/" ./scripts/bootmock ./scripts/releasemock)
BOOTMOCK_NO_WG=${GC_TEST_NO_WG:-} "$work/bootmock" ":$port" "$port" "$work/cert.pem" "$work/key.pem" >"$work/mock.log" 2>&1 & mock=$!
"$work/releasemock" ":$((port + 1))" "$work/cert.pem" "$work/key.pem" "$packages" >"$work/page.log" 2>&1 & page=$!
until_ok 20 'GateControl runs' grep ready "$work/mock.log"
until_ok 20 'the release page runs' grep ready "$work/page.log"
mkdir "$work/build"
cp "$root"/test/setup/{Dockerfile,prepare.sh,page.sh,own-sshd.sh} "$work/build/"
cp "$work/cert.pem" "$work/build/ca.crt"; : >"$work/build/extra-ca.crt"; [ -z "${GC_TEST_EXTRA_CA:-}" ] || cp "$GC_TEST_EXTRA_CA" "$work/build/extra-ca.crt"
case $base in debian* | ubuntu*) kind=deb ;; fedora*) kind=rpm ;; *) kind=pkg.tar.zst ;; esac
cp "$packages"/97.0.0/*."$kind" "$work/build/package.$kind"
docker build -q ${GC_TEST_DOCKER_BUILD:-} --build-arg "BASE=$base" -t "$box" "$work/build" >/dev/null
docker run -d --name "$box" --hostname appserver --privileged --cgroupns=private --tmpfs /run --tmpfs /run/lock --tmpfs /tmp \
  --add-host gate.example.test:host-gateway --add-host vpn.example.test:host-gateway "$box" >/dev/null
until_ok 90 'the computer runs' booted
in_box sh /prepare.sh package >"$work/out" 2>&1 || fail 'the package does not install'
sh_box "echo https://gate.example.test:$((port + 1))/r >/etc/updatetest-releases"

say 'before it is set up: nobody has to connect'
echo 97.0.0 >"$packages/latest"
update 0 'Es gibt nichts Neues.'

in_box gatecontrol-agent enroll "https://gate.example.test:$port" 7F3A-91C2-0B5D-E448 >"$work/out" 2>&1 || fail 'not enrolled'
until_ok 60 'connected' connected
mine >"$work/before"

say 'the disk is full'
echo 98.0.0 >"$packages/latest"
sh_box 'mkdir -p -m 700 /var/lib/gatecontrol-agent-update && mount -t tmpfs -o size=20m,mode=700 tmpfs /var/lib/gatecontrol-agent-update'
update 2 'Geändert wurde nichts, 97.0.0 bleibt.'
in_box umount /var/lib/gatecontrol-agent-update
has 97.0.0 || fail 'not 97.0.0 any more'

case $kind in
  deb) lock='perl -MFcntl -e '\''open($f, ">>", "/var/lib/dpkg/lock-frontend") or die; fcntl($f, F_SETLK, my $l = pack("s s x4 q q i x4", F_WRLCK, 0, 0, 0, 0)) or die; sleep 600'\''' ;;
  pkg.tar.zst) lock='touch /var/lib/pacman/db.lck; sleep 600; rm /var/lib/pacman/db.lck' ;;
  *) lock='' ;;
esac
if [ -n "$lock" ]; then
  say 'somebody else is installing something'
  docker exec -d "$box" sh -c "$lock"; sleep 2
  update 2 'Ein anderes Programm installiert gerade etwas.'
  has 97.0.0 || fail 'not 97.0.0 any more'
  in_box pkill -f 'sleep 600'
  sh_box 'rm -f /var/lib/pacman/db.lck'
fi

say 'the terminal goes away in the middle of it, and a second one watches'
in_box timeout -s HUP 1 gatecontrol-agent update >"$work/first" 2>&1 || true
update 0 'Fertig: 97.0.0 → 98.0.0.'
grep -qF 'Ein Update läuft schon.' "$work/out" || fail 'it was started twice'
has 98.0.0 || fail 'not 98.0.0'
until_ok 30 'connected' connected
mine | diff "$work/before" - || fail 'the sign-in or the shares changed'
! sh_box 'ls /var/lib/gatecontrol-agent-update/*gatecontrol*' >/dev/null 2>&1 || fail 'packages are left behind'

say 'nothing newer'
update 0 'Es gibt nichts Neues.'

say 'the new version does not start: back'
echo 99.0.0 >"$packages/latest"
update 2 '98.0.0 läuft wieder.'
has 98.0.0 || fail 'it did not return'
until_ok 30 'connected' connected
mine | diff "$work/before" - || fail 'the sign-in or the shares changed'
in_box journalctl --no-pager -o cat -u gatecontrol-agent-update | grep 'this version is broken' >/dev/null || fail 'the reason is not where the person is sent'

say 'the package is not the one that was signed'
mv "$packages/99.0.0" "$packages/99.9.9"; mkdir "$packages/99.0.0"
for f in "$packages"/99.9.9/*; do cp "$f" "$packages/99.0.0/"; done
for f in "$packages"/99.0.0/*."$kind"; do printf x >>"$f"; done
update 2 'Die Signatur ließ sich nicht bestätigen.'
rm -r "$packages/99.0.0"; mv "$packages/99.9.9" "$packages/99.0.0"
has 98.0.0 || fail 'it was installed'
say 'the service asks: no root, no address, only a flag'
ask() { docker exec -u gatecontrol "$box" sh -c "$1"; }
state() { in_box cat /run/gatecontrol-agent-update/progress.json; }
asked() { ! in_box test -e /var/lib/gatecontrol-agent/update.apply && ! in_box systemctl is-active --quiet gatecontrol-agent-update.service && state | grep "$1" >/dev/null; }
echo 98.0.0 >"$packages/latest"
before=$(state)
ask 'echo now >/var/lib/gatecontrol-agent/update.apply'
until_ok 30 'it looked, and there was nothing' asked '"state":"none"'
[ "$(state)" != "$before" ] || fail 'it did not look'
ask 'ln -s /etc/shadow /var/lib/gatecontrol-agent/update.apply'
sleep 2
until_ok 30 'a link is no more than a flag' asked '"state":"none"'
in_box test -s /etc/shadow || fail 'it followed the link'
say 'at night only what is out long enough, and not what failed here before'
printf '[{"tag_name":"v99.0.0","published_at":"2020-01-01T00:00:00Z"},{"tag_name":"v98.0.0","published_at":"2020-01-01T00:00:00Z"}]' >"$packages/list"
in_box systemctl reset-failed gatecontrol-agent-update.service 2>/dev/null || true
ask 'echo auto >/var/lib/gatecontrol-agent/update.apply'
sleep 2
until_ok 30 '99.0.0 is not tried again' asked '"state":"none"'
has 98.0.0 || fail 'it was tried again'

say 'switched off at the computer: the service is not listened to, root still is'
in_box gatecontrol-agent update --remote off
ask 'echo now >/var/lib/gatecontrol-agent/update.apply'
until_ok 30 'refused' asked '"code":"off"'
! in_box systemctl is-failed --quiet gatecontrol-agent-update.service || fail 'what the person wanted counts as a failure'
echo 98.0.0 >"$packages/latest"
update 0 'Es gibt nichts Neues.'
in_box systemctl stop gatecontrol-agent-update.path
in_box gatecontrol-agent update --remote on
in_box systemctl is-active --quiet gatecontrol-agent-update.path || fail 'switched on, and the service is not heard'

say 'a pipe instead of the flag, held open: nothing hangs'
ask 'mkfifo /var/lib/gatecontrol-agent/update.apply; exec 3<>/var/lib/gatecontrol-agent/update.apply; sleep 20' & sleep 2
update 0 'Es gibt nichts Neues.'
wait $! || true

say 'a service gone wild: it is not listened to for an hour, root goes on as if nothing was'
for _ in 1 2 3 4 5 6 7 8 9 10; do ask 'echo now >/var/lib/gatecontrol-agent/update.apply'; sleep 3; done
[ "$(in_box systemctl show -p ActiveState --value gatecontrol-agent-update.path)" = inactive ] || fail 'the orders are not paused'
in_box systemctl is-active --quiet gatecontrol-agent-update-again.timer || fail 'they would never come back'
update 0 'Es gibt nichts Neues.'
say "ok: $base"
