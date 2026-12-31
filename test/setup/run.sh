#!/usr/bin/env bash
# The set-up page in a real, freshly installed system: the package in a container with systemd as PID 1, a stand-in for
# GateControl and a real WireGuard hub on this machine (scripts/bootmock). page.sh sends what the browser sends; the page
# itself is tested in test/setup/page.js.
#
#   sudo test/setup/run.sh <base image> <package>      e.g.  sudo test/setup/run.sh debian:13 dist/gatecontrol-agent_…_amd64.deb
#
# Needs root, docker, go, openssl and WireGuard in the kernel.
#   GC_TEST_NO_WG=1    a kernel without WireGuard and a package that does not ask for it: everything up to the tunnel
#   GC_TEST_EXTRA_CA   another CA for the containers (a proxy); GC_TEST_DOCKER_BUILD / GC_TEST_DOCKER_RUN more arguments
# shellcheck disable=SC1010,SC2015,SC2016,SC2086 # texts for the shell in the container; lists of arguments
set -euo pipefail
base=$1 package=$2
root=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d)
box="gc-setup-$$"
port=$((20000 + RANDOM % 20000))
mock=''
since=0

finish() {
  rc=$?
  if [ "$rc" -ne 0 ]; then
    echo "--- FAILED ($base) ---"
    cat "$work/out" 2>/dev/null || true
    docker exec "$box" systemctl list-jobs --no-pager 2>/dev/null || true
    docker exec "$box" sh -c 'ps -eo etimes,args | grep -E "apt|dpkg|dnf|pacman" | grep -v grep; ls -la /var/cache/apt/archives/partial /var/lib/apt/lists/partial' 2>/dev/null || true
    docker exec "$box" journalctl --no-pager -n 60 -u gatecontrol-agent-setup -u gatecontrol-agent-setup-web -u gatecontrol-agent 2>/dev/null || true
    tail -n 20 "$work/mock.log" || true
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
# (while a package manager works the time stands still: the package source of the day may be slow. It has a limit of its own)
installing() { sh_box 'pgrep -x "apt-get|dpkg|dnf|dnf5|pacman"' >/dev/null 2>&1; }
until_ok() {
  local n=$1 what=$2 slow=900; shift 2
  while [ "$n" -gt 0 ]; do
    if "$@" >/dev/null 2>&1; then echo "ok: $what"; return 0; fi
    if [ "$slow" -gt 0 ] && installing; then slow=$((slow - 1)); else n=$((n - 1)); fi
    sleep 1
  done
  [ "$slow" -gt 0 ] || what="$what (the installation takes more than 15 minutes)"
  fail "$what"
}
booted() { case $(in_box systemctl is-system-running 2>/dev/null) in running | degraded) true ;; *) false ;; esac; }

openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj '/CN=gate.example.test' -addext 'subjectAltName=DNS:gate.example.test' \
  -keyout "$work/key.pem" -out "$work/cert.pem" 2>/dev/null
(cd "$root" && go build -o "$work/bootmock" ./scripts/bootmock)
BOOTMOCK_NO_WG=${GC_TEST_NO_WG:-} "$work/bootmock" ":$port" "$port" "$work/cert.pem" "$work/key.pem" >"$work/mock.log" 2>&1 &
mock=$!
until_ok 20 'the stand-in runs' grep ready "$work/mock.log"
mkdir "$work/build"
cp "$root"/test/setup/{Dockerfile,prepare.sh,page.sh,own-sshd.sh} "$work/build/"
: >"$work/build/extra-ca.crt"; [ -z "${GC_TEST_EXTRA_CA:-}" ] || cp "$GC_TEST_EXTRA_CA" "$work/build/extra-ca.crt"
cp "$work/cert.pem" "$work/build/ca.crt"
case $package in *.deb) cp "$package" "$work/build/package.deb" ;; *.rpm) cp "$package" "$work/build/package.rpm" ;; *) cp "$package" "$work/build/package.pkg.tar.zst" ;; esac
docker build -q ${GC_TEST_DOCKER_BUILD:-} --build-arg "BASE=$base" -t "$box" "$work/build" >/dev/null
docker run -d --name "$box" --hostname appserver --privileged --cgroupns=private --tmpfs /run --tmpfs /run/lock --tmpfs /tmp \
  --add-host gate.example.test:host-gateway --add-host vpn.example.test:host-gateway ${GC_TEST_DOCKER_RUN:-} "$box" >/dev/null
