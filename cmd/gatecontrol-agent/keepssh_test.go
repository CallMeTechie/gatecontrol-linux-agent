package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/prepare"
)

func TestKeepSSHOnce(t *testing.T) {
	a, b, c, d := keepFirst, keepMost, keepAgain, keepEnd
	defer func() { keepFirst, keepMost, keepAgain, keepEnd = a, b, c, d }()
	keepFirst, keepMost, keepAgain, keepEnd = time.Millisecond, 2*time.Millisecond, time.Millisecond, 10*time.Second

	bad, auto := 5, true
	sys := &prepare.System{Root: t.TempDir(), LookPath: func(p string) (string, error) {
		if p == "dpkg-query" || p == "apt-mark" {
			return p, nil
		}
		return "", errors.New("missing")
	}, Run: func(_ context.Context, name string, args ...string) (string, error) {
		switch {
		case name == "dpkg-query":
			return "installed", nil
		case args[0] == "manual" && bad > 0:
			bad--
			return "E: something", errors.New("exit 100")
		case args[0] == "manual":
			auto = false
		case auto:
			return "openssh-server\n", nil
		}
		return "", nil
	}}
	app, _, logged := testApp(t, "de", 0)
	if err := app.keepSSH(context.Background(), sys); err != nil || auto {
		t.Fatal(err, auto)
	}
	if _, err := os.Stat(app.store.P.SSHKept()); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(logged.String(), "trying again"); n != 1 || !strings.Contains(logged.String(), "E: something") {
		t.Fatalf("%d times: %s", n, logged)
	}

	// it never works: no mark, so the next start of the computer tries again
	app, _, logged = testApp(t, "de", 0)
	bad, auto, keepEnd = 1<<30, true, 30*time.Millisecond
	if err := app.keepSSH(context.Background(), sys); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(app.store.P.SSHKept()); err == nil || !strings.Contains(logged.String(), "next start") {
		t.Fatal(err, logged)
	}
	app, _, _ = testApp(t, "de", 1000)
	if app.keepSSH(context.Background(), sys) == nil {
		t.Fatal("not root")
	}
}
