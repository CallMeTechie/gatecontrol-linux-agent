<!-- version: 1.0.0 -->
# gatecontrol-agent – Handbuch

Der Agent macht einen Linux-Rechner – mit oder ohne Desktop – im Plugin **Fernzugriff** von GateControl erreichbar:
SSH im Terminal von GateControl (mit tmux) und, wenn vorhanden, der Desktop über RDP oder VNC.

## 0. Alles in einer Zeile

Füge diese Zeile am Rechner ein, mit der Adresse deines GateControl:

```
wget -qO- https://gate.example.org/agent.sh | sh
```

Sie installiert, was fehlt, und zeigt einen Code und einen QR-Code. Bestätige ihn in GateControl, fertig. Auf einem Rechner, der schon
verbunden ist, aktualisiert sie den Agenten; Anmeldung und Freigaben bleiben.

Lieber mit einem Code aus GateControl? Der Dialog **Fernzugriff › Gerät hinzufügen ›
„Linux-Gerät mit Agent“** zeigt sie fertig mit Code an:

```
wget -qO- https://gate.example.org/agent.sh | GC_CODE=7F3A-91C2-0B5D-E448 sh -s --
```

Sie installiert, was fehlt, löst den Code ein und gibt SSH für das Konto `gcwartung` frei (ohne Passwort, ohne sudo).
Das Skript kommt vom eigenen GateControl und nennt die Prüfsumme des Agents selbst; ein ausgetauschtes Paket wird
abgelehnt. Die Abschnitte 1 bis 3 beschreiben dieselben Schritte einzeln.

### Aktualisieren

```
sudo gatecontrol-agent update
```

Das lädt die neueste Version, prüft ihre Signatur, installiert sie mit apt, pacman oder dnf und wartet, bis der Agent wieder läuft.
`gatecontrol-agent update --check` sieht nur nach. Agenten ohne diesen Befehl aktualisierst du mit der Zeile oben.

* **Die Verbindung bricht ab?** Das Update läuft weiter, auch wenn du über den Fernzugriff angemeldet bist. Rufe den Befehl noch einmal
  auf, dann siehst du, wie weit es ist.
* **Die neue Version startet nicht** oder verbindet sich nicht mehr mit GateControl, obwohl die alte verbunden war: Der Rechner kehrt von
  selbst zur vorigen zurück.
* **Kein Internet, kein Platz, falsche Signatur:** Es wird nichts geändert, und der Befehl sagt den Grund. Installiert gerade ein anderes
  Programm etwas, wartet das Update bis zu fünf Minuten.
**Aus GateControl:** Unter **Fernzugriff › Geräte** steht die Version und, wenn es eine neue gibt, der Knopf „Aktualisieren“. Dort lässt
sich auch „Automatisch aktualisieren“ einschalten (Vorgabe: aus): nachts zwischen 3 und 5 Uhr nach der Uhr dieses Rechners, neue Versionen
erst nach 3 Tagen, nie während einer Sitzung. Eine Version, die hier nicht lief, versucht er nachts nicht noch einmal. GateControl sagt
dem Rechner nur, dass er nachsehen soll. Woher das Update kommt und was es ist, entscheidet der Rechner selbst.
Möchtest du das an diesem Rechner nicht: `sudo gatecontrol-agent update --remote off`. Der Befehl `update` geht hier weiter.

* **Mehr dazu** steht im Journal: `sudo journalctl -u gatecontrol-agent-update`.

## 1. Installieren

Am einfachsten mit der Zeile aus Abschnitt 0.

<details>
<summary>Von Hand</summary>