until_ok 90 'the computer runs' booted
gate="gate.example.test:$port"

# ── what the test asks ──
# Some systems listen by themselves (systemd-resolved: DNS, LLMNR). What was open before the package came does not count, address
# and port have to be the same; SSH is looked at on its own (ssh_on). → "<address:port> <process>"
ports() { sh_box 'ss -Htlnp' | awk '{ print $4, $6 }' | sort; }
listeners() { ports | awk 'FILENAME != "-" { known[$1]; next } !($1 in known) && $1 !~ /:22$/' "$work/ports" -; }
no_page() {
  # the helper ends by itself: never because its time was up, and never with something of it still running
  in_box journalctl --no-pager --since "@$since" -o cat -u gatecontrol-agent-setup.service -u gatecontrol-agent-setup-web.service >"$work/journal" 2>/dev/null || true
  ! grep -E "timed out|Failed with result 'timeout'|with signal SIGKILL" "$work/journal" || fail "$1: the helper did not end by itself"
  for _ in $(seq 20); do
    [ -n "$(listeners)" ] || [ -n "$(sh_box 'systemctl list-units --all --no-legend "gatecontrol-agent-setup*"')" ] || return 0
    sleep 0.5
  done
  echo "new open ports: $(listeners)"; sh_box 'systemctl list-units --all --no-legend "gatecontrol-agent-setup*"'
  fail "$1: something of the page is left"
}
ssh_on() { in_box systemctl is-active --quiet ssh.service ssh.socket sshd.service sshd.socket 2>/dev/null; }
open_page() { # as kim, through sudo → $url $key
  docker exec -u kim -e LANG=de_DE.UTF-8 "$box" sudo --preserve-env=LANG gatecontrol-agent setup >"$work/out" 2>&1 || fail 'setup does not start'
  url=$(grep -o 'http://127[^#]*' "$work/out"); url=${url%/}
  key=$(grep -o '#[0-9a-f]*' "$work/out"); key=${key#?}
  [ -n "$url" ] && [ "${#key}" = 64 ] || fail 'no address'
}
page() { local who=$1; shift; docker exec -u "$who" "$box" sh /page.sh "$url" "$@" >"$work/out" 2>&1; }
has() { grep -qF -- "$1" "$work/out" || fail "missing: $1"; }
connect() { page kim post /api/connect "{\"name\":\"werkstatt\",\"account\":\"$1\",\"tmux\":true,\"desktop\":false,\"server\":\"$gate\",\"code\":\"$2\"}"; }
step_runs() { page kim get /api/state && grep -q "\"id\":\"$1\",\"state\":\"run\"" "$work/out"; }
not_locked() {
  for u in ssh.service ssh.socket sshd.service; do case $(in_box systemctl is-enabled $u 2>/dev/null || true) in masked*) fail "$u is still locked" ;; esac; done
}
at_code_or_refused() { step_runs code || grep -q '"phase":"failed"' "$work/out"; }
keys_only() { sh_box 'PATH=/usr/sbin:/usr/bin sshd -T' | grep -ix 'passwordauthentication no' >/dev/null; }
signed_in() { in_box test -s /var/lib/gatecontrol-agent/token; }
shared_now() { sh_box "cat ~$1/.ssh/authorized_keys" 2>/dev/null | grep '^from="10.98.0.1".*gatecontrol-agent:100001$' >/dev/null; }
shared_for() { shared_now "$1" || fail "signed in, but $1 is not shared"; }
phase() { page kim get /api/state && grep -q "\"phase\":\"$1\"" "$work/out"; }

! sh_box 'PATH=/usr/sbin:/usr/bin command -v sshd' >/dev/null || fail 'sshd is there already: this test would prove less'

