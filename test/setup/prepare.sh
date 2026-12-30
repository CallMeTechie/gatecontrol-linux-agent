#!/bin/sh
# prepare.sh          while the image is built (Dockerfile): the system without the package
# prepare.sh package  in the running system: installs it, as a person does
set -eu
# shellcheck source=/dev/null
. /etc/os-release
# (extra-ca.crt is empty but for a proxy of the person who tests)
[ -s /extra-ca.crt ] || cp /ca.crt /extra-ca.crt
if [ "${1:-}" = package ]; then
  case $ID in
    debian | ubuntu) export DEBIAN_FRONTEND=noninteractive; apt-get update -q && apt-get install -y -q --no-install-recommends /package.deb && rm -rf /var/lib/apt/lists/* ;;
    fedora) dnf install -y -q /package.rpm ;;
    arch) pacman -U --noconfirm /package.pkg.tar.zst ;;
  esac
  exit
fi
case $ID in
  debian | ubuntu)
    mkdir -p /usr/local/share/ca-certificates && cp /ca.crt /usr/local/share/ca-certificates/gate.crt && cp /extra-ca.crt /usr/local/share/ca-certificates/extra.crt
    export DEBIAN_FRONTEND=noninteractive
    apt-get update -q
    apt-get install -y -q --no-install-recommends systemd systemd-sysv dbus iproute2 iputils-ping kmod ca-certificates curl sudo procps
    update-ca-certificates
    rm -rf /var/lib/apt/lists/* ;;
  fedora)
    cp /ca.crt /etc/pki/ca-trust/source/anchors/gate.crt && cp /extra-ca.crt /etc/pki/ca-trust/source/anchors/extra.crt && update-ca-trust
    # (without what is only recommended: that brings an SSH server)
    dnf install -y -q --setopt=install_weak_deps=False systemd iproute iputils kmod procps-ng curl sudo ;;
  arch)
    cp /ca.crt /etc/ca-certificates/trust-source/anchors/gate.crt && cp /extra-ca.crt /etc/ca-certificates/trust-source/anchors/extra.crt && update-ca-trust
    pacman -Syu --noconfirm --needed systemd iproute2 iputils kmod curl sudo procps-ng ;;
esac
useradd --create-home --shell /bin/sh kim
useradd --create-home --shell /bin/sh gast
echo 'kim ALL=(ALL:ALL) NOPASSWD: ALL' >/etc/sudoers.d/kim
# units a container cannot run (without udev systemd-networkd never says that the network is there)
systemctl mask systemd-networkd-wait-online.service systemd-udevd.service systemd-modules-load.service getty.target console-getty.service >/dev/null 2>&1 || true
