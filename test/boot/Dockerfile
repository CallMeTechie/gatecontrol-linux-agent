# A computer with systemd for test/boot/run.sh
FROM debian:12
RUN apt-get update -q && DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends systemd systemd-sysv dbus iproute2 iputils-ping nftables wireguard-tools ca-certificates && rm -rf /var/lib/apt/lists/*
COPY agent.deb gate.crt /
RUN cp /gate.crt /usr/local/share/ca-certificates/ && update-ca-certificates && dpkg -i /agent.deb && systemctl mask systemd-udevd.service getty.target console-getty.service
STOPSIGNAL SIGRTMIN+3
CMD ["/lib/systemd/systemd"]