say 'the package alone opens nothing'
ports >"$work/ports"
echo "open before the installation: $(cat "$work/ports")"
in_box sh /prepare.sh package >"$work/out" 2>&1 || fail 'the package does not install'
! sh_box 'PATH=/usr/sbin:/usr/bin command -v sshd' >/dev/null || fail 'the package brings an SSH server, with the settings of the distribution'
no_page 'after the installation'
[ "$(sh_box 'systemctl list-unit-files --no-legend | grep -c "^gatecontrol-agent-setup" || true')" = 0 ] || fail 'a unit of the page is installed'

say 'the page: only on this computer, without rights, only for kim'
open_page
grep -q 'nur für dein Konto' "$work/out" || fail 'the words'
[ "$(listeners | wc -l)" = 1 ] && listeners | grep '^127\.0\.0\.1:' >/dev/null || { listeners; fail 'it listens elsewhere'; }
pid=$(in_box systemctl show -p MainPID --value gatecontrol-agent-setup-web.service)
sh_box "cat /proc/$pid/status" >"$work/out"
[ "$(awk '/^Uid:/ { print $2 }' "$work/out")" -ne 0 ] || fail 'the web part is root'
grep -q '^CapEff:[[:space:]]*0*$' "$work/out" && grep -q '^CapBnd:[[:space:]]*0*$' "$work/out" && grep -q '^NoNewPrivs:[[:space:]]*1$' "$work/out" || fail 'the web part has rights'
! page gast get / || fail 'another account of this computer reaches the page'
page kim get / && has '<title>GateControl</title>'
page kim get /api/state && has '"closed"'
address=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$box") # (Arch and Fedora have no hostname command)
[ -n "$address" ] || fail 'the container has no address'
! in_box curl -sS -m 3 "http://$address:${url##*:}/" >/dev/null 2>&1 || fail 'the page answers on the network'
page kim open "$key" && has '"ok":true'
page kim get /api/info && has '{"name":"kim","kind":"own","admin":true},{"name":"gcwartung","kind":"new","admin":false}'
page kim post /api/probe "{\"server\":\"$gate\"}" && has '"found":true'
page kim post /api/probe '{"server":"gibtsnicht.invalid"}' && has '"code":"dns"'
if [ -n "${GC_TEST_SECURITY:-}" ]; then in_box systemd-analyze security --no-pager gatecontrol-agent-setup-web.service | tail -n 1; fi

say 'root cannot be chosen'
connect root 1111-1111-1111-1111 && has 'account_invalid'

say 'a refused code: SSH stays off'
connect kim 9999-9999-9999-9999 && has '"phase":"working"'
until_ok 240 'refused' phase failed
has 'invalid_or_expired'
sleep 1
! ssh_on || fail 'SSH stayed on'
in_box test ! -e /etc/ssh/sshd_config.d/01-gatecontrol.conf || fail 'the settings stayed'
in_box test ! -e /var/lib/gatecontrol-agent/token || fail 'signed in'

say 'the web part dies: nothing is left'
in_box sh -c "kill -9 $pid"
no_page 'after the web part died'

