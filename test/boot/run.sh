#!/usr/bin/env bash
# The tunnel after a restart of the computer: the package in a container with systemd as PID 1, a real WireGuard hub on
# this machine (scripts/bootmock). The name of the VPN server stands in /etc/hosts, which docker writes anew at every
# start: after a restart it does not resolve until the line is put back — DNS that comes later than the service.
#
#   sudo test/boot/run.sh <agent.deb>        needs root, docker, go, openssl and WireGuard in the kernel
#
#   GC_BOOT_BUG=1  the counter check with a package up to 1.1.0: there the tunnel stays away until the service is restarted
set -euo pipefail
deb=$1
root=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d)
box="gc-boot-$$"
port=$((20000 + RANDOM % 20000))
mock=''

finish() {
  rc=$?
  if [ "$rc" -ne 0 ]; then
    echo '--- FAILED ---'
    docker exec "$box" gatecontrol-agent status || true
    docker exec "$box" wg show wg-gc endpoints || true
    docker exec "$box" cat /etc/hosts || true
    docker exec "$box" journalctl --no-pager -n 60 -u gatecontrol-agent || true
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
reported() { curl -fsS --cacert "$work/cert.pem" --resolve "gate.example.test:$port:127.0.0.1" "https://gate.example.test:$port/vpn"; }
# until_ok <seconds> <what> <command …>
until_ok() {
  local n=$1 what=$2; shift 2
  for _ in $(seq "$n"); do if "$@" >/dev/null 2>&1; then echo "ok: $what"; return 0; fi; sleep 1; done
  fail "$what"
}
# Through the tunnel and nothing else: the hub's address lies on this machine and answers over the docker bridge too. So the
# ping is bound to the interface (no interface, no peer or no handshake: no answer).
through() { docker exec "$box" ping -I wg-gc -c 1 -W 1 10.98.0.1; }
endpoint_is() { docker exec "$box" wg show wg-gc endpoints | grep -F "$(printf '\t')$1:" >/dev/null; }
says() { [ "$(reported)" = "$1" ]; }
status_says() { docker exec "$box" gatecontrol-agent status --json | grep "\"problem\": \"$1\"" >/dev/null; }
dns() { docker exec "$box" sh -c "grep -v vpn.example.test /etc/hosts >/tmp/h; [ -z '$1' ] || echo '$1 vpn.example.test' >>/tmp/h; cat /tmp/h >/etc/hosts"; }
booted() { case $(docker exec "$box" systemctl is-system-running 2>/dev/null) in running | degraded) true ;; *) false ;; esac; }

openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj '/CN=gate.example.test' -addext 'subjectAltName=DNS:gate.example.test' \
  -keyout "$work/key.pem" -out "$work/cert.pem" 2>/dev/null
(cd "$root" && go build -o "$work/bootmock" ./scripts/bootmock)
"$work/bootmock" ":$port" "$port" "$work/cert.pem" "$work/key.pem" >"$work/mock.log" 2>&1 &
mock=$!
until_ok 20 'the stand-in runs' grep ready "$work/mock.log"
mkdir "$work/build"
cp "$root/test/boot/Dockerfile" "$work/build/"; cp "$deb" "$work/build/agent.deb"; cp "$work/cert.pem" "$work/build/gate.crt"
docker build -q -t "$box" "$work/build" >/dev/null
docker run -d --name "$box" --hostname appserver --privileged --cgroupns=private --tmpfs /run --tmpfs /run/lock --add-host gate.example.test:host-gateway "$box" >/dev/null
until_ok 60 'the computer runs' booted
gw=$(docker exec "$box" awk '$2 == "gate.example.test" { print $1; exit }' /etc/hosts)

say 'set up'
dns "$gw"
docker exec "$box" gatecontrol-agent enroll "https://gate.example.test:$port" 1111-1111-1111-1111
until_ok 30 'the tunnel stands' through
[ -n "${GC_BOOT_BUG:-}" ] || until_ok 20 'and is reported' says connected

