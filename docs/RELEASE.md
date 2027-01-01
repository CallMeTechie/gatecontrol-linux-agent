# Releases

Releases entstehen **automatisch beim Merge auf `main`** (`.github/workflows/release.yml`). Versionen und Tags werden
nie von Hand gesetzt. · Releases are made automatically on a merge to `main`; versions and tags are never set by hand.

## Ablauf · Flow

1. **decide** – die erste Zeile des Merge-Commits (bei Squash-Merge der PR-Titel):
   `ci`, `docs`, `test`, `style`, `chore` → kein Release (die Änderung geht mit dem nächsten `fix`/`feat` raus);
   `chore(deps)` → Release; alles andere (`feat`, `fix`, …) → Release.
2. **test** – `go vet`, `go test -race`.
3. **release** (nur einer zur Zeit, `concurrency`):
   * Version aus der Datei `VERSION`: `0.0.0` → `1.0.0` (erster Release), `feat` → Minor, sonst Patch.
   * `VERSION` und `CHANGELOG.md` anpassen: ein handgeschriebener Abschnitt `## [Unreleased]` wird zur Version
     (`## [X.Y.Z] — Datum`), sonst entsteht ein Eintrag aus dem PR-Titel (`scripts/changelog-release`, getestet).
   * Commit `chore: bump version to X.Y.Z` (lokal), dann `make packages`, `scripts/release-assets.sh`
     und Prüfung von `gatecontrol-agent --version` und der Paketversion.
   * Erst danach: Push auf `main`, Tag `vX.Y.Z` (nur auf dem Commit, der auf `main` gelandet ist), GitHub-Release
     mit `generate_release_notes` und allen Dateien. Hat sich `main` inzwischen bewegt, wird neu aufgesetzt und
     aus dem getaggten Stand neu gebaut.
   * Nach dem Push **signiert** der Ablauf die Pakete mit einer GitHub-Attestierung (`gatecontrol-agent.sigstore.json`, siehe unten) und
     prüft sie so, wie es ein Rechner beim Update tut (`scripts/checksig`). Scheitert das, entsteht kein Release, und der nächste Merge
     bringt die nächste Version.
4. **apt-archive** – signiertes apt-Archiv aus den `.deb` als Artefakt (nicht veröffentlicht); nur mit dem Secret
   `APT_SIGNING_KEY` (dazu `APT_SIGNING_KEY_ID`, `APT_SIGNING_PASSPHRASE`), sonst übersprungen.

Keine Schleife, kein doppelter Bau: der Bump-Commit ist ein `chore` (→ kein Release), und Pushes mit `GITHUB_TOKEN`
(Commit und Tag) starten ohnehin keinen Workflow. Den früheren Auslöser „Tag `v*`“ gibt es nicht mehr.

## Version

Die einzige Quelle ist die Datei `VERSION`. Das Makefile liest sie
(`-X …/internal/version.Version=$(VERSION)` → `gatecontrol-agent --version`, User-Agent) und gibt sie an nfpm
(`version: ${VERSION}` in `nfpm.yaml`, Paketrelease `1`). Das `PKGBUILD` im Release bekommt `pkgver=X.Y.Z`.
Lokal: `make packages` baut mit der Version aus `VERSION`; `make packages VERSION=1.2.3` überschreibt sie.

## Dateien eines Releases · Release assets

| Datei | Inhalt |
|---|---|
| `gatecontrol-agent_X.Y.Z-1_{amd64,arm64,armhf}.deb` | Debian, Ubuntu, Raspberry Pi OS |
| `gatecontrol-agent-X.Y.Z-1-{x86_64,aarch64}.pkg.tar.zst` | CachyOS, Arch |
| `gatecontrol-agent-X.Y.Z-1.{x86_64,aarch64}.rpm` | Fedora, openSUSE (ohne Zusage) |
| `gatecontrol-agent_{amd64,arm64,armhf}.deb`, `gatecontrol-agent_{x86_64,aarch64}.pkg.tar.zst`, `gatecontrol-agent_{x86_64,aarch64}.rpm` | dieselben Pakete ohne Versionsnummer |
| `PKGBUILD`, `gatecontrol-agent.install` | für das AUR (baut aus dem Quell-Tarball des Tags) |
| `gatecontrol-agent.sigstore.json` | die Signatur aller Pakete; ohne sie installiert `gatecontrol-agent update` nichts |
| `SHA256SUMS` | Prüfsummen aller Dateien (`sha256sum -c --ignore-missing SHA256SUMS`) |
| `<datei>.sha256` | je Release-Datei (auch zu `SHA256SUMS`) eine Zeile `<hex>  <name>` im sha256sum-Format (`sha256sum -c <datei>.sha256`) |