if sh_box 'command -v apt-get' >/dev/null; then
  say 'the menu entry: polkit asks, the browser opens as kim'
  sh_box 'export DEBIAN_FRONTEND=noninteractive; apt-get update -q; apt-get install -y -q --no-install-recommends pkexec polkitd || apt-get install -y -q --no-install-recommends policykit-1' >/dev/null 2>&1 || fail 'no polkit here'
  sh_box 'systemctl reload dbus; systemctl restart polkit' || fail 'polkit does not start here'
  sh_box 'printf "#!/bin/sh\necho \"\$1\" >/tmp/browser.\$(id -u)\n" >/usr/local/bin/xdg-open; chmod 755 /usr/local/bin/xdg-open'
  menu() { docker exec -u kim -e LANG=de_DE.UTF-8 "$box" gatecontrol-agent setup >"$work/out" 2>&1; }
  ! menu || fail 'it opened although nobody was asked' # (a container has no seat: polkit says no)
  no_page 'declined'
  # as if kim had typed the password: only for our action, so it also proves that the rule fits
  sh_box 'mkdir -p /etc/polkit-1/rules.d /etc/polkit-1/localauthority/50-local.d
    echo "polkit.addRule(function(a, s) { if (a.id == \"de.callmetechie.gatecontrol-agent.setup\" && s.user == \"kim\") return polkit.Result.YES; });" >/etc/polkit-1/rules.d/10-test.rules
    printf "[t]\nIdentity=unix-user:kim\nAction=de.callmetechie.gatecontrol-agent.setup\nResultAny=yes\n" >/etc/polkit-1/localauthority/50-local.d/t.pkla
    systemctl restart polkit'
  menu || fail 'the menu entry does not work'
  sh_box 'cat /tmp/browser.$(id -u kim)' >"$work/out" || fail 'no browser, or not as kim'
  url=$(sed 's/#.*//; s,/$,,' "$work/out"); key=$(sed 's/.*#//' "$work/out")
  page kim open "$key"; has '"ok":true'
  ! page gast get / || fail 'another account reaches the page'
  in_box systemctl stop gatecontrol-agent-setup.service
  no_page 'after the menu entry'
fi

say 'the computer restarts while the page is open'
open_page
docker restart -t 20 "$box" >/dev/null
until_ok 90 'the computer runs' booted
no_page 'after a restart'

say 'stopped in the middle'
sh_box 'for p in tmux openssh-server openssh; do apt-get remove -y -qq $p || dnf remove -y -q $p || pacman -R --noconfirm $p; done' >/dev/null 2>&1 || true
open_page; page kim open "$key"
connect gcwartung 1111-1111-1111-1111
until_ok 60 'it installs' sh_box 'pgrep -x "apt-get|dnf|dnf5|pacman|apt|http" || command -v sshd'
in_box systemctl stop gatecontrol-agent-setup.service
no_page 'after a stop'
# (a fast computer may have got to the code already: then the share belongs to it)
if signed_in; then shared_for gcwartung; in_box gatecontrol-agent unenroll >/dev/null; echo 'it was signed in and shared already'
else ! ssh_on || fail 'SSH stayed on after a stop'; fi
not_locked

