# Changelog

Releases entstehen automatisch beim Merge auf `main` (`.github/workflows/release.yml`); der Abschnitt
`[Unreleased]` wird dabei zur Version. · Releases are made automatically on a merge to `main`; the
`[Unreleased]` section then becomes the version.

## [1.6.0] — 2027-01-01

* **Aktualisieren mit einem Befehl:** `sudo gatecontrol-agent update` holt die neueste Version, prüft ihre Signatur und installiert sie mit
  apt, pacman oder dnf. Anmeldung und Freigaben bleiben. Das Update läuft weiter, wenn die Verbindung abbricht, und kehrt zur vorigen
  Version zurück, wenn die neue nicht startet. `gatecontrol-agent update --check` sieht nur nach.
* **Aktualisieren aus GateControl:** Der Knopf unter **Fernzugriff › Geräte** stößt dasselbe Update an, auf Wunsch auch automatisch in der
  Nacht (neue Versionen nach 3 Tagen, nie während einer Sitzung). GateControl kann nur „sieh nach“ sagen, nicht, was installiert wird.
  Braucht das Plugin Fernzugriff mit diesem Knopf.
* Arch, CachyOS: Nach einem Update läuft sofort die neue Version. Bisher lief die alte weiter bis zum nächsten Start.
* Releases sind ab dieser Version signiert (GitHub-Attestierung, `docs/RELEASE.md`).
* · A button in GateControl does the same, at night if you like. `sudo gatecontrol-agent update` installs the newest version: signed, going on when the connection breaks off, and back to the version
  before when the new one does not start. Releases are signed from this version on.

## [1.5.1] — 2027-01-01

* **Claude Code verbindet sich auch dann, wenn GateControl auf demselben Rechner läuft.** Linux nahm dort die Adresse von GateControl als
  Absender, und GateControl lehnte ab. Der Agent kommt jetzt immer von der eigenen VPN-Adresse, auch nachdem sie sich geändert hat.
  · Claude Code connects also when GateControl runs on the same computer: the agent always comes from its own address in the VPN.

## [1.5.0] — 2026-12-31

* **Am Handy bestätigen statt abtippen.** Die Einrichtungsseite zeigt jetzt einen Code und einen QR-Code. Du bestätigst in GateControl, dort
  stehen Name, Konto und Desktop. Der Einrichtungscode geht weiterhin. Braucht ein GateControl mit „Rechner verbinden“; bei einem älteren
  bleibt alles, wie es war.
* **Einrichten ohne Bildschirm:** `sudo gatecontrol-agent setup <server>` zeigt Code und QR-Code in der Konsole.
* **Einrichtungsseite im Heimnetz**, nur auf Wunsch (Taste 2 oder `--lan`): mit PIN, für 30 Minuten, nie auf Rechnern mit öffentlicher
  Adresse. Ein Einrichtungscode lässt sich dort nicht eingeben, die Adresse von GateControl nicht ändern.
* Die Befehle geben keine Steuerzeichen mehr aus, die ein Server oder ein Name enthält. Das Paket enthält die Lizenztexte aller
  eingebauten Teile.
* Ein Name, den GateControl ablehnen würde, fällt schon im ersten Schritt auf.
* · Confirm with the phone instead of typing a code in, set-up in the console without a screen, and the set-up page in the home network
  on request, with a PIN. No command prints control characters of a server any more.

## [1.4.0] — 2026-12-31

* **Claude Code verbinden.** Claude Code auf diesem Rechner kann über den Agenten in GateControl nachsehen, wenn du es dort erlaubst
  (`gatecontrol-agent mcp`, Handbuch Abschnitt 11). Es braucht dafür keinen Schlüssel und kein root, und es geht nur über das VPN.
  Voraussetzung ist ein GateControl, das die Seite „Claude Code“ hat. · Claude Code on this computer can look things up in GateControl
  through the agent, once you allow it there.

## [1.3.1] — 2026-12-31

* Ein laufender SSH-Dienst gilt der Einrichtungsseite immer als genutzt und bleibt unberührt, auch wenn seine Unit-Datei gelöscht wurde.
* Der Dienst kann seine Einstellungen jederzeit lesen, auch während sie geschrieben werden. Bisher konnte er direkt nach der Anmeldung
  daran scheitern und startete erst nach einigen Sekunden neu; die Freigabe des Terminals kam dann verspätet.
* Der Vermerk „`openssh-server` ist gewollt“ nach einem Update steht einer gleichzeitig gestarteten Installation nicht mehr im Weg.
  Er kommt nach ein bis zwei Minuten: Rufe `autoremove` erst danach auf.
* · An SSH service that runs always counts as in use. The service can read its settings at every moment, also while they are written.
  Noting `openssh-server` as wanted after an update does not get in the way of another installation; it takes one or two minutes, run
  `autoremove` only afterwards.

## [1.3.0] — 2026-12-31

