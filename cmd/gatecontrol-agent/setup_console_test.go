package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/setup"
)

func TestTerminalQR(t *testing.T) {
	rows := setup.QR("https://gate.example.com/login?returnTo=%2Frechner-verbinden")
	out := terminalQR(rows)
	if len(rows) < 21 || len(out) != (len(rows)+9)/2 {
		t.Fatal(len(rows), len(out))
	}
	for i, l := range out {
		l = strings.TrimSuffix(strings.TrimPrefix(l, "\x1b[38;5;16;48;5;231m"), "\x1b[0m")
		if utf8.RuneCountInString(l) != len(rows)+8 || !strings.HasPrefix(l, "    ") || !strings.HasSuffix(l, "    ") {
			t.Fatalf("%d: %q", i, l) // readers need four white modules all around
		}
	}
	if terminalQR(nil) != nil {
		t.Fatal("nothing to draw")
	}
}

func TestPairingInTheConsole(t *testing.T) {
	a, _, _ := testApp(t, "de", 0)
	p := &setup.Pairing{Code: "K7QM-4RXD", Link: "https://gate.example.com/x", QR: setup.QR("https://gate.example.com/x"), Name: "werkstatt", Account: "demo", Desktop: true}
	for _, c := range []struct {
		width  int
		colour bool
		qr     bool
	}{{120, true, true}, {60, true, true}, {30, true, false}, {120, false, false}} {
		var b bytes.Buffer
		(&console{a: a, out: &b, width: c.width, colour: c.colour}).pairing(p)
		s := b.String()
		if strings.Contains(s, "█") != c.qr || !strings.Contains(s, "K7QM-4RXD") || !strings.Contains(s, "Konto demo") || !strings.Contains(s, "Desktop freigegeben") || strings.Contains(s, "Taste") {
			t.Errorf("%+v\n%s", c, s)
		}
	}
}

func TestDefaultInterface(t *testing.T) {
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "proc/net"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "proc/net/route"), []byte("Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n"+
		"wlan0\t00000000\t0101A8C0\t0003\t0\t0\t600\t00000000\t0\t0\t0\neth0\t00000000\t0101A8C0\t0003\t0\t0\t100\t00000000\t0\t0\t0\neth0\t0001A8C0\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n"), 0o644)
	if got, err := defaultInterface(root); err != nil || got != "eth0" {
		t.Fatal(got, err)
	}
}

// Somebody in the network changed the choice on the page: the console, which nobody there can change, says what is asked for now.
func TestConsoleShowsWhatIsAsked(t *testing.T) {
	a, _, _ := testApp(t, "de", 0)
	var b bytes.Buffer
	c, was := &console{a: a, out: &b, width: 100}, &shown{steps: map[string]string{}}
	o := &setup.Order{Server: "https://gate.example.com"}
	say := func(p setup.Pairing) string {
		b.Reset()
		if err := c.show(&consoleState{State: setup.State{Phase: setup.PhaseWaiting, Pairing: &p}}, was, o); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	p := setup.Pairing{Code: "K7QM-4RXD", Name: "werkstatt", Account: "gcwartung"}
	say(p)
	if s := say(p); s != "" {
		t.Fatalf("twice: %s", s)
	}
	p.Code, p.Account, p.Desktop = "T3NW-8HPE", "demo", true
	if s := say(p); !strings.Contains(s, "Der alte gilt nicht mehr") || !strings.Contains(s, "T3NW-8HPE") || !strings.Contains(s, "Konto demo") || !strings.Contains(s, "Desktop freigegeben") {
		t.Fatal(s)
	}
}