if sh_box 'command -v apt-get' >/dev/null; then
  say 'old settings of a removed SSH allow passwords: it is not even installed'
  sh_box 'apt-get purge -y -qq openssh-server >/dev/null 2>&1; rm -rf /etc/ssh; mkdir -p /etc/ssh; printf "PasswordAuthentication yes\n" >/etc/ssh/sshd_config'
  open_page; page kim open "$key"
  connect gcwartung 1111-1111-1111-1111
  until_ok 60 'the page says what is wrong with SSH' phase failed
  has 'ssh_passwords'
  ! in_box test -e /usr/sbin/sshd || fail 'installed all the same'
  in_box test ! -e /etc/ssh/sshd_config.d/01-gatecontrol.conf || fail 'our settings stayed'
  in_box systemctl stop gatecontrol-agent-setup.service

  say 'the power fails right after the installation of SSH, before it was checked'
  sh_box 'rm -f /etc/ssh/sshd_config /at-the-check; printf "DPkg::Post-Invoke { \"[ ! -x /usr/sbin/sshd ] || { touch /at-the-check; sleep 20; }\"; };\n" >/etc/apt/apt.conf.d/98test'
  open_page; page kim open "$key"
  connect gcwartung 1111-1111-1111-1111
  until_ok 300 'SSH is installed' in_box test -e /at-the-check
  docker kill --signal KILL "$box" >/dev/null; sleep 1; since=$(date +%s); docker start "$box" >/dev/null
  until_ok 90 'the computer runs' booted
  sh_box 'rm /etc/apt/apt.conf.d/98test; install -d -m 755 /run/sshd; dpkg --configure -a' >/dev/null 2>&1
  keys_only || fail 'SSH takes passwords after the power failure'
  not_locked
  sh_box 'apt-get purge -y -qq openssh-server >/dev/null 2>&1; rm -rf /etc/ssh'

  say 'SSH was removed, but its socket is still active (Ubuntu, until the next start): that is no SSH that runs'
  socket_left() { in_box systemctl is-active --quiet ssh.socket; }
  removed() { # <what to do with the settings before>
    sh_box "export DEBIAN_FRONTEND=noninteractive; apt-get update -q; apt-get install -y -q --no-install-recommends openssh-server; $1
      systemctl stop ssh.service; systemctl enable --now ssh.socket; apt-get remove -y -q openssh-server" >"$work/out" 2>&1 || fail 'cannot make this state'
    ! in_box test -e /usr/sbin/sshd || fail 'sshd is still there'
    if socket_left; then echo 'the socket is still active'; elif [ "$(sh_box '. /etc/os-release; echo $ID$VERSION_ID')" = ubuntu24.04 ]; then fail 'the socket is not active any more: this test proves nothing'; fi
  }
  removed :
  open_page; page kim open "$key"
  connect gcwartung 9999-9999-9999-9999
  until_ok 240 'refused' phase failed
  has invalid_or_expired
  in_box systemctl stop gatecontrol-agent-setup.service
  ! ssh_on || fail 'SSH is on after a refused code'
  docker restart -t 20 "$box" >/dev/null; until_ok 90 'the computer runs' booted
  ! ssh_on || fail 'SSH is on after a refused code and a restart'
  removed "sed -i '1iPasswordAuthentication yes' /etc/ssh/sshd_config;"
  open_page; page kim open "$key"
  connect gcwartung 1111-1111-1111-1111
  until_ok 60 'the page says what is wrong with SSH' phase failed
  has ssh_passwords
  in_box systemctl stop gatecontrol-agent-setup.service
  ! in_box test -e /usr/sbin/sshd || fail 'installed all the same'
  sh_box "systemctl stop ssh.socket; sed -i 1d /etc/ssh/sshd_config"
  removed :
  open_page; page kim open "$key"
  connect gcwartung 1111-1111-1111-1111
  until_ok 300 'signed in' signed_in
  until_ok 60 'shared' shared_now gcwartung
  ssh_on && keys_only || fail 'SSH does not run with keys only'
  in_box systemctl stop gatecontrol-agent-setup.service
  in_box gatecontrol-agent unenroll >/dev/null
  sh_box 'systemctl disable --now ssh.socket ssh.service; apt-get purge -y -qq openssh-server; rm -rf /etc/ssh' >/dev/null 2>&1 || true
fi

say 'an SSH server of its own from elsewhere: it goes on, nothing comes next to it'
for kind in file link usrlocal usrlib socket deleted stopped othername; do
  in_box sh /own-sshd.sh $kind >"$work/out" 2>&1 || fail "cannot make $kind"
  in_box sh /own-sshd.sh state >"$work/before"
  if [ $kind = stopped ]; then ! grep SSH-2.0 "$work/before" >/dev/null; else grep SSH-2.0 "$work/before" >/dev/null; fi || { cat "$work/before"; fail "$kind: not the state it should be"; }
  open_page; page kim open "$key"
  connect gcwartung 9999-9999-9999-9999
  until_ok 240 "$kind: refused" phase failed
  case $kind in stopped) has ssh_unclear ;; othername) has 'Port 22' ;; *) has invalid_or_expired ;; esac
  in_box systemctl stop gatecontrol-agent-setup.service
  in_box sh /own-sshd.sh state >"$work/after"
  diff "$work/before" "$work/after" || fail "$kind: not as before"
  ! sh_box 'PATH=/usr/sbin:/usr/bin command -v sshd' >/dev/null || fail "$kind: a second server was installed"
done
in_box sh /own-sshd.sh off

