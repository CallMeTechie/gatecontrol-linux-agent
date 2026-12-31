# A freshly installed computer for test/setup/run.sh: systemd as PID 1, no openssh-server, tmux or nftables.
ARG BASE=debian:12
FROM ${BASE}
COPY prepare.sh ca.crt extra-ca.crt page.sh own-sshd.sh package* /
RUN sh /prepare.sh
STOPSIGNAL SIGRTMIN+3
CMD ["/lib/systemd/systemd"]
