#!/usr/bin/env bash
# Set-up in the console (gatecontrol-agent setup <server>) and the page in the home network, in a freshly installed system:
#
#   sudo test/setup/console.sh <base image> <package>
#
# Like run.sh: a container with systemd, scripts/bootmock as GateControl. Needs root, docker, go, python3, openssl. The variables of
# run.sh apply. GC_TEST_RENTED=1: this machine is a rented one (the runners of GitHub), and the agent has to notice.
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
    docker exec "$box" sh -c 'ps -eo etimes,args | grep -E "apt|dpkg|dnf|pacman" | grep -v grep; ls -la /var/cache/apt/archives/partial /var/lib/apt/lists/partial' 2>/dev/null || true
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
address=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$box") # (Arch and Fedora have no hostname command)
[ -n "$address" ] || fail 'the container has no address'

# console <seconds> <second:key,…> <arguments …>: as kim, through sudo, in a terminal
console() {
  local secs=$1 keys=$2; shift 2
  # (what is missing is installed in between, however long that takes)
  TTY_FROM='installiert, was fehlt' TTY_TO='Rechner ist vorbereitet|✗' python3 -I "$root/test/setup/tty.py" 100 "$secs" "$keys" docker exec -it -u kim -e LANG=de_DE.UTF-8 -e TERM=xterm "$box" \
    sudo --preserve-env=LANG,TERM gatecontrol-agent setup "$@" >"$work/all"
  # (sudo itself marks its beginning and its end for the terminal on newer systems: just these two do not count)
  sed -E 's/\x1b\]3008;(start|end)=[^\x1b\x07]*(\x1b\\|\x07)//g' "$work/all" >"$work/raw"
  sed 's/\x1b\[[0-9;]*m//g; s/\r$//' "$work/raw" >"$work/out"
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

say 'never in the network on a rented computer'
# What the maker wrote into the machine is the same inside the container: once as it is, then covered with a directory of our own.
sh_box 'cd /sys/class/dmi/id 2>/dev/null && head -n 1 sys_vendor product_name chassis_asset_tag || echo "nothing is known about this machine"'
rented() { console 6 '' "$gate" --name nein --lan; has 'gemieteter Rechner'; hasnt 'PIN '; ! sh_box 'ss -Htln' | grep ':8765 ' >/dev/null || fail 'the port is open'; }
if [ -n "${GC_TEST_RENTED:-}" ]; then rented; echo 'ok: noticed by itself'; fi
machine() { # <vendor> <product> <tag of the case>
  sh_box "umount -R /sys/class 2>/dev/null; umount /cover/net 2>/dev/null; rm -rf /cover; mkdir -p /cover/dmi/id /cover/net; chmod -R 755 /cover; mount --bind /sys/class/net /cover/net
    echo '$1' >/cover/dmi/id/sys_vendor; echo '$2' >/cover/dmi/id/product_name; echo '$3' >/cover/dmi/id/chassis_asset_tag; mount --rbind /cover /sys/class" || fail 'cannot cover it'
}
machine 'Microsoft Corporation' 'Virtual Machine' '7783-7084-3265-9085-8269-3286-77'; rented
machine 'Hetzner' 'vServer' ''; rented
nothing_left 'a rented computer'
machine 'LENOVO' 'ThinkCentre' 'No Asset Information' # from here on a computer at home
in_box test -e /sys/class/net/eth0 || fail 'the interfaces are covered too'

say 'stopped while it waits (Ctrl+C), and the terminal goes away'
console 3 '' "$gate"
has K7QM-4RXD; has 'Terminal mit Konto kim'; has 'Abgebrochen'
nothing_left 'Ctrl+C'; untouched 'Ctrl+C'
page_open() { # a console in the background, with the page
  docker exec -d -u kim "$box" sudo gatecontrol-agent setup "$gate" --name wartet --lan
  until_ok 20 'the page is open' sh_box 'ss -Htln | grep ":8765 "'
}
page_closed() { ! sh_box 'ss -Htln' | grep ':8765 ' >/dev/null; }
cli() { sh_box "pkill -$1 -f '^gatecontrol-agent setup gate'"; }
page_open
cli HUP; until_ok 6 'the terminal hangs up: the page closes at once' page_closed
nothing_left 'hung up'
page_open
cli KILL; until_ok 25 'the console is killed: the page closes' page_closed
nothing_left killed
page_open
# every open port of ours, whatever the address: just this one
ours=$(sh_box 'ss -Htlnp' | awk '/"gatecontrol-/ { print $4 }')
[ "$ours" = "$address:8765" ] || { sh_box 'ss -Htlnp'; fail "it listens elsewhere: $ours"; }
[ "$(curl -s --noproxy '*' -o /dev/null -w '%{http_code}' "http://$address:8765/")" = 200 ] || fail 'a neighbour does not reach the page'
[ "$(curl -s --noproxy '*' -o /dev/null -w '%{http_code}' -H 'Host: evil.example.net:8765' "http://$address:8765/")" = 421 ] || fail 'another name works'
[ "$(curl -s --noproxy '*' -o /dev/null -w '%{http_code}' -H 'X-GateControl-Setup: x' "http://$address:8765/api/info")" = 401 ] || fail 'without the PIN'
! in_box curl -sS -m 3 http://127.0.0.1:8765/ >/dev/null 2>&1 || fail 'it listens on 127.0.0.1 too'
for _ in 1 2 3 4 5; do
  curl -s --noproxy '*' -H 'X-GateControl-Setup: x' -H "Origin: http://$address:8765" -H 'Content-Type: application/json' -d '{"pin":"xxxxxx"}' "http://$address:8765/api/pin" >"$work/out"
  has '"ok":false'
done
until_ok 10 'five wrong PINs close it' sh_box '! ss -Htln | grep ":8765 "'
cli KILL || true
nothing_left 'the terminal is gone' 40; untouched 'the terminal is gone'

say 'never in the network with a public address'
in_box ip addr add 203.0.113.9/32 dev lo
console 6 '3:2' "$gate" --name nein; has 'öffentliche Adresse'; hasnt 'PIN '
console 6 '' "$gate" --name nein --lan; has 'öffentliche Adresse'
in_box ip addr del 203.0.113.9/32 dev lo
nothing_left 'a public address'

say 'never in the network of a VPN, whatever way it takes over'
vpn() { console 6 '' "$gate" --name wartet --lan; has 'über ein VPN'; hasnt 'PIN '; page_closed || fail "$1: the port is open"; }
sh_box 'mkdir -p /dev/net; [ -e /dev/net/tun ] || mknod /dev/net/tun c 10 200'
in_box ip tuntap add mode tap name tap9 && sh_box 'ip addr add 10.77.0.2/24 dev tap9; ip link set tap9 up' || fail 'no tap device here'
sh_box 'ip route add 0.0.0.0/1 via 10.77.0.1 dev tap9 onlink; ip route add 128.0.0.0/1 via 10.77.0.1 dev tap9 onlink'; vpn 'two halves'
sh_box 'ip route del 128.0.0.0/1 dev tap9'; vpn 'one half'
sh_box 'ip route del 0.0.0.0/1 dev tap9; ip route add default via 10.77.0.1 dev tap9 onlink table 77; ip rule add not fwmark 77 table 77 pref 100; ip rule add to 172.16.0.0/12 table main pref 90'; vpn 'a table of its own'
sh_box 'ip rule del pref 100; ip rule del pref 90; ip addr flush dev tap9'
# what stands on such a device is no home network either
over() { # <what> <commands that make br9>
  sh_box "$2 && ip addr add 10.77.0.2/24 dev br9 && ip link set br9 up && ip route add 0.0.0.0/1 via 10.77.0.1 dev br9 onlink && ip route add 128.0.0.0/1 via 10.77.0.1 dev br9 onlink" >"$work/out" 2>&1 || { cat "$work/out"; fail "cannot make $1"; }
  vpn "$1"
  sh_box 'ip link del br9'
}
over 'macvlan on tap' 'ip link add br9 link tap9 type macvlan'
over 'a bridge with VXLAN' 'ip link add vx9 type vxlan id 9 dstport 4789 remote 192.0.2.9 dev eth0 && ip link set vx9 up && ip link add br9 type bridge && ip link set vx9 master br9'
sh_box 'ip link del vx9'
over 'a bridge with tap and another card' 'ip link add ve9 type veth peer name ve8 && ip link set ve9 up && ip link set ve8 up && ip link add br9 type bridge && ip link set ve9 master br9 && ip link set tap9 master br9'
# next to the way to the internet they do not matter (docker, virtual machines)
sh_box 'ip link add br9 type bridge && ip link set tap9 master br9 && ip link set br9 up && ip addr add 10.77.0.1/24 dev br9; ip link add docker9 type bridge && ip addr add 10.78.0.1/16 dev docker9 && ip link set docker9 up'
console 6 '' "$gate" --name wartet --lan; has "Einrichtungsseite geöffnet: http://$address:8765"
sh_box 'ip link del br9; ip link del docker9; ip link del ve9; ip link del tap9'
nothing_left 'a VPN'

say 'what sudo sends to the terminal by itself, without the agent'
python3 -I "$root/test/setup/tty.py" 100 5 '' docker exec -it -u kim -e TERM=xterm "$box" sudo true >"$work/all"
cat -v "$work/all"

say 'GateControl does not answer in time, or plays with the terminal'
console 40 '' "$gate" --name langsam
has 'GateControl antwortet nicht'; hasnt 'Die Zeit ist um'
nothing_left slow
console 8 '' "$gate" --name steuer
has 'GateControl konnte keinen Code ausstellen'
! LC_ALL=C grep -aP '\x1b(?!\[(1|0|38;5;16;48;5;231)m)|\x07|\xc2\x9b|\xe2\x80\xae' "$work/raw" >/dev/null || fail 'something of it reached the terminal'
! grep -E '^==> gefaelscht' "$work/out" >/dev/null || fail 'a line of its own'
nothing_left 'the terminal'

say 'a setup code, typed after a long search'
console 60 '3:3,40:9999-9999-9999-9999\n' "$gate" --name wartet
has 'Dieser Code gilt nicht'; hasnt 'Die Zeit ist um'
nothing_left 'typed late'

say 'an older GateControl: the setup code, without an error'
mock_runs 302
console 5 '' "$gate" --name werkstatt; has 'Einrichtungscode aus GateControl'; hasnt 'konnte keinen Code'
mock_runs 1
console 60 '35:9999-9999-9999-9999\n' "$gate" --name werkstatt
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
has 'Einrichtungsseite geöffnet: http://'"$address:8765"; has 'Sitzungen laufen weiter (tmux)'; has 'In GateControl bestätigt'; has 'Terminalzugang eingerichtet'; has "$end"
[ -n "${GC_TEST_NO_WG:-}" ] || has '[exit] 0'
hasnt 1111-1111
nothing_left connected 40
sh_box 'cat ~gcwartung/.ssh/authorized_keys' | grep 'gatecontrol-agent:100001$' >/dev/null || fail 'not shared'
sh_box 'PATH=/usr/sbin:/usr/bin sshd -T' | grep -ix 'passwordauthentication no' >/dev/null || fail 'SSH takes passwords'
! in_box journalctl --no-pager | grep -E '1111.1111|geheim' >/dev/null || fail 'a secret is in the log'
if [ -z "${GC_TEST_NO_WG:-}" ]; then console 8 '' "$gate"; has 'schon verbunden'; fi
say "ok: $base"