Feste Links auf die neueste Version · fixed links to the newest version:

```
https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_amd64.deb
https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_arm64.deb
https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_armhf.deb
https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_x86_64.pkg.tar.zst
https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_aarch64.pkg.tar.zst
https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_x86_64.rpm
https://github.com/CallMeTechie/gatecontrol-linux-agent/releases/latest/download/gatecontrol-agent_aarch64.rpm
```

Diese Namen sind eine Zusage (README, Handbuch, Plugin Fernzugriff verweisen darauf) – nicht umbenennen.

## Signatur · Signature

Es gibt keinen Schlüssel, den jemand aufbewahren müsste. GitHub bestätigt gegenüber Sigstore, welcher Ablauf gerade läuft; Sigstore stellt
dafür ein Zertifikat für zehn Minuten aus, und die Signatur steht in einem öffentlichen Verzeichnis. `gatecontrol-agent update`
(`internal/update/sign`) verlangt alles davon:

| Gebunden an | Wert |
|---|---|
| Repository, auch über seine Nummer | `CallMeTechie/gatecontrol-linux-agent`, 1459684647, Besitzer 34693633 |
| Workflow-Datei und Stand | `.github/workflows/release.yml@refs/heads/main` |
| Auslöser | `push` |
| Maschine | von GitHub (`github-hosted`) |
| Datei | Name mit Version und SHA-256 |

Ein Workflow auf einem anderen Zweig oder in einem Pull Request bekommt ein Zertifikat mit seinem eigenen Stand und gilt nicht, ein Fork
auch nicht. Für `.deb`, `.pkg.tar.zst` und `.rpm` gilt dasselbe: eine Signatur für alle.

* **Vertrauenswurzel:** `internal/update/sign/trusted_root.json`, geholt mit `go run gen.go` im selben Ordner, steckt im Programm. Wechselt
  Sigstore seine Schlüssel, holt der Agent die neuen einmal über TUF (`tuf-repo-cdn.sigstore.dev`), eine Kette von Signaturen ab einer
  ebenfalls eingebauten Wurzel. Alte Signaturen bleiben gültig, weil ihr Zeitpunkt festgehalten ist.
* **Sigstore nicht erreichbar:** Zum Prüfen reicht die eingebaute Wurzel. Passt sie nicht mehr und ist Sigstore nicht erreichbar, wird
  nichts installiert. Ist Sigstore beim Release nicht erreichbar, gibt es kein Release.
* **Davor schützt sie nicht:** Wer etwas auf `main` bringt oder das GitHub-Konto übernimmt, kann eine gültig signierte Version
  veröffentlichen.
* **Umbenennen** von Repository, Besitzer, Zweig oder Workflow-Datei macht alle neuen Signaturen für installierte Agenten ungültig.

· The packages are signed with a GitHub attestation: no key to keep. The agent requires this repository (by number too), the workflow
file on `main`, a push, a machine of GitHub, and the file name with its version. Branches, pull requests and forks do not get such a
signature.

## Danach: das Skript für die eine Zeile · afterwards: the one-line script

GateControl liefert unter `/agent.sh` ein Skript aus, das **ein festes Release** mit fester Prüfsumme installiert. Neue Rechner
bekommen ein neues Release erst, wenn es im Repository `gatecontrol` angehoben ist: `node scripts/bump-linux-agent.js X.Y.Z`,
Pull Request mit `fix:`. · GateControl's `/agent.sh` installs one pinned release; raise the pin in `gatecontrol` after a release.

## Voraussetzung · Requirement

Der Release-Job pusht den Bump-Commit mit `GITHUB_TOKEN` direkt auf `main` (`permissions: contents: write`).
Ein Branch-Schutz oder Ruleset auf `main`, das Pull Requests oder Statusprüfungen verlangt, muss
`github-actions` das Umgehen erlauben – sonst scheitert der Schritt „Push version bump and tag“, und es
entsteht weder Tag noch Release.