# The installed service: its limits, and who may open which socket. The stand-in does not know Claude Code, so the right
# answer is „server_old“: it went from the account through the socket, the service, the tunnel and TLS and back.
as_demo() { docker exec -i "$box" runuser -u demo -- "$@"; }
asks() { (echo '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'; sleep 5) | as_demo gatecontrol-agent mcp | grep '"id":1,.*"reason":"server_old"' >/dev/null; }
if [ -z "${GC_BOOT_BUG:-}" ]; then
  say 'Claude Code: limits and sockets of the installed service'
  pid=$(docker exec "$box" systemctl show -p MainPID --value gatecontrol-agent.service)
  docker exec "$box" grep -E '^Max core file size +0 +0 ' "/proc/$pid/limits" || fail 'a core dump is possible'
  [ "$(docker exec "$box" cat /sys/fs/cgroup/system.slice/gatecontrol-agent.service/memory.max)" = 671088640 ] || fail 'no limit for the memory'
  docker exec "$box" sh -c "tr '\\0' '\\n' </proc/$pid/environ" | grep -x 'GOMEMLIMIT=400MiB' || fail 'GOMEMLIMIT is missing'
  docker exec "$box" useradd -m -s /bin/bash demo
  until_ok 5 'an ordinary account reaches GateControl through claude.sock' asks
  docker exec "$box" test -S /run/gatecontrol-agent/agent.sock || fail 'there is no agent.sock'
  ! as_demo test -w /run/gatecontrol-agent/agent.sock || fail 'an ordinary account can open agent.sock'
  ! as_demo ls /run/gatecontrol-agent >/dev/null 2>&1 || fail 'an ordinary account can list the directory'
  if echo | docker exec -i "$box" gatecontrol-agent mcp 2>/dev/null; then fail 'root got in'; fi
  echo 'ok: agent.sock, the directory and root stay closed'
fi

say 'the computer restarts, DNS is not there yet'
docker restart -t 20 "$box" >/dev/null
until_ok 60 'the computer runs' booted
if [ -n "${GC_BOOT_BUG:-}" ]; then
  until_ok 60 'the service runs' docker exec "$box" systemctl is-active --quiet gatecontrol-agent.service
  sleep 5
  dns "$gw"
  sleep 60
  ! through >/dev/null 2>&1 || fail 'the old package has a tunnel: this test proves nothing'
  echo 'ok: DNS has been there for a minute, the tunnel has not'
  docker exec "$box" systemctl restart gatecontrol-agent.service
  until_ok 30 'only a restart of the service brings it' through
  exit 0
fi
until_ok 60 'the service says why there is no VPN' status_says dns
until_ok 20 'GateControl hears of it too' says dns
! through >/dev/null 2>&1 || fail 'a tunnel without DNS?'
sleep 15

say 'DNS comes'
dns "$gw"
until_ok 70 'the tunnel stands without any help' through
until_ok 20 'and is reported' says connected

say 'a restart with everything in place'
docker exec "$box" sh -c "printf '[Unit]\nBefore=gatecontrol-agent.service\n[Service]\nType=oneshot\nExecStart=/bin/sh -c \"echo $gw vpn.example.test >>/etc/hosts\"\n[Install]\nWantedBy=multi-user.target\n' >/etc/systemd/system/names.service; systemctl enable -q names.service"
docker restart -t 20 "$box" >/dev/null
until_ok 90 'the tunnel stands after the restart' through

say 'somebody deletes the interface and empties the firewall'
docker exec "$box" ip link delete wg-gc
docker exec "$box" nft flush ruleset
until_ok 60 'the tunnel is back' through
until_ok 60 'the firewall table is back' docker exec "$box" nft list table inet gatecontrol

say 'the server moved: the old address is silent'
dns 192.0.2.1
# Go keeps /etc/hosts for 5 seconds (net/hosts.go, cacheMaxAge) and the step before may have looked the name up just now:
# without this pause the tunnel would be set up with the old address once more — and rightly connect.
sleep 6
docker exec "$box" ip link delete wg-gc
until_ok 45 'the tunnel points to the silent address' endpoint_is 192.0.2.1
until_ok 60 'no answer is said' status_says no_handshake
dns "$gw"
until_ok 75 'the tunnel finds the new address' through
endpoint_is "$gw" || fail 'connected, but not to the new address'
until_ok 20 'and is reported' says connected
say ok