say 'whoever relies on SSH is never locked out: every state before is the state afterwards'
sh_box 'command -v sshd >/dev/null || PATH=/usr/sbin:$PATH command -v sshd >/dev/null || { apt-get update -q; apt-get install -y -q --no-install-recommends openssh-server || dnf install -y -q openssh-server || pacman -S --noconfirm openssh; }' >/dev/null 2>&1 || fail 'no sshd to test with'
if sh_box 'systemctl cat ssh.service' >/dev/null 2>&1; then svc=ssh.service sock=ssh.socket; else svc=sshd.service sock=sshd.socket; fi
sh_box 'cat /etc/ssh/sshd_config' >"$work/sshd_config" 2>/dev/null
# what systemd starts with the computer, what runs, the settings
ssh_state() {
  sh_box "for u in ssh.service ssh.socket sshd.service sshd.socket; do echo \$u \$(systemctl is-enabled \$u 2>/dev/null); done
    systemctl is-active --quiet ssh.service ssh.socket sshd.service sshd.socket && echo runs || echo off
    cd /etc && find ssh ! -name 'ssh_host_*' -type f -exec sha256sum {} + | sort; find systemd/system -name '*ssh*' -exec ls -l --time-style=+ {} + | sort"
}
ssh_as() { # <state> <settings>
  sh_box "for u in $svc $sock; do systemctl unmask \$u; systemctl disable --now \$u; done; rm -f /etc/ssh/sshd_config.d/01-gatecontrol.conf; systemctl reset-failed; ssh-keygen -A; install -d -m 755 /run/sshd" >/dev/null 2>&1 || true
  docker cp -q "$work/sshd_config" "$box:/etc/ssh/sshd_config"
  [ "$2" = asis ] || sh_box "printf 'PasswordAuthentication $2\nKbdInteractiveAuthentication $2\n' >/etc/ssh/sshd_config"
  case $1 in
    runs) sh_box "systemctl enable --now $svc" ;;
    stopped) sh_box "systemctl enable $svc" ;;
    off) ;;
    socket) sh_box "systemctl enable $sock" ;;
    locked) sh_box "systemctl mask $svc; systemctl mask $sock" ;;
  esac >/dev/null 2>&1 || fail "cannot make the state $1"
  if [ "$1" = runs ]; then ssh_on; else ! ssh_on; fi || fail "SSH is not in the state $1"
}
has_socket=''; ! sh_box "systemctl cat $sock" >/dev/null 2>&1 || has_socket=socket
for state in runs stopped off $has_socket locked; do
  for set in asis no yes; do
    ssh_as "$state" "$set"
    ssh_state >"$work/before"
    open_page; page kim open "$key"
    connect gcwartung 9999-9999-9999-9999
    until_ok 60 "$state, passwords $set: refused" phase failed
    case $state-$set in
      runs-* | off-asis | off-no | stopped-no) has invalid_or_expired ;;
      off-yes | stopped-yes) has ssh_passwords ;;
      locked-*) has ssh_locked ;;
    esac
    in_box systemctl stop gatecontrol-agent-setup.service
    ssh_state >"$work/after"
    diff "$work/before" "$work/after" || fail "$state, passwords $set: SSH is not as before"
  done
done
for state in runs stopped; do
  ssh_as "$state" yes
  ssh_state >"$work/before"
  open_page; page kim open "$key"
  connect gcwartung 8888-8888-8888-8888
  # (with passwords allowed it does not start one that is stopped: then the power fails after the refusal)
  until_ok 60 "$state: on its way" at_code_or_refused
  docker kill --signal KILL "$box" >/dev/null; sleep 1; since=$(date +%s); docker start "$box" >/dev/null
  until_ok 90 'the computer runs' booted
  until_ok 20 "$state: SSH runs after the power failure" ssh_on
  ssh_state | grep -v '^off$' >"$work/after"
  diff <(sed 's/^off$/runs/' "$work/before") "$work/after" || fail "$state: SSH is not as before the power failure"
  ! signed_in || in_box gatecontrol-agent unenroll >/dev/null
done
ssh_as off asis
if sh_box 'command -v apt-get' >/dev/null; then
  ssh_as runs asis
  ssh_state >"$work/before"
  sh_box 'dpkg --remove gatecontrol-agent && dpkg -i /package.deb' >/dev/null 2>&1 || fail 'the package does not go and come back'
  ssh_state >"$work/after"; diff "$work/before" "$work/after" || fail 'removing the package changes SSH'
  ssh_as off asis