* **Einrichtungsseite im Browser.** Nach der Installation des Pakets verbindet der Menüeintrag „GateControl einrichten“ (oder
  `sudo gatecontrol-agent setup`) den Rechner in vier Schritten: Name und Konto wählen, Adresse und Code aus GateControl eingeben,
  zusehen, fertig. Fehlende Programme installiert sie selbst. Klappt etwas nicht, steht da, woran es liegt und was hilft.
* Die Seite öffnet sich nie von selbst, ist nur auf dem Rechner selbst erreichbar, nur für das Konto, das sie geöffnet hat, und
  schließt sich danach, spätestens nach 30 Minuten. Es kommt kein Dienst dazu.
* **Code und Zugangsschlüssel gehen nur noch an die eingegebene Adresse.** Bisher folgte der Agent einer Umleitung des Servers, auch zu
  einer anderen Adresse und ohne https, und schickte beides mit. GateControl selbst leitet diese Aufrufe nie um. Steht vor deinem
  GateControl eine Umleitung von einer alten Adresse, melde den Rechner mit der neuen an.
* `enroll` wartet nicht mehr bis zu zwei Minuten, wenn das System seine Netzwerkverbindung noch nicht als fertig meldet (etwa Arch mit
  zwei Netzwerkdiensten). Der Dienst startet sofort.
* **Das Paket installiert keinen SSH-Server mehr mit.** Bisher zogen Debian, Ubuntu und Fedora `openssh-server` als Empfehlung nach und
  schalteten ihn sofort ein, auch für Anmeldungen mit Passwort. Einrichtungsseite und `agent.sh` installieren ihn, wenn er gebraucht
  wird, nur mit Schlüsseln. Wer `share ssh` von Hand nutzt, installiert ihn vorher selbst. Ein vorhandener bleibt, wie er ist.
* **Ein vorhandener SSH-Server bleibt auch nach `autoremove`.** Frühere Versionen hatten `openssh-server` als Empfehlung mitgebracht; ohne
  sie würden `apt autoremove` und `dnf autoremove` ihn entfernen. Nach dem Update vermerkt der Agent ihn deshalb einmal als gewollt
  (`apt-mark manual`, `dnf mark user`). Er installiert und startet dabei nichts. Läuft gerade eine andere Installation, versucht er es
  später erneut (`journalctl -u gatecontrol-agent-keep-ssh`).
* `enroll` schreibt den Zugang zuletzt. Fällt dabei der Strom aus, bleibt keine halbe Anmeldung zurück.
* · Set-up page in the browser: menu entry “Set up GateControl” or `sudo gatecontrol-agent setup`; only on the computer itself,
  only for the account that opened it, closed afterwards. The code and the token go only to the address that was entered, redirects are
  not followed any more. `enroll` writes the token last. The package does not bring an SSH server any more; one that is there is noted
  as wanted once, so `autoremove` leaves it alone.

## [1.2.0] — 2026-12-29

* `enroll <server> --code-stdin` liest den Code von der Standardeingabe. So steht er nicht in der Prozessliste.
* `ssh account create` bricht nicht mehr ab, wenn es das Konto schon gibt. Es bleibt unverändert, `--sudo` gibt es dafür nicht.
* `share …` direkt nach `enroll` wartet, bis der Dienst gestartet ist, statt mit „antwortet nicht“ zu enden.
* `share code` geht nicht mehr verloren, wenn der Dienst oder das Plugin gerade nicht antwortet: Der Agent meldet es mit jedem
  Herzschlag, bis der Server es bestätigt. `share open` gilt nur, wenn es sofort ankommt; sonst sagt der Befehl, dass er zu wiederholen ist.
* Eine neue Anmeldung (`enroll`) beginnt streng: nur mit Code, Bestätigung am Gerät, nichts freigegeben, auch die
  Liste der freigegebenen Konten (`ssh allow`) ist leer, ebenso nach `unenroll`. Bisher blieben die
  Einstellungen und der Schlüssel der früheren Anmeldung bestehen, auch wenn das Gerät nun einer anderen Person gehört.
* GateControl erfährt jede Änderung des VPN innerhalb von Sekunden: Der Dienst vergleicht laufend, was er zuletzt gemeldet hat,
  mit dem, was ist, und meldet es erneut, bis es ankommt. Bisher stand ein verbundenes Gerät bis zu einer Minute als „VPN
  nicht verbunden“ da.
* Nach einem Neustart von GateControl meldet sich der Agent in Sekunden zurück, nicht erst nach bis zu einer Stunde.
* `status`, `code` und `requests` sagen einem normalen Konto „Dafür sind Administratorrechte nötig: sudo …“, statt den
  Dienst für tot zu erklären. Die Rechte am Socket bleiben, wie sie sind.
* Handbuch: Einrichten mit einer Zeile (`wget … /agent.sh | sh -s -- <code>`), ausgeliefert vom eigenen GateControl.
* · `enroll --code-stdin`, `ssh account create` accepts an existing account, `share` waits for the starting service, a missed
  `share code` is told until the server confirms it, and a new enrollment starts with nothing shared.

## [1.1.1] — 2026-12-29

