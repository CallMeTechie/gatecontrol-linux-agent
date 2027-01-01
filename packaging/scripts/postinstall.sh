#!/bin/sh
# gatecontrol-agent: account, directories, systemd (Debian, Raspberry Pi OS, Arch, RPM)
set -e
if command -v systemd-sysusers >/dev/null 2>&1; then
  systemd-sysusers /usr/lib/sysusers.d/gatecontrol-agent.conf || true
fi
if ! getent passwd gatecontrol >/dev/null 2>&1; then
  useradd --system --home-dir /var/lib/gatecontrol-agent --no-create-home --shell /usr/sbin/nologin gatecontrol 2>/dev/null || \
    adduser --system --group --home /var/lib/gatecontrol-agent --no-create-home gatecontrol
fi
if command -v systemd-tmpfiles >/dev/null 2>&1; then
  systemd-tmpfiles --create /usr/lib/tmpfiles.d/gatecontrol-agent.conf || true
fi
if [ -d /run/systemd/system ]; then
  systemctl daemon-reload || true
  # the root helper that writes GateControl's SSH line (only on the service's wish)
  systemctl enable --now gatecontrol-agent-ssh.path >/dev/null 2>&1 || true
  # and the one that looks for an update (when Fernzugriff asks)
  systemctl enable --now gatecontrol-agent-update.path >/dev/null 2>&1 || true
  # once: an SSH server that came along with an earlier version is noted as wanted (it waits until this installation is through)
  systemctl enable gatecontrol-agent-keep-ssh.service >/dev/null 2>&1 || true
  systemctl start --no-block gatecontrol-agent-keep-ssh.service >/dev/null 2>&1 || true
  # already set up: the new version runs at once
  if [ -s /var/lib/gatecontrol-agent/token ]; then
    systemctl try-restart gatecontrol-agent.service || true
  fi
fi
if [ ! -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then
  # image build without a running systemd: enabled for the first boot
  systemctl enable gatecontrol-agent-ssh.path gatecontrol-agent-update.path gatecontrol-agent-keep-ssh.service >/dev/null 2>&1 || true
fi
if [ ! -s /var/lib/gatecontrol-agent/token ]; then
  echo "gatecontrol-agent: connect this computer with the menu entry \"Set up GateControl\" or  sudo gatecontrol-agent setup"
fi
exit 0