fi

say 'the service can read its settings at every moment, also while they are written'
# (it starts right after signing in, and the share writes them then: refused once, it is gone for a while)
sh_box 'printf "{\"server\": \"https://gate.example.test\", \"name\": \"x\"}" >/etc/gatecontrol-agent/agent.json; chown root:gatecontrol /etc/gatecontrol-agent/agent.json; chmod 640 /etc/gatecontrol-agent/agent.json; rm -f /tmp/enough'
docker exec -u gatecontrol "$box" sh -c 'n=0; while [ ! -e /tmp/enough ]; do cat /etc/gatecontrol-agent/agent.json >/dev/null || exit 1; n=$((n + 1)); done; [ $n -gt 50 ]' >"$work/out" 2>&1 &
reader=$!
for _ in $(seq 150); do in_box gatecontrol-agent confirm code >/dev/null 2>&1 || true; in_box gatecontrol-agent confirm ask >/dev/null 2>&1 || true; kill -0 "$reader" 2>/dev/null || break; done
sh_box 'touch /tmp/enough'
wait "$reader" || fail 'refused while they were written'
sh_box 'rm -f /etc/gatecontrol-agent/agent.json /tmp/enough'

say 'stopped while the code is redeemed: signing in and the share are finished, then the page goes on there'
# (network-online.target never comes, as with systemd-networkd-wait-online next to another network service)
sh_box 'printf "[Unit]\nDefaultDependencies=no\nBefore=network-online.target\n[Service]\nType=oneshot\nTimeoutStartSec=infinity\nExecStart=/bin/sleep 900\n" >/etc/systemd/system/never-online.service
  mkdir -p /etc/systemd/system/network-online.target.wants; ln -s ../never-online.service /etc/systemd/system/network-online.target.wants/; systemctl daemon-reload; systemctl stop network-online.target'
open_page; page kim open "$key"
connect gcwartung 8888-8888-8888-8888
until_ok 300 'the code is on its way' step_runs code
before=$SECONDS
in_box systemctl stop gatecontrol-agent-setup.service
[ $((SECONDS - before)) -lt 45 ] || { in_box systemctl list-jobs; fail "the stop took $((SECONDS - before)) s"; }
no_page 'after the stop'
signed_in || fail 'the code is used up and the computer is not signed in'
shared_for gcwartung
in_box gatecontrol-agent unenroll >/dev/null

say 'the computer shuts down while the code is redeemed: no wait for ever, and what is missing is made up for'
sh_box 'rm /etc/systemd/system/network-online.target.wants/never-online.service /etc/systemd/system/never-online.service; systemctl daemon-reload; systemctl stop never-online.service' >/dev/null 2>&1 || true
open_page; page kim open "$key"
connect gcwartung 8888-8888-8888-8888
until_ok 60 'the code is on its way' step_runs code
before=$SECONDS
docker stop -t 100 "$box" >/dev/null
echo "the shutdown took $((SECONDS - before)) s"
[ $((SECONDS - before)) -lt 30 ] && [ "$(docker inspect -f '{{.State.ExitCode}}' "$box")" != 137 ] || fail 'the shutdown hangs'
docker start "$box" >/dev/null
until_ok 90 'the computer runs' booted
no_page 'after the shutdown'
if signed_in && ! shared_now gcwartung; then
  open_page; page kim open "$key"
  until_ok 60 'the share is made up for' shared_now gcwartung
  in_box systemctl stop gatecontrol-agent-setup.service || true
fi
if signed_in; then shared_for gcwartung; in_box gatecontrol-agent unenroll >/dev/null; else echo 'not signed in at all'; ! ssh_on || fail 'SSH is on without a sign-in'; fi
not_locked