Die Pakete liegen auf der Seite **[Releases](https://github.com/CallMeTechie/gatecontrol-linux-agent/releases)** (alle Versionen, mit `SHA256SUMS`).
Die folgenden Befehle laden immer die neueste Version:

| System | Befehl |
|---|---|
| Debian, Ubuntu, Raspberry Pi OS | `curl -LO https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_amd64.deb && sudo apt install ./gatecontrol-agent_amd64.deb` (statt `amd64`: `arm64` oder `armhf`, siehe `dpkg --print-architecture`) |
| CachyOS, Arch | `curl -LO https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_x86_64.pkg.tar.zst && sudo pacman -U gatecontrol-agent_x86_64.pkg.tar.zst` (ARM: `aarch64`) oder aus dem AUR (`paru -S gatecontrol-agent`, sobald veröffentlicht; das `PKGBUILD` liegt jedem Release bei) |
| Fedora, openSUSE (ohne Zusage) | `curl -LO https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_x86_64.rpm && sudo dnf install ./gatecontrol-agent_x86_64.rpm` (ARM: `aarch64`) |

Eine bestimmte Version: auf der Release-Seite die Datei mit Versionsnummer nehmen, z. B.
`gatecontrol-agent_1.0.0-1_arm64.deb`. Installiert ist: `gatecontrol-agent --version`.

</details>

Das Paket legt den Benutzer `gatecontrol` an, die Verzeichnisse `/etc/gatecontrol-agent` und
`/var/lib/gatecontrol-agent`, den Dienst `gatecontrol-agent.service` (er startet erst nach der Einrichtung) und den
kleinen Root-Helfer `gatecontrol-agent-ssh.path` (schreibt die SSH-Zeile, siehe Abschnitt 3).
Einen SSH-Server bringt das Paket nicht mit. Die Einrichtungsseite installiert ihn bei Bedarf, nur mit Schlüsseln. Für `share ssh` von
Hand brauchst du `openssh-server` (Arch: `openssh`).

**Update von 1.2.0 oder älter:** Diese Versionen brachten `openssh-server` mit. Damit `apt autoremove` oder `dnf autoremove` ihn nicht
entfernt, vermerkt der Agent einen vorhandenen SSH-Server nach dem Update einmal als gewollt (`gatecontrol-agent-keep-ssh.service`, meist
nach ein bis zwei Minuten, installiert und startet nichts). Rufe `autoremove` erst danach auf. Nachsehen: `journalctl -u gatecontrol-agent-keep-ssh`. Von Hand:
`sudo apt-mark manual openssh-server` oder `sudo dnf mark user openssh-server`. Brauchst du ihn nicht, entferne ihn selbst.

Eine eigene apt-Paketquelle folgt (siehe Abschnitt 9).

## 2. Einrichten

### Im Browser

Auf einem Rechner mit Bildschirm brauchst du keine Konsole: Öffne im Menü **„GateControl einrichten“** und gib das Passwort eines
Administrators ein. Der Browser öffnet die Einrichtungsseite. (Fehlt der Menüeintrag, fehlt das Programm `pkexec`. Dann hilft
`sudo gatecontrol-agent setup`, der Befehl zeigt die Adresse für den Browser an.)

1. **Dieser Rechner:** Name, Konto für das Terminal (dein eigenes oder ein neues, `gcwartung`, ohne Administratorrechte; nie root),
   „Sitzungen laufen weiter“ (tmux) und, wenn es einen Desktop-Server gibt, „Desktop freigeben“.
2. **Bestätigen:** Gib die Adresse ein, unter der du GateControl im Browser öffnest. Dann zeigt die Seite einen Code und einen QR-Code.
   Scanne ihn mit dem Handy, melde dich in GateControl an, gib den Code ein und bestätige. Dort stehen Name, Konto und Desktop. Der
   QR-Code öffnet nur die Seite, den Code tippst du immer selbst. Er gilt 10 Minuten. Bestätigen können Administratoren. Oder du wählst
   „Code eingeben“ und nimmst den Einrichtungscode aus **Fernzugriff › Gerät hinzufügen › „Linux-Gerät mit Agent“**. Kennt dein
   GateControl das Bestätigen noch nicht, zeigt die Seite nur dieses Feld.
3. **Prüfen:** Die Seite installiert, was fehlt, löst den Code ein und wartet auf das VPN. Hakt es, steht da, woran es liegt.
   „Angaben kopieren“ nimmt die Einzelheiten mit, ohne Code und Schlüssel.
4. **Fertig:** weiter in GateControl. Ob Berechtigte ohne Code verbinden dürfen, hast du dort beim Erzeugen des Codes gewählt.

Die Seite öffnet sich nie von selbst und ist nur auf diesem Rechner erreichbar (`127.0.0.1`, jedes Mal ein anderer Port), nur für
das Konto, das sie geöffnet hat, und nur in einem Browser. Sie schließt sich danach, spätestens nach 30 Minuten oder mit einem
Neustart. Wird sie nach dem Einlösen des Codes unterbrochen (Neustart, Stromausfall), öffne sie einfach noch einmal: Sie macht dort
weiter, ein neuer Code ist nicht nötig. Den Dienst verändert sie nicht. Lief bisher kein SSH, geht es nur mit Schlüsseln an; lassen seine Einstellungen Passwörter
zu, bleibt es aus. Wird der Code nicht angenommen, ist SSH danach wieder aus.

Gut zu wissen:

* Der Link ist an dein Konto gebunden, nicht an den Browser. Programme, die unter **deinem** Konto laufen, könnten ihn vor dir benutzen.
  Steht im Browser „Diese Seite ist zu“ und war das nicht dein Fenster, verbinde nichts und starte neu. Das andere Fenster ist dann zu.
* Wer sich direkt als root anmeldet, ist dem Agent manchmal nicht bekannt. Dann gilt der Link für jedes Konto des Rechners. Die Konsole
  und die Seite sagen das. Gib ihn niemandem.
* SSH, das schon läuft oder mit dem Rechner startet, behält seine Einstellungen. Ist es eingeschaltet, aber gerade angehalten, wird es nur
  gestartet, wenn es keine Passwörter zulässt. Hat ein Administrator es gesperrt (`systemctl mask`), bleibt es gesperrt.

### Ohne Bildschirm: am Handy bestätigen

```
sudo gatecontrol-agent setup gate.example.org
```

Die Konsole zeigt den Code und einen QR-Code. Bestätige am Handy wie oben, dann richtet der Rechner den Rest ein. Ohne Angabe nimmt er
seinen Hostnamen und das Konto, das `sudo` aufgerufen hat, sonst `gcwartung`. Optionen: `--user KONTO`, `--name NAME`, `--no-tmux`,
`--desktop`. Taste 3 nimmt einen Einrichtungscode an. Strg+C bricht ab; solange nichts bestätigt ist, wurde nichts geändert.

**Taste 2** (oder `--lan`) öffnet die Einrichtungsseite im Heimnetz, etwa für das Handy oder einen anderen PC. Die Konsole nennt Adresse
und PIN. Dort gelten strengere Regeln, denn im Heimnetz könnte jemand mitlesen:

* Nur auf deinen Wunsch, nur an der privaten Adresse des Rechners (Port 8765), nur für Geräte im selben Netz, höchstens 30 Minuten.
* Eine PIN, ein Browser. Nach 5 falschen PINs ist die Seite zu.
* Die Adresse von GateControl steht fest, und einen Einrichtungscode kannst du dort nicht eintippen.
* Erst deine Bestätigung in GateControl verbindet den Rechner. Vergleiche dort Code, Name und Konto mit der **Konsole**.
* Schließt du die Konsole, schließt sich die Seite.
* Nie auf Rechnern mit öffentlicher Adresse, nie auf gemieteten Rechnern und nie, wenn die Internetverbindung über ein VPN läuft. Die
  Konsole sagt dann, warum. Bestätige in dem Fall mit dem Code aus der Konsole.

### In der Konsole, mit Einrichtungscode

1. Im Portal unter **Meine Geräte › Gerät hinzufügen** einen Code erzeugen (oder vom Admin geben lassen).
   Der Code gilt 10 Minuten und nur einmal.
2. Auf dem Linux-Rechner:

```
sudo gatecontrol-agent enroll https://gate.example.org 7F3A-91C2-0B5D-E448
  Server ............ gate.example.org  ok
  Gerätename ........ pi-garten
  WireGuard ......... wg-gc 10.8.0.41  (netlink)
  Host-Schlüssel .... ssh-ed25519 SHA256:k9Q…  wird gemeldet
```

Mit `--code-stdin` statt des Codes liest der Befehl ihn von der Standardeingabe (`echo <code> | sudo … enroll <server> --code-stdin`).

Optionen: `--name <gerätename>` (Standard: Hostname), `--wg wg-quick` (wenn netlink nicht geht, z. B. im Container;
braucht `wireguard-tools`), `--interface <name>` (Standard `wg-gc`).

Der Agent routet **nur das VPN-Netz** von GateControl – keine Standardroute, kein DNS. Der Rest des Rechners
bleibt, wie er ist.

Eine erneute Anmeldung mit `enroll` beginnt neu: nur mit Code, Bestätigung am Gerät, nichts freigegeben, die Freigabeliste der Konten ist leer. Danach `share …` und `ssh allow …` noch einmal ausführen.

## 3. SSH freigeben

```
sudo gatecontrol-agent share ssh --as pi --tmux
  SSH freigegeben für pi · GateControl-Schlüssel eingetragen · tmux 3.3a gefunden
```

* Der Agent trägt GateControls öffentlichen Schlüssel in `~pi/.ssh/authorized_keys` ein – nur gültig vom Server
  aus, ohne Weiterleitungen und ohne `~/.ssh/rc`:
  `from="10.8.0.1",no-agent-forwarding,no-X11-forwarding,no-port-forwarding,no-user-rc ssh-ed25519 … gatecontrol-agent:<gerät>`.
  Eigene Zeilen bleiben unberührt, Symlinks und Dateien anderer Konten werden abgelehnt.
* Welcher Schlüssel: der **GateControl-Schlüssel** aus den Einstellungen des Servers (wenn der Admin „Auch im
  Fernzugriff verwenden“ eingeschaltet hat) oder ein **Gerätschlüssel** nur für diesen Rechner. Der private Teil
  bleibt immer auf dem Server.
* `share ssh --as <konto>` gibt das Konto zugleich frei (siehe unten).
* `--install-tmux` installiert tmux, wenn es fehlt. Ohne tmux gibt es eine normale Shell, die mit der Verbindung endet.
* `root` kann nie freigegeben werden.
* `sudo gatecontrol-agent share ssh off` nimmt die Freigabe und den Schlüssel zurück.

Der Host-Schlüssel des Rechners wird bei der Anmeldung an GateControl gemeldet und dort angeheftet; schon die
erste Verbindung wird geprüft.

### Wartung mit dem GateControl-Schlüssel, Schalter im Fernzugriff

Ein Admin kann SSH auch im Fernzugriff einschalten (Gerät › „Wartung mit GateControl-Schlüssel“, mit Kontowahl) –
aber **nur für Konten, die hier am Rechner einmal freigegeben wurden**. So kann aus der Ferne niemand ein beliebiges
Konto öffnen.

```
sudo gatecontrol-agent ssh account create wartung     # optional: eigenes Wartungskonto
  Konto wartung angelegt (ohne Passwort, ohne sudo).
sudo gatecontrol-agent ssh allow wartung
  Konto wartung darf für die Wartung mit dem GateControl-Schlüssel
  eingeschaltet werden (im Fernzugriff oder hier).
gatecontrol-agent ssh accounts                         # die Freigabeliste
sudo gatecontrol-agent ssh disallow wartung            # zurücknehmen: die Zeile geht sofort
```

* `ssh account create [<konto>]` (Standard `gcwartung`) legt ein Konto ohne Passwort und **ohne sudo** an
  (Anmeldung nur mit Schlüssel). Gibt es das Konto schon, bleibt es unverändert. `--sudo` gibt ihm sudo ohne Passwort – wer sich dann anmeldet, ist root.
* Die Freigabeliste liegt in `/etc/gatecontrol-agent/ssh-accounts` (nur root schreibt sie).
* Es zählt die **letzte Änderung**: Schaltest du hier `share ssh …` oder `share ssh off`, gilt das, bis jemand den
  Schalter im Fernzugriff wieder ändert – und umgekehrt.
* Wechselt GateControl seinen Schlüssel, bringt der Herzschlag beide Schlüssel; der Agent trägt sie ohne dein Zutun
  ein (zwei Zeilen mit demselben Kommentar) und nach dem Abschluss nur noch den neuen.
* Der Agent meldet im Herzschlag, welcher Schlüssel eingetragen ist (Fingerprint), die Freigabeliste und wie bisher
  den Host-Schlüssel. Ausschalten (im Fernzugriff, hier, beim Kontowechsel oder bei `unenroll`) entfernt die Zeile.
* Code oder Bestätigung am Gerät gelten weiter wie eingestellt: Der Schlüssel ersetzt nur die Anmeldung, nicht die
  Freigabe durch den Menschen am Gerät.

**Wie es geschrieben wird:** Der Dienst läuft bewusst ohne root und ohne Zugriff auf `/home`. Er schreibt nur
einen Wunsch (`/var/lib/gatecontrol-agent/ssh.want`, JSON). Der Root-Helfer `gatecontrol-agent-ssh.service`
(gestartet von `gatecontrol-agent-ssh.path`, ohne Netz) liest ihn nie als Shell-Code, prüft alles erneut (nur
`ssh-ed25519`, höchstens zwei Schlüssel, Absender im VPN, Konto auf der Freigabeliste, nie root) und schreibt das
Ergebnis nach `ssh.status`. Ungültiges schaltet die Zeile aus. Protokoll: `journalctl -u gatecontrol-agent-ssh`.

## 4. Desktop freigeben

```
sudo gatecontrol-agent share desktop
  Desktop: wayvnc (wayland) · vnc 5900 nur im VPN  bereit
```

Erkannt werden: **KRdp** (KDE Plasma), **GNOME Remote Desktop**, **wayvnc** (Raspberry Pi OS mit labwc),
**xrdp** (eigene Sitzung, kein Spiegel) und **x11vnc**. Mit `--kind <art>` und `--port <port>` lässt sich die
Erkennung übersteuern. Den Desktop-Server selbst schaltest du in den Einstellungen des Desktops ein (unter Wayland
geht unbeaufsichtigter Zugriff nur über diese Server). Zugangsdaten des Desktop-Servers gibt die helfende Person
in der Sitzung ein; GateControl speichert sie nicht.

## 5. Codes und Bestätigung

* Standard ist **nur mit Code**: `sudo gatecontrol-agent code` zeigt den Code (9 Ziffern, 10 Minuten, einmal).
  Nach jeder Sitzung und nach Ablauf holt der Agent selbst einen neuen.
* `sudo gatecontrol-agent share open` erlaubt „Ohne Code für Berechtigte“ (wenn der Admin es nicht sperrt),
  `share code` schaltet zurück.
* **Bestätigung am Gerät (Standard `ask`):** Der Code allein verbindet nicht. Jede Anfrage wartet 30 Sekunden auf
  dich: `sudo gatecontrol-agent requests` zeigt sie (auch `status` und das Journal),
  `sudo gatecontrol-agent allow <id>` erlaubt (`--view` nur ansehen), `sudo gatecontrol-agent deny <id>` lehnt ab.
* **Nur für Geräte ohne Bildschirm, an denen niemand sitzt:** `sudo gatecontrol-agent confirm code` – dann genügt der
  Code, wer ihn hat, verbindet sich ohne Rückfrage (die CLI warnt). Zurück mit `sudo gatecontrol-agent confirm ask`.

## 6. Zustand

```
sudo gatecontrol-agent status
  gatecontrol-agent 1.0.0 · läuft seit 12 Tagen · pi-garten
  VPN ............... verbunden · 10.8.0.41 · Handshake vor 38 s
  Server ............ erreichbar · Fernzugriff · Gerät 100007
  Freigaben
    SSH ............. an · als pi · GateControl-Schlüssel SHA256:Xk3v…q9A eingetragen · nur von 10.8.0.1 · tmux 3.3a · nur mit Code
    Desktop ......... an · wayvnc · vnc 5900 · nur mit Code
```

Der Dienst prüft VPN und Firewall alle 30 Sekunden und stellt sie von selbst wieder her. Fehlt das VPN, nennt die Zeile den Grund.

`status --json` für Skripte. Das Protokoll steht im Journal: `journalctl -u gatecontrol-agent` (ohne Token,
Schlüssel und Codes). Mehr Ausgabe: `GATECONTROL_AGENT_LOG=debug` in einer Drop-in-Datei des Dienstes.

## 7. Firewall

Der Agent legt eine eigene nftables-Tabelle `inet gatecontrol` an. Sie betrifft **nur** Pakete, die über `wg-gc`
hereinkommen, und nur die Ports 22, 3389, 5900 (und einen eigenen Desktop-Port):

* SSH (22) nur vom GateControl-Server (Hub-Adresse), solange SSH freigegeben ist.
* Der Desktop-Port nur während einer Sitzung, nur für genau eine Adresse, höchstens 8 Stunden.
* Alles andere auf diesen Ports aus dem VPN wird verworfen. LAN und andere Schnittstellen bleiben unberührt.

Läuft **ufw** oder **firewalld**, muss dort eingehend auf `wg-gc` erlaubt sein (`sudo ufw allow in on wg-gc`) –
deren Sperre gewinnt sonst.

## 8. Abmelden

`sudo gatecontrol-agent unenroll` meldet das Gerät beim Plugin ab, entfernt Schnittstelle, Firewall-Tabelle,
GateControls SSH-Zeilen aus allen freigegebenen Konten und alle Dateien (auch die Freigabeliste der Konten). Sperre das Gerät zusätzlich unter **Meine Geräte**, damit sein Token
ungültig wird.

## 9. Pakete, Paketquelle

Jeder Merge auf `main` (außer `ci`/`docs`/`test`/`style`/`chore`) erzeugt automatisch ein Release: neue Version,
Tag `vX.Y.Z`, alle Pakete (nfpm), `SHA256SUMS`, `PKGBUILD` für das AUR, dazu je Architektur eine Kopie ohne
Versionsnummer für die festen Links aus Abschnitt 1 (Ablauf: [RELEASE.md](RELEASE.md)).
Das Skript für die eine Zeile (Abschnitt 0) liegt im Server von GateControl. Es installiert ein festes Release, siehe
[RELEASE.md](RELEASE.md). Eine signierte apt-Paketquelle ist vorbereitet, aber noch nicht veröffentlicht. Für RPM gibt es keine
Paketquelle.

## 10. Fehler

| Meldung | Abhilfe |
|---|---|
| Code stimmt nicht / abgelaufen (`invalid_or_expired`) | neuen Code erzeugen |
| keine Freigabe erlaubt (`no_share_right`) | Admin: Recht „Eigene Geräte freigeben“ |
| Plugin fehlt (`http_404`) | Fernzugriff ≥ 1.6.0 installieren; der Agent hält bis dahin nur das VPN |
| Dienst antwortet nicht | `systemctl status gatecontrol-agent`, `journalctl -u gatecontrol-agent` |
| `status`: VPN „nicht verbunden · … DNS“ | Der Name des Servers lässt sich nicht auflösen. DNS am Rechner prüfen (`getent hosts <server>`); der Agent versucht es von selbst weiter |
| `status`: VPN „nicht verbunden · der Server antwortet nicht“ | UDP-Port des VPN offen? Firewall am Server und im eigenen Netz prüfen |
| WireGuard geht nicht (`wg_failed`) | Kernel-Modul `wireguard`; sonst `enroll --wg wg-quick` |
| SSH-Schlüssel nicht eingetragen (`account_not_allowed`) | `sudo gatecontrol-agent ssh allow <konto>` |
| `authorized_keys_failed` | `~/.ssh` oder `authorized_keys` ist ein Symlink oder gehört einem anderen Konto; `journalctl -u gatecontrol-agent-ssh` |
| Schlüssel bleibt „noch nicht eingetragen“ | `systemctl status gatecontrol-agent-ssh.path` (muss aktiv sein: `sudo systemctl enable --now gatecontrol-agent-ssh.path`) |

Exit-Codes der CLI: 0 ok, 1 Bedienfehler, 2 vom Server abgelehnt, 3 Netz, 4 nicht eingerichtet, 5 Dienst nicht erreichbar.

## 11. Claude Code

Läuft Claude Code auf diesem Rechner, kann es in GateControl nachsehen, wenn du es erlaubst. Schalte den Zugang in
GateControl unter **Einstellungen › MCP-Zugang** beim Rechner ein. Führe dann mit genau dem Konto, das du dort angibst, diesen Befehl aus:

```
claude mcp add --scope user gatecontrol -- gatecontrol-agent mcp
```

Danach Claude Code neu starten. `gatecontrol-agent mcp` startet Claude Code selbst, von Hand brauchst du es nicht.

- Ein Schlüssel steht nirgends. Der Dienst holt ihn für dieses Konto, behält ihn im Speicher und gibt ihn nicht an Claude Code.
- `root` und Konten von Diensten nimmt der Agent nicht an. Auch Konten aus einem Verzeichnis (LDAP, sssd) und von systemd-homed
  gehen noch nicht, nur lokale.
- Es geht nur über das VPN und nur mit dem richtigen Zertifikat deines GateControl.
- Der Dienst hat dafür einen eigenen Socket, `/run/gatecontrol-agent/claude.sock`. Jedes Konto darf ihn öffnen, wer es ist, sagt der
  Kernel. Der Socket für Codes und Freigaben bleibt bei root und der Gruppe `gatecontrol`.

Jedes Programm in deinem Konto kann diesen Weg mitbenutzen. Das gilt auch für einen Container, in den du `/run` oder den Socket
einbindest und der unter der Nummer deines Kontos läuft: Für den Agenten ist er dann du. Binde beides nur ein, wenn du das willst. Ausschalten und stoppen kannst du jederzeit in GateControl.
