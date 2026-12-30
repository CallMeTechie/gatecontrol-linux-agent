#!/bin/sh
# runs once while the image is built (Dockerfile)
set -eu
# shellcheck source=/dev/null
. /etc/os-release
# (extra-ca.crt is empty but for a proxy of the person who tests)
[ -s /extra-ca.crt ] || cp /ca.crt /extra-ca.crt
case $ID in
  debian | ubuntu)
    mkdir -p /usr/local/share/ca-certificates && cp /ca.crt /usr/local/share/ca-certificates/gate.crt && cp /extra-ca.crt /usr/local/share/ca-certificates/extra.crt
    export DEBIAN_FRONTEND=noninteractive
    apt-get update -q
    apt-get install -y -q --no-install-recommends systemd systemd-sysv dbus iproute2 iputils-ping kmod ca-certificates curl sudo procps
    update-ca-certificates
    apt-get install -y -q --no-install-recommends /package.deb
    rm -rf /var/lib/apt/lists/* ;;
  fedora)
    cp /ca.crt /etc/pki/ca-trust/source/anchors/gate.crt && cp /extra-ca.crt /etc/pki/ca-trust/source/anchors/extra.crt && update-ca-trust
    dnf install -y -q systemd iproute iputils kmod procps-ng curl sudo /package.rpm ;;
  arch)
    cp /ca.crt /etc/ca-certificates/trust-source/anchors/gate.crt && cp /extra-ca.crt /etc/ca-certificates/trust-source/anchors/extra.crt && update-ca-trust
    pacman -Syu --noconfirm --needed systemd iproute2 iputils kmod curl sudo procps-ng
    pacman -U --noconfirm /package.pkg.tar.zst ;;
esac
useradd --create-home --shell /bin/sh kim
useradd --create-home --shell /bin/sh gast
echo 'kim ALL=(ALL:ALL) NOPASSWD: ALL' >/etc/sudoers.d/kim
# units a container cannot run
systemctl mask systemd-udevd.service systemd-modules-load.service getty.target console-getty.service >/dev/null 2>&1 || true
