#!/bin/sh
# Stop the service before the files go (an upgrade keeps it set up).
set -e
case "$1" in
  upgrade|1) exit 0 ;;
esac
if [ -d /run/systemd/system ]; then
  # the set-up page was cut off while SSH was locked
  [ ! -e /etc/gatecontrol-agent/ssh-held.json ] || /usr/bin/gatecontrol-agent setup-helper --release >/dev/null 2>&1 || true
  systemctl disable --now gatecontrol-agent.service >/dev/null 2>&1 || true
  systemctl disable --now gatecontrol-agent-ssh.path gatecontrol-agent-ssh.service >/dev/null 2>&1 || true
fi
# the firewall table of the agent
command -v nft >/dev/null 2>&1 && nft delete table inet gatecontrol >/dev/null 2>&1 || true
exit 0
