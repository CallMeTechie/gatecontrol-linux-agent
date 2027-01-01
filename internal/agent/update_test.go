package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/update"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/version"
)

func updating(t *testing.T) (*Agent, *fakeAPI) {
	t.Helper()
	was := version.Version
	version.Version = "1.7.0"
	t.Cleanup(func() { version.Version = was })
	a, f, _ := setup(t, config.ConfirmCode)
	a.Sys.Root = t.TempDir()
	unit := filepath.Join(a.Sys.Root, "usr/lib/systemd/system/gatecontrol-agent-update.path")
	if err := os.MkdirAll(filepath.Dir(unit), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unit, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a.Progress = func() (*update.Progress, error) { return nil, nil }
	a.Latest = func(context.Context) (string, error) { return "1.8.0", nil }
	return a, f
}

// order takes the flag away → what was asked for ("" nothing).
func order(t *testing.T, a *Agent) string {
	t.Helper()
	asked, auto, err := update.TakeOrder(a.Store.P.UpdateApply())
	switch {
	case err != nil:
		t.Fatal(err)
	case auto:
		return "auto"
	case asked:
		return "now"
	}
	return ""
}

func TestOrderOfFernzugriff(t *testing.T) {
	a, _ := updating(t)
	a.noteUpdate(nil)
	a.noteUpdate(&UpdateAnswer{})
	if order(t, a) != "" {
		t.Fatal("nobody asked")
	}
	a.noteUpdate(&UpdateAnswer{Ask: "u_1"})
	if order(t, a) != "now" {
		t.Fatal("not asked for")
	}
	a.noteUpdate(&UpdateAnswer{Ask: "u_1"}) // it stands in the answers for a while
	if order(t, a) != "" {
		t.Fatal("twice")
	}
	if st, _ := a.Store.LoadState(); st.UpdateAsk != "u_1" {
		t.Fatal("not remembered over a restart")
	}
	a.noteUpdate(&UpdateAnswer{Ask: "../../x y"})
	if order(t, a) != "" {
		t.Fatal("takes anything")
	}
	a.upd.run = &update.Progress{State: update.Running, At: time.Now()}
	a.noteUpdate(&UpdateAnswer{Ask: "u_2"})
	if order(t, a) != "" {
		t.Fatal("while one runs")
	}
	a.upd.run.At = time.Now().Add(-time.Hour)
	if r := a.body(false).Update.Run; r.State != update.Failed || r.Code == "" {
		t.Fatal("one that never ends", r)
	}
	a.noteUpdate(&UpdateAnswer{Ask: "u_3"})
	if order(t, a) != "now" {
		t.Fatal("one that was lost blocks every other")
	}
	// switched off by the person at the computer
	if err := os.WriteFile(a.Store.P.UpdateOff(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a.noteUpdate(&UpdateAnswer{Ask: "u_5"})
	if u := a.body(false).Update; order(t, a) != "" || u.Can || !u.Off {
		t.Fatal("switched off, and it asks", u)
	}
	_ = os.Remove(a.Store.P.UpdateOff())
	// without the root part, or with a build of somebody's own, there is no button
	version.Version = "0.0.0-dev"
	a.noteUpdate(&UpdateAnswer{Ask: "u_4"})
	if order(t, a) != "" || a.body(false).Update.Can {
		t.Fatal("a build of somebody's own")
	}
}

func TestLooksAndReports(t *testing.T) {
	a, _ := updating(t)
	ctx := context.Background()
	now := time.Date(2027, 1, 4, 12, 0, 0, 0, time.Local)
	a.Now = func() time.Time { return now }
	a.upd.nextLook = now.Add(time.Hour)
	a.updateStep(ctx)
	if a.body(false).Update.Latest != "" {
		t.Fatal("looked already")
	}
	a.noteUpdate(&UpdateAnswer{Look: "l_1"})
	a.updateStep(ctx)
	if u := a.body(false).Update; u.Latest != "1.8.0" || u.Look != "l_1" || u.Looked == "" || order(t, a) != "" {
		t.Fatalf("%+v", u)
	}
	a.Latest = func(context.Context) (string, error) { return "", errors.New("offline") }
	now = now.Add(lookEvery)
	a.updateStep(ctx)
	if a.body(false).Update.Latest != "1.8.0" || !a.upd.nextLook.Equal(now.Add(lookAgain)) {
		t.Fatal("a failure forgets what was known")
	}
	// news of the root part go at once
	for len(a.beat) > 0 {
		<-a.beat
	}
	a.updateStep(ctx)
	if len(a.beat) != 0 {
		t.Fatal("nothing new")
	}
	a.Progress = func() (*update.Progress, error) {
		return &update.Progress{V: 1, Run: "r", State: update.Running, Step: update.StepInstall, At: now}, nil
	}
	a.updateStep(ctx)
	if len(a.beat) != 1 || a.body(false).Update.Run.Step != update.StepInstall {
		t.Fatal("not told")
	}
}

func TestAtNight(t *testing.T) {
	a, _ := updating(t)
	at := func(day, h, m int) time.Time { return time.Date(2027, 1, day, h, m, 0, 0, time.Local) }
	try := func(now time.Time) string {
		a.Now = func() time.Time { return now }
		a.upd.nextLook = now.Add(time.Hour)
		a.updateStep(context.Background())
		return order(t, a)
	}
	a.upd.latest = "1.8.0"
	if try(at(4, 4, 59)) != "" {
		t.Fatal("it is switched off")
	}
	a.noteUpdate(&UpdateAnswer{Auto: true})
	for _, x := range []time.Time{at(4, 2, 59), at(4, 5, 0), at(4, 12, 0)} {
		if try(x) != "" {
			t.Error("at", x)
		}
	}
	a.noteUpdate(&UpdateAnswer{Auto: true, Busy: true})
	if try(at(4, 4, 55)) != "" {
		t.Error("somebody is connected")
	}
	a.noteUpdate(&UpdateAnswer{Auto: true})
	if try(at(4, 4, 56)) != "auto" {
		t.Error("not at night")
	}
	if try(at(4, 4, 57)) != "" {
		t.Error("twice in one night")
	}
	if try(at(5, 4, 56)) != "auto" {
		t.Error("not in the next night")
	}
	a.upd.latest = "1.7.0"
	if try(at(6, 4, 56)) != "" {
		t.Error("nothing is newer")
	}
}