say 'the power fails right after signing in, before the share'
open_page; page kim open "$key"
helper=$(in_box systemctl show -p MainPID --value gatecontrol-agent-setup.service)
connect gcwartung 1111-1111-1111-1111
sh_box "n=0; until [ -s /var/lib/gatecontrol-agent/token ]; do n=\$((n + 1)); [ \$n -lt 30000 ] || exit 1; sleep 0.01; done; kill -9 $helper" || fail 'never signed in'
docker kill --signal KILL "$box" >/dev/null; sleep 1
since=$(date +%s) # (that end was ours)
docker start "$box" >/dev/null
until_ok 90 'the computer runs' booted
no_page 'after the power failure'
! sh_box 'cat ~gcwartung/.ssh/authorized_keys' 2>/dev/null | grep gatecontrol-agent >/dev/null || fail 'shared already: this test proves nothing'
open_page; page kim open "$key"
page kim get /api/state && has '"signedIn":true'
# (a fast computer is through already: then this was the end, and with it the page has closed)
ended=''; ! grep -q '"phase":"done"' "$work/out" || ended=yes
until_ok 60 'it goes on with the share' shared_now gcwartung
if [ -n "$ended" ]; then echo 'ok: and to the end'; elif [ -z "${GC_TEST_NO_WG:-}" ]; then until_ok 60 'and to the end' phase done; else in_box systemctl stop gatecontrol-agent-setup.service; fi
no_page 'at the end'
in_box gatecontrol-agent unenroll >/dev/null

say 'the good case'
route=$(in_box ip route show default)
open_page; page kim open "$key"
connect gcwartung '1111 1111 1111 1111' && has '"phase":"working"'
if [ -n "${GC_TEST_NO_WG:-}" ]; then
  until_ok 300 'signed in, the tunnel does not come' phase failed
  has '"code":"vpn"'; has '"signedIn":true'
  # a new link while it waits goes on with the same run
  old=$url; open_page; [ "$url" = "$old" ] || fail 'another run'
  page kim open "$key"; phase failed || fail 'the new window does not know the run'
  in_box systemctl stop gatecontrol-agent-setup.service
else
  until_ok 300 'connected' phase done
  has '/plugins/gatecontrol-remote'
  until_ok 30 'the tunnel stands' in_box ping -I wg-gc -c 1 -W 1 10.98.0.1
fi
no_page 'at the end'
in_box systemctl is-active --quiet gatecontrol-agent.service || fail 'the service does not run'
grep -q '"name": "werkstatt"' <(in_box cat /etc/gatecontrol-agent/agent.json) || fail 'the name got lost'
shared_for gcwartung
[ "$(sh_box 'getent shadow gcwartung' | cut -d: -f2)" = '*' ] || fail 'the account has a password'
! sh_box 'id -nG gcwartung' | grep -wE 'sudo|wheel|root' >/dev/null || fail 'the account has administrator rights'
ssh_on || fail 'SSH is off'
sh_box 'PATH=/usr/sbin:/usr/bin sshd -T' | grep -ix 'passwordauthentication no' >/dev/null || fail 'SSH takes passwords'
for p in nft tmux; do sh_box "PATH=/usr/sbin:/usr/bin command -v $p" >/dev/null || fail "$p is missing"; done
[ "$(in_box ip route show default)" = "$route" ] || fail 'the default route changed'
! in_box journalctl --no-pager | grep -E '1111.1111|9999.9999' >/dev/null || fail 'a code is in the log'
! in_box journalctl --no-pager | grep -F "$key" >/dev/null || fail 'the key is in the log'

say 'connected: there is no page any more, not after a restart either'
# (without a tunnel the page would go on waiting for it; a share by hand ends that)
[ -z "${GC_TEST_NO_WG:-}" ] || in_box gatecontrol-agent share code >/dev/null
docker exec -u kim "$box" sudo gatecontrol-agent setup >"$work/out"
has "https://$gate"; ! grep -q '127.0.0.1' "$work/out" || fail 'a page'
no_page 'connected'
docker restart -t 20 "$box" >/dev/null
until_ok 90 'the computer runs' booted
no_page 'connected and restarted'
say "ok: $base"
