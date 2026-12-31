#!/usr/bin/env bash
# An update from 1.2.0, whose package brought openssh-server along: autoremove must not take the server away afterwards.
#
#   sudo test/setup/update.sh <base image> <new package> <package of 1.2.0>
#
# The new package needs a higher version than 1.2.0 (dnf does nothing for the same one).
# In a container with systemd as PID 1, like run.sh. Needs root and docker. GC_TEST_EXTRA_CA, GC_TEST_DOCKER_BUILD: see there.
# shellcheck disable=SC2016,SC2086 # texts for the shell in the container; lists of arguments
set -euo pipefail
base=$1 package=$2 old=$3
root=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d)
box="gc-update-$$"
unit=gatecontrol-agent-keep-ssh.service
kept=/etc/gatecontrol-agent/ssh-kept

finish() {
  rc=$?
  if [ "$rc" -ne 0 ]; then
    echo "--- FAILED ($base) ---"
    cat "$work/out" 2>/dev/null || true
    docker exec "$box" journalctl --no-pager -n 40 -u $unit 2>/dev/null || true
  fi
  docker rm -f "$box" >/dev/null 2>&1 || true
  rm -rf "$work"
  exit "$rc"
}
trap finish EXIT
say() { printf '\n### %s\n' "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
in_box() { docker exec "$box" "$@"; }
sh_box() { docker exec -e DEBIAN_FRONTEND=noninteractive "$box" sh -c "$1"; }
until_ok() {
  local n=$1 what=$2; shift 2
  for _ in $(seq "$n"); do if "$@" >/dev/null 2>&1; then echo "ok: $what"; return 0; fi; sleep 1; done
  fail "$what"
}
booted() { case $(in_box systemctl is-system-running 2>/dev/null) in running | degraded) true ;; *) false ;; esac; }
has_sshd() { sh_box 'PATH=/usr/sbin:/usr/bin command -v sshd' >/dev/null 2>&1; }

mkdir "$work/build"
cp "$root"/test/setup/{Dockerfile,prepare.sh,page.sh,own-sshd.sh} "$work/build/"
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj '/CN=gate.example.test' -keyout "$work/key.pem" -out "$work/build/ca.crt" 2>/dev/null
: >"$work/build/extra-ca.crt"; [ -z "${GC_TEST_EXTRA_CA:-}" ] || cp "$GC_TEST_EXTRA_CA" "$work/build/extra-ca.crt"
case $package in *.deb) kind=deb ;; *) kind=rpm ;; esac
cp "$package" "$work/build/package.$kind"
docker build -q ${GC_TEST_DOCKER_BUILD:-} --build-arg "BASE=$base" -t "$box" "$work/build" >/dev/null
docker run -d --name "$box" --privileged --cgroupns=private --tmpfs /run --tmpfs /run/lock --tmpfs /tmp "$box" >/dev/null
until_ok 90 'the computer runs' booted
docker cp -q "$old" "$box:/old.$kind"

if [ $kind = deb ]; then
  version_of() { sh_box 'dpkg-query -W -f "\${Version}" gatecontrol-agent' | sed 's/-.*//'; }
  install() { sh_box "apt-get update -q; apt-get install -y -q $1"; }
  came_along() { [ -n "$(sh_box 'apt-mark showauto openssh-server')" ]; }
  # (the default of Debian keeps what is only suggested; the images of docker and many people do not)
  autoremove() { sh_box 'apt-get autoremove -y -q -o APT::AutoRemove::SuggestsImportant=false -o APT::AutoRemove::RecommendsImportant=true'; }
else
  version_of() { sh_box 'rpm -q --qf "%{version}" gatecontrol-agent'; }
  install() { sh_box "dnf install -y -q $1"; }
  came_along() { sh_box 'dnf -q repoquery --installed --qf "%{reason}\n" openssh-server' | grep -i dependency >/dev/null; }
  autoremove() { sh_box 'dnf autoremove -y'; }
fi

say '1.2.0 brings openssh-server along'
install "/old.$kind" >"$work/out" 2>&1 || fail '1.2.0 does not install'
has_sshd || fail 'it does not: this test proves nothing'
came_along || fail 'it is not a package that came along: this test proves nothing'
sh_box 'systemctl enable --now ssh.socket || systemctl enable --now ssh.service || systemctl enable --now sshd.service' >/dev/null 2>&1 || true
state() { sh_box 'for u in ssh.socket ssh.service sshd.service; do echo "$u $(systemctl is-enabled $u 2>/dev/null) $(systemctl is-active $u 2>/dev/null)"; done; cd /etc/ssh && sha256sum sshd_config'; }
state >"$work/before"

say 'the new version notes it as wanted, although the installation itself holds the lock at first'
[ "$(version_of)" = 1.2.0 ] || fail 'not 1.2.0'
install "/package.$kind" >"$work/out" 2>&1 || fail 'the update does not install'
[ "$(version_of)" != 1.2.0 ] || fail 'nothing was updated: this test proves nothing'
until_ok 240 'it is noted' in_box test -e "$kept"
! came_along || fail 'autoremove would take it'
until_ok 20 'the helper has ended' sh_box "[ \"\$(systemctl show -p ActiveState --value $unit)\" = inactive ]"
in_box journalctl --no-pager -o cat -u $unit
state >"$work/after"; diff "$work/before" "$work/after" || fail 'SSH is not as before'
autoremove >"$work/out" 2>&1 || fail 'autoremove does not work'
has_sshd || fail 'autoremove took the SSH server away'
in_box systemctl is-active --quiet ssh.socket ssh.service sshd.service || fail 'SSH does not run any more'

say 'only once: a person can take it back'
if [ $kind = deb ]; then sh_box 'apt-mark auto openssh-server' >/dev/null; else sh_box 'dnf -y mark dependency openssh-server' >/dev/null; fi
docker restart -t 20 "$box" >/dev/null
until_ok 90 'the computer runs' booted
[ "$(in_box systemctl show -p ConditionResult --value $unit)" = no ] || fail 'the helper ran again'
came_along || fail 'noted again'

say 'without the package: noted nothing, installed nothing'
sh_box "systemctl stop $unit; rm $kept; apt-get purge -y -q openssh-server || dnf remove -y openssh-server; systemctl start $unit" >"$work/out" 2>&1 || fail 'cannot make this state'
until_ok 60 'done at once' in_box test -e "$kept"
! has_sshd || fail 'it installed an SSH server'
say "ok: $base"