* **Nach einem Neustart des Rechners kommt das VPN zuverlässig zurück.** Bisher richtete der Dienst den Tunnel genau einmal
  ein. War in dem Moment DNS, das Netz oder das Kernel-Modul noch nicht bereit, blieb er weg, bis jemand den Dienst neu
  startete. Jetzt versucht er es mit wachsender Pause weiter (höchstens 30 Sekunden).
* Er prüft den Tunnel und die Firewall-Tabelle danach alle 30 Sekunden und stellt sie wieder her: Schnittstelle gelöscht,
  `nft flush ruleset`, Server unter neuer Adresse (DynDNS).
* `status` und der Herzschlag sagen, wenn das VPN fehlt und warum (`vpn`: `connected`, `problem`, `lastHandshake`).
  Ältere Plugins ignorieren das Feld.
* Nach einer neuen Anmeldung bleibt keine alte VPN-Adresse auf der Schnittstelle.
* · The tunnel comes back after a restart of the computer (retries, watched every 30 seconds), status and heartbeat say
  when the VPN is missing.

## [1.1.0] — 2026-12-16

* **GateControl-Schlüssel im Fernzugriff:** Ein kleiner Root-Helfer (`gatecontrol-agent-ssh.path` →
  `gatecontrol-agent-ssh.service`, `gatecontrol-agent apply-ssh`, ohne Netz) schreibt GateControls Zeile in
  `authorized_keys`. Der Dienst (ohne root, ohne `/home`) schreibt nur einen Wunsch (`ssh.want`, JSON), der Helfer
  prüft ihn streng (nur `ssh-ed25519`, höchstens zwei Schlüssel, Absender im VPN, Konto auf der lokalen
  Freigabeliste, nie root, keine Symlinks, keine Dateien anderer Konten, atomar) und meldet das Ergebnis (`ssh.status`).
* Zwei Zeilen während eines Schlüsselwechsels (beide mit `gatecontrol-agent:<gerät>`), danach nur die neue – ohne
  Zutun am Rechner. Alle Zeilen des Agents bekommen `no-user-rc` (wie am Gateway).
* Schalter im Fernzugriff: Das Plugin kann SSH für ein Konto ein- und ausschalten, aber nur für Konten, die am
  Rechner freigegeben sind: `sudo gatecontrol-agent ssh allow|disallow <konto>`, `gatecontrol-agent ssh accounts`.
  `share ssh --as <konto>` gibt das Konto zugleich frei. Es zählt die letzte Änderung (hier oder im Fernzugriff).
* `sudo gatecontrol-agent ssh account create [<konto>] [--sudo]`: eigenes Wartungskonto ohne Passwort, ohne sudo
  (sudo nur mit `--sudo`).
* Herzschlag meldet zusätzlich `ssh.applied` (eingetragene Fingerprints), `ssh.helper`, `ssh.accounts`, `ssh.error`;
  `status` zeigt „GateControl-Schlüssel SHA256:… eingetragen · nur von <Hub>“. Unbekannte Felder vom Server werden
  ignoriert, ältere Plugins (ein Gerätschlüssel, `publicKey`) funktionieren wie bisher.
* `unenroll` entfernt GateControls Zeilen aus allen freigegebenen Konten.
* · Root helper for GateControl's SSH line (key rotation without touching the computer, switch in Remote access for
  locally released accounts, `ssh allow|disallow|accounts|account create`, `no-user-rc`).

## [1.0.0] — 2026-11-16

* Erster Stand: `enroll` mit dem Einrichtungscode, WireGuard über netlink (oder wg-quick) nur für das VPN-Netz,
  Anmeldung beim Plugin Fernzugriff (`host/register`, `platform: linux`), Herzschlag, Host-Schlüssel,
  Bestätigung jeder Anfrage am Gerät (Standard `confirm ask`: `allow`/`deny`; `confirm code` nur bewusst, mit Warnung),
  tmux-Erkennung, Desktop-Erkennung (KRdp, GNOME Remote Desktop, wayvnc, xrdp, x11vnc), Codes und Anfragen,
  nftables je Sitzung, systemd-Dienst mit Härtung, Pakete `.deb`, `.pkg.tar.zst`, `.rpm` (nebenbei).
* Automatische Releases: jeder Merge auf `main` (außer ci/docs/test/style/chore) hebt die Version in `VERSION`
  an, taggt `vX.Y.Z` und legt ein GitHub-Release mit allen Paketen, `SHA256SUMS` und `PKGBUILD` an – dazu je
  Architektur eine Kopie ohne Versionsnummer, die über
  `https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/<name>` immer die neueste
  Version liefert (`gatecontrol-agent_amd64.deb`, `_arm64.deb`, `_armhf.deb`, `_x86_64.pkg.tar.zst`,
  `_aarch64.pkg.tar.zst`, `_x86_64.rpm`, `_aarch64.rpm`). `gatecontrol-agent --version` und die Pakete tragen
  die Version aus `VERSION`. · Automatic releases with packages and fixed “latest” download links.
