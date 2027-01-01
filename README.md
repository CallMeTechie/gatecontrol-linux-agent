# gatecontrol-agent

Der Linux-Agent von GateControl für das Plugin **„Fernzugriff“** · *The Linux agent of GateControl for the plugin “Remote access”*

Ein einziges statisches Programm (Go, ohne Laufzeit) als systemd-Dienst. Es hält den WireGuard-Tunnel zum
GateControl-Server, meldet das Gerät beim Plugin an und gibt **SSH (mit tmux)** und – wer einen Desktop hat – den
**Desktop** (KRdp, GNOME Remote Desktop, wayvnc, xrdp, x11vnc) frei. Standard: **nur mit Code**. Die Firewall
(nftables) öffnet den Desktop-Port je Sitzung für genau eine Adresse.

| Distribution | Paket | Architektur |
|---|---|---|
| Debian 12/13, Ubuntu 22.04/24.04 | `.deb` | amd64, arm64 |
| Raspberry Pi OS (Bookworm) | `.deb` | arm64, armhf |
| CachyOS / Arch | `.pkg.tar.zst`, `PKGBUILD` (AUR) | x86_64 (aarch64) |
| Fedora, openSUSE | `.rpm` nebenbei, **ohne Paketquelle und ohne Zusage** | x86_64, aarch64 |

## Installieren · Install

Am Rechner diese eine Zeile einfügen, mit der Adresse des eigenen GateControl. Sie installiert alles und zeigt einen Code, den du in
GateControl bestätigst · paste this one line on the computer, with the address of your GateControl:

```sh
wget -qO- https://gate.example.org/agent.sh | sh
```

## Aktualisieren · Update

```sh
sudo gatecontrol-agent update            # neueste Version installieren · install the newest version
gatecontrol-agent update --check         # nur nachsehen · only look
```

Anmeldung und Freigaben bleiben. Startet die neue Version nicht, kehrt der Rechner zur vorigen zurück · the sign-in and the shares stay;
when the new version does not start, the computer returns to the one before. Ältere Agenten ohne diesen Befehl: die Zeile von oben noch
einmal einfügen · older agents without this command: paste the line from above again.

<details>
<summary>Von Hand herunterladen · Download by hand</summary>

