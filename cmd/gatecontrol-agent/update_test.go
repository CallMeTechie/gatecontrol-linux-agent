package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/update"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/version"
)

// unit plays gatecontrol-agent-update.service: one report after the other.
type unit struct {
	reports []*update.Progress
	next    []*update.Progress // of the unit that is started
	on      bool
	started int
	listens int
	latest  string
	err     error
}

func (u *unit) sys() *updating {
	return &updating{
		latest: func(context.Context) (string, error) { return u.latest, u.err },
		start: func(context.Context) error {
			u.started++
			u.on = true
			if u.next != nil {
				u.reports = u.next
			}
			return nil
		},
		active: func(context.Context) bool { return u.on },
		listen: func(context.Context) error { u.listens++; return nil },
		read: func() (*update.Progress, error) {
			if !u.on || len(u.reports) == 0 {
				return &update.Progress{V: 1, Run: "old", State: update.Done, From: "1.6.0", To: "1.7.0"}, nil
			}
			p := u.reports[0]
			if len(u.reports) > 1 {
				u.reports = u.reports[1:]
			} else {
				u.on = false
			}
			return p, nil
		},
		tick: time.Millisecond, patience: 50 * time.Millisecond,
	}
}

func step(s, state, code string) *update.Progress {
	return &update.Progress{V: 1, Run: "new", Step: s, State: state, Code: code, From: "1.7.0", To: "1.8.0"}
}

func runUpdate(t *testing.T, u *unit, lang string, uid int, args ...string) (string, int) {
	t.Helper()
	var out bytes.Buffer
	a := &app{out: &out, errw: &out, lang: lang, uid: uid}
	code := a.exitCode(a.update(context.Background(), args, u.sys()))
	return out.String(), code
}

func TestUpdateCommand(t *testing.T) {
	u := &unit{reports: []*update.Progress{{V: 1, Run: "new", Step: update.StepLook, State: update.Running, From: "1.7.0"}, step(update.StepLoad, update.Running, ""), step(update.StepInstall, update.Running, ""),
		step(update.StepInstall, update.Running, ""), step(update.StepStart, update.Running, ""), step(update.StepStart, update.Done, "")}}
	out, code := runUpdate(t, u, "de", 0)
	want := `Installiert: 1.7.0
Neu:         1.8.0
==> Lade 1.8.0 von github.com und prüfe die Signatur
==> Installiere 1.8.0. Das läuft auch weiter, wenn die Verbindung abbricht.
==> Warte, bis der Agent wieder läuft
Fertig: 1.7.0 → 1.8.0. Anmeldung und Freigaben sind wie vorher.
`
	if out != want || code != 0 || u.started != 1 {
		t.Errorf("%d %d\n%s", code, u.started, out)
	}
	// one that is running already is watched, not started again
	u = &unit{on: true, reports: []*update.Progress{step(update.StepStart, update.Done, "")}}
	if out, code := runUpdate(t, u, "de", 0); u.started != 0 || code != 0 || !strings.HasPrefix(out, "Ein Update läuft schon.") {
		t.Error(code, out)
	}
	// that one was asked for by GateControl and found nothing it may install: root gets its own
	u = &unit{on: true, reports: []*update.Progress{{V: 1, Run: "night", State: update.Nothing, From: "1.7.0"}}}
	u.next = []*update.Progress{step(update.StepStart, update.Done, "")}
	if out, code := runUpdate(t, u, "de", 0); u.started != 1 || code != 0 || !strings.Contains(out, "Fertig") {
		t.Error(code, out)
	}
	u = &unit{}
	if _, code := runUpdate(t, u, "de", 1000); code != exitUsage || u.started != 0 {
		t.Error("goes without root")
	}
	if _, code := runUpdate(t, u, "de", 0, "https://example.org/x.deb"); code != exitUsage || u.started != 0 {
		t.Error("takes an address")
	}
}