Alle Versionen mit Paketen, `SHA256SUMS` und `PKGBUILD`: **[Releases](https://github.com/CallMeTechie/gatecontrol-linux-agent/releases)**.
Diese Links zeigen immer auf die neueste Version · these links always give the newest version:

| System | Paket · package |
|---|---|
| Debian, Ubuntu (amd64) | [`gatecontrol-agent_amd64.deb`](https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_amd64.deb) |
| Debian, Ubuntu, Raspberry Pi OS 64 bit (arm64) | [`gatecontrol-agent_arm64.deb`](https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_arm64.deb) |
| Raspberry Pi OS 32 bit (armhf) | [`gatecontrol-agent_armhf.deb`](https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_armhf.deb) |
| CachyOS / Arch (x86_64) | [`gatecontrol-agent_x86_64.pkg.tar.zst`](https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_x86_64.pkg.tar.zst) |
| Arch Linux ARM (aarch64) | [`gatecontrol-agent_aarch64.pkg.tar.zst`](https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_aarch64.pkg.tar.zst) |
| Fedora, openSUSE (x86_64, ohne Zusage) | [`gatecontrol-agent_x86_64.rpm`](https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_x86_64.rpm) |
| Fedora, openSUSE (aarch64, ohne Zusage) | [`gatecontrol-agent_aarch64.rpm`](https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_aarch64.rpm) |

```sh
# Debian, Ubuntu, Raspberry Pi OS – arch: amd64, arm64 oder armhf (dpkg --print-architecture)
arch=$(dpkg --print-architecture)
curl -LO https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_$arch.deb && sudo apt install ./gatecontrol-agent_$arch.deb

# CachyOS, Arch
curl -LO https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_x86_64.pkg.tar.zst && sudo pacman -U gatecontrol-agent_x86_64.pkg.tar.zst

# Fedora (ohne Zusage)
curl -LO https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_x86_64.rpm && sudo dnf install ./gatecontrol-agent_x86_64.rpm
```

Prüfen · verify: `SHA256SUMS` von der Release-Seite laden, dann `sha256sum -c --ignore-missing SHA256SUMS`.

Mit GitHubs Programm auch die Signatur · with the GitHub CLI the signature as well:
`gh attestation verify gatecontrol-agent_amd64.deb --repo CallMeTechie/gatecontrol-linux-agent`.

</details>

## Einrichten im Browser · Set up in the browser

Mit Bildschirm: Paket installieren, im Menü **„GateControl einrichten“** öffnen, Adresse und Code eingeben, fertig. Ohne Menüeintrag:
`sudo gatecontrol-agent setup`. · With a screen: install the package, open **“Set up GateControl”** in the menu, enter address and code.

## Schnellstart (DE)

```sh
sudo apt install ./gatecontrol-agent_arm64.deb                # oder: sudo pacman -U gatecontrol-agent_x86_64.pkg.tar.zst
sudo gatecontrol-agent enroll https://gate.example.org 7F3A-91C2-0B5D-E448   # Code aus „Meine Geräte › Gerät hinzufügen“
sudo gatecontrol-agent share ssh --as pi --tmux
sudo gatecontrol-agent ssh allow wartung                       # Konto für den Schalter im Fernzugriff freigeben (nie root)
sudo gatecontrol-agent share desktop                           # nur mit Desktop
sudo gatecontrol-agent status
sudo gatecontrol-agent code                                         # Code für die Person, die helfen soll
sudo gatecontrol-agent allow <id>                              # die Anfrage am Gerät bestätigen (Standard)
```

Alles Weitere: [docs/HANDBUCH.md](docs/HANDBUCH.md).

## Quick start (EN)

```sh
sudo apt install ./gatecontrol-agent_amd64.deb             # see “Download” above
sudo gatecontrol-agent enroll https://gate.example.org 7F3A-91C2-0B5D-E448   # code from “My devices › Add device”
sudo gatecontrol-agent share ssh --as alice --tmux
sudo gatecontrol-agent ssh allow alice                         # release an account for the switch in Remote access (never root)
sudo gatecontrol-agent share desktop
sudo gatecontrol-agent status
sudo gatecontrol-agent code
sudo gatecontrol-agent allow <id>                              # confirm the request at the device (default)
```

More: [docs/HANDBOOK.md](docs/HANDBOOK.md).

## Voraussetzungen · Requirements

* GateControl mit Plugin **Fernzugriff ≥ 1.6.0** (Linux-Geräte) · GateControl with the plugin Remote access ≥ 1.6.0
* Kernel mit WireGuard (≥ 5.6), `nftables`; für SSH `openssh-server`, empfohlen `tmux`
* Das Recht „Eigene Geräte freigeben“ · the right “Share own devices”

## Sicherheit · Security

* Dienst als eigener Benutzer `gatecontrol`, nur `CAP_NET_ADMIN`, systemd-Härtung (`ProtectSystem=strict`,
  `NoNewPrivileges`, Systemaufruf-Filter …). Was root braucht, macht die CLI unter `sudo` (Einrichtung) oder der
  kleine Root-Helfer `gatecontrol-agent-ssh.path` → `.service` (nur GateControls Zeile in `authorized_keys`, ohne Netz):
  Der Dienst schreibt nur einen Wunsch (JSON), der Helfer prüft ihn streng – nur Konten der lokalen Freigabeliste
  (`sudo gatecontrol-agent ssh allow <konto>`), nie root, nur `ssh-ed25519`, höchstens zwei Schlüssel, Absender im VPN.
  Kein sudoers-Eintrag, kein Fernbefehl. · The service only writes a wish; a small root helper (path unit, no network)
  checks it strictly and writes GateControl's line for a locally released account, never root.
* `gatecontrol-agent-update.service` (root) läuft nur während eines Updates, gestartet vom Befehl oder, wenn GateControl darum bittet,
  über `gatecontrol-agent-update.path`. Er nimmt von niemandem etwas an: weder Adresse noch Version,
  Datei oder Prüfsumme. Er lädt nur von den Releases dieses Projekts, nur Neueres, und installiert nur, was der Release-Ablauf auf `main`
  signiert hat (GitHub-Attestierung, [docs/RELEASE.md](docs/RELEASE.md)). · Runs only during an update, takes nothing from anybody, and
  installs only newer releases that the release workflow on `main` signed.
* `gatecontrol-agent-keep-ssh.service` läuft einmal nach Installation oder Update als root, ohne Netz: Er vermerkt einen vorhandenen
  `openssh-server` als gewollt, damit `autoremove` ihn nicht entfernt. · Runs once as root, without network: notes an SSH server that is
  there as wanted.
* Die Einrichtungsseite (`setup`) läuft nur, solange sie jemand geöffnet hat: der Webteil als eigene systemd-Einheit mit
  `DynamicUser`, ohne Rechte und ohne Netz außer `127.0.0.1`, der Root-Teil daneben kennt nur wenige feste Aufträge und prüft
  alles selbst. Einmaliger Schlüssel, nur das Konto, das sie geöffnet hat, Prüfung von `Host` und `Origin`, strenge CSP.
  · The set-up page runs only while somebody has it open: a web part without rights and a root part with a few fixed orders.
* Token nur in `/var/lib/gatecontrol-agent/token` (0600); im Journal stehen nie Token, Schlüssel oder Codes.
* GateControls SSH-Schlüssel gilt nur vom Server aus (`from="<Hub>",no-agent-forwarding,no-X11-forwarding,no-port-forwarding,no-user-rc`),
  der Host-Schlüssel wird beim Anmelden angeheftet. Wechselt GateControl seinen Schlüssel, trägt der Agent den neuen
  selbst ein (während des Wechsels zwei Zeilen) und meldet den Fingerprint im Herzschlag.
* Nur das VPN-Netz wird geroutet (keine Standardroute, kein DNS).

## Entwicklung · Development

```sh
make test lint build packages     # Go ≥ 1.25, golangci-lint v2, nfpm v2.45
```

CI (`.github/workflows/ci.yml`): Lint, `go test -race`, Build amd64/arm64/armhf, Pakete als Artefakte.

Release (`.github/workflows/release.yml`) – automatisch beim Merge auf `main`, nie von Hand (keine Tags,
keine Versionen setzen). Die erste Zeile des Merge-Commits (PR-Titel) entscheidet: `ci`/`docs`/`test`/`style`/`chore`
→ kein Release, `chore(deps)` → Release, `feat` → Minor, alles andere → Patch; der erste Release ist 1.0.0.
Der Workflow hebt `VERSION` an, macht aus `[Unreleased]` im CHANGELOG die Version, committet
„chore: bump version to X.Y.Z“, baut alle Pakete (`make packages`), `SHA256SUMS`, `PKGBUILD` und die Kopien ohne
Versionsnummer (`scripts/release-assets.sh`), pusht, taggt `vX.Y.Z` und legt das GitHub-Release an. Die Version
kommt aus der Datei `VERSION` (Makefile → `-ldflags` → `gatecontrol-agent --version`, nfpm → Pakete).
Ein signiertes apt-Archiv wird als Artefakt vorbereitet, aber nicht veröffentlicht. Secrets (Namen, keine Werte):
`APT_SIGNING_KEY` (ASCII-armored privater GPG-Schlüssel), `APT_SIGNING_KEY_ID`, `APT_SIGNING_PASSPHRASE`; ohne sie
wird das apt-Archiv übersprungen. Details: [docs/RELEASE.md](docs/RELEASE.md).

## License

UNLICENSED / private. See [LICENSE](LICENSE).