func TestUpdateSaysWhy(t *testing.T) {
	back := step(update.StepBack, update.Failed, update.ErrStart)
	back.Back = true
	u := &unit{reports: []*update.Progress{step(update.StepBack, update.Running, ""), back}}
	out, code := runUpdate(t, u, "de", 0)
	if code != exitRejected || !strings.HasSuffix(out, "Nicht aktualisiert: 1.8.0 ist nicht gestartet. Grund: sudo journalctl -u gatecontrol-agent-update. 1.7.0 läuft wieder.\n") {
		t.Error(code, out)
	}
	full := step(update.StepLook, update.Failed, update.ErrSpace)
	full.Path, full.FreeMB, full.NeedMB = "/var", 12, 100
	out, _ = runUpdate(t, &unit{reports: []*update.Progress{full}}, "de", 0)
	if !strings.HasSuffix(out, "Nicht aktualisiert: Unter /var sind nur 12 MB frei, nötig sind 100 MB. Geändert wurde nichts, 1.7.0 bleibt.\n") {
		t.Error(out)
	}
	// every reason has words in both languages
	strange, _ := runUpdate(t, &unit{reports: []*update.Progress{step("", update.Failed, "?")}}, "en", 0)
	for _, c := range []string{update.ErrOffline, update.ErrRelease, update.ErrSignature, update.ErrNoWayBack, update.ErrSpace, update.ErrReadOnly, update.ErrNotPackaged, update.ErrNotRelease,
		update.ErrBusy, update.ErrInterrupted, update.ErrInstall, update.ErrStart, update.ErrLink, update.ErrBack, update.ErrTooOften, update.ErrOff, update.ErrStopped} {
		out, code := runUpdate(t, &unit{reports: []*update.Progress{step("", update.Failed, c)}}, "en", 0)
		if out == strange || code == 0 {
			t.Error(c, out)
		}
	}
	// a unit that dies, or never begins
	u = &unit{reports: []*update.Progress{step(update.StepInstall, update.Running, "")}}
	if out, code := runUpdate(t, u, "de", 0); code != exitDaemon || !strings.Contains(out, "abgebrochen") {
		t.Error(code, out)
	}
	if out, code := runUpdate(t, &unit{}, "de", 0); code != exitDaemon || !strings.Contains(out, "abgebrochen") {
		t.Error(code, out)
	}
}

func TestUpdateRemote(t *testing.T) {
	var out bytes.Buffer
	a := &app{out: &out, errw: &out, lang: "de", uid: 0, store: config.Store{P: config.Paths{Etc: t.TempDir()}}}
	u := &unit{}
	do := func(uid int, args ...string) int {
		a.uid = uid
		return a.exitCode(a.update(context.Background(), args, u.sys()))
	}
	is := func() bool { _, err := os.Stat(a.store.P.UpdateOff()); return err == nil }
	if do(1000, "--remote", "off") == 0 || is() {
		t.Error("goes without root")
	}
	if do(0, "--remote", "off") != 0 || !is() || do(0, "--remote", "on") != 0 || is() || u.listens != 1 || do(0, "--remote", "on") != 0 {
		t.Error(out.String())
	}
	if do(0, "--remote", "maybe") != exitUsage || do(0, "--remote", "off", "--check") != exitUsage {
		t.Error("takes anything")
	}
}

func TestUpdateCheck(t *testing.T) {
	was := version.Version
	t.Cleanup(func() { version.Version = was })
	version.Version = "1.7.0"
	u := &unit{latest: "1.8.0"}
	if out, code := runUpdate(t, u, "de", 1000, "--check"); code != 0 || u.started != 0 || out != "Installiert: 1.7.0\nNeu:         1.8.0\nInstallieren: sudo gatecontrol-agent update\n" {
		t.Error(code, out)
	}
	if out, code := runUpdate(t, &unit{latest: "1.7.0"}, "de", 1000, "--check"); code != 0 || out != "Installiert: 1.7.0\nEs gibt nichts Neues.\n" {
		t.Error(code, out)
	}
	if out, code := runUpdate(t, &unit{err: &update.Error{Code: update.ErrOffline, Err: errors.New("x")}}, "de", 1000, "--check"); code != exitNetwork || !strings.Contains(out, "nicht erreichbar") {
		t.Error(code, out)
	}
}
