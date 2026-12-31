package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/api"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/setup"
)

const passwd = `root:x:0:0:root:/root:/bin/bash
toor:x:0:0:root too:/root:/bin/bash
daemon:x:1:1:daemon:/usr/sbin:/usr/sbin/nologin
sync:x:4:65534:sync:/bin:/bin/sync
gatecontrol:x:1500:1500::/var/lib/gatecontrol-agent:/bin/bash
postgres:x:110:117::/var/lib/postgresql:/bin/bash
demo:x:1000:1000:Demo:/home/demo:/bin/bash
kim:x:1001:1001:Kim:/home/kim:/usr/bin/zsh
ftp:x:1002:1002::/home/ftp:/usr/sbin/nologin
Bad Name:x:1003:1003::/home/x:/bin/sh
nobody:x:65534:65534:nobody:/nonexistent:/usr/sbin/nologin
kaputt
`

func names(l []setup.Account) string {
	var s []string
	for _, a := range l {
		n := a.Name + ":" + a.Kind
		if a.Admin {
			n += "+"
		}
		s = append(s, n)
	}
	return strings.Join(s, " ")
}

func TestAccountsFor(t *testing.T) {
	admin := func(n string) bool { return n == "demo" }
	for _, c := range []struct {
		uid         int
		extra, want string
	}{
		{1000, "", "demo:own+ gcwartung:new"},
		{1001, "", "kim:own gcwartung:new"},
		{0, "", "demo:other+ kim:other gcwartung:new"},
		{-1, "", "demo:other+ kim:other gcwartung:new"},
		{110, "", "demo:other+ kim:other gcwartung:new"},  // an account of the system
		{1500, "", "demo:other+ kim:other gcwartung:new"}, // the one of the service
		{1000, "gcwartung:x:1004:1004::/home/gcwartung:/bin/bash\n", "demo:own+ gcwartung:other"},
		{1000, "gcwartung:x:0:0::/root:/bin/bash\n", "demo:own+"}, // root under this name
		{1000, "gcwartung:x:200:200::/x:/bin/bash\n", "demo:own+"},
	} {
		if got := names(accountsFor(strings.NewReader(passwd+c.extra), c.uid, admin)); got != c.want {
			t.Errorf("%d: %s, want %s", c.uid, got, c.want)
		}
	}
}

func TestCallingUID(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, c := range []struct {
		env      map[string]string
		loginuid string
		want     int
	}{
		{map[string]string{"PKEXEC_UID": "1000", "SUDO_UID": "1001"}, "0", 1000},
		{map[string]string{"SUDO_UID": "1001"}, "0", 1001},
		{map[string]string{"SUDO_UID": "x"}, "1002\n", 1002},
		{nil, "0", 0},
		{nil, "4294967295", -1}, // nobody signed in
	} {
		if got := callingUID(env(c.env), []byte(c.loginuid)); got != c.want {
			t.Errorf("%v: %d", c, got)
		}
	}
	if callingUID(env(nil), nil) != -1 {
		t.Error("no such file")
	}
}

// The page never listens beyond this computer, has no rights and does not outlive its run.
func TestUnits(t *testing.T) {
	web := webUnit("/usr/bin/gatecontrol-agent", nil)
	for _, p := range []string{"DynamicUser=yes", "NoNewPrivileges=yes", "CapabilityBoundingSet=", "IPAddressDeny=any", "IPAddressAllow=127.0.0.0/8", "RestrictAddressFamilies=AF_INET", "RuntimeMaxSec=1800",
		"BindsTo=gatecontrol-agent-setup.service", "ProtectHome=yes", "ProtectSystem=strict"} {
		if !slices.Contains(web, "--property="+p) {
			t.Errorf("missing: %s", p)
		}
	}
	for name, unit := range map[string][]string{"web": web, "helper": helperUnit("/usr/bin/gatecontrol-agent", "de")} {
		if !slices.Contains(unit, "--property=LimitCORE=0") {
			t.Errorf("%s: a dump would hold secrets", name)
		}
	}
	lan := webUnit("/usr/bin/gatecontrol-agent", &setup.Listen{Addr: netip.MustParseAddrPort("192.168.1.40:8765"), Net: netip.MustParsePrefix("192.168.1.40/24"), Until: "15:02", Lang: "de"})
	if !slices.Contains(lan, "--property=IPAddressAllow=192.168.1.0/24") || slices.Contains(lan, "--property=IPAddressAllow=127.0.0.0/8") || !slices.Contains(lan, "--property=IPAddressDeny=any") {
		t.Errorf("%v", lan)
	}
	for _, a := range slices.Concat(web, lan, helperUnit("/usr/bin/gatecontrol-agent", "de")) {
		if strings.Contains(a, "Restart=") || strings.Contains(a, "WantedBy") || strings.Contains(a, "--uid=0") {
			t.Error(a)
		}
	}
}

func TestSetupNeedsRootAndSaysConnected(t *testing.T) {
	a, _, _ := testApp(t, "de", 1000)
	for _, c := range []string{"setup-helper"} {
		if code := a.exitCode(a.main(context.Background(), []string{c})); code != exitUsage {
			t.Errorf("%s: %d", c, code)
		}
	}
	a, o, _ := testApp(t, "de", 0)
	if code := a.exitCode(a.main(context.Background(), []string{"setup-web"})); code != exitUsage {
		t.Errorf("the web part as root: %d", code)
	}
	_ = a.store.SaveToken("x")
	if a.store.Enrolled() {
		t.Error("a token without the settings is no sign-in")
	}
	cfg := &config.Agent{Server: "https://gate.example.com", Name: "x"}
	cfg.Defaults()
	if err := a.store.SaveAgent(cfg); err != nil {
		t.Fatal(err)
	}
	if code := a.exitCode(a.main(context.Background(), []string{"setup"})); code != exitOK || !strings.Contains(o.String(), "schon verbunden") {
		t.Errorf("%d %s", code, o)
	}
	if strings.Contains(o.String(), "127.0.0.1") {
		t.Error("a page although it is connected")
	}
}

func TestProbeAndNetworkCode(t *testing.T) {
	ctx := context.Background()
	mux := http.NewServeMux()
	body, status := `{"ok":true}`, 200
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		if status == 302 {
			w.Header().Set("Location", "https://other.example.net/health")
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	s := httptest.NewTLSServer(mux)
	defer s.Close()
	if got := api.NetworkCode(api.Probe(ctx, s.URL)); got != "cert" {
		t.Errorf("an unknown certificate: %s", got)
	}
	old := http.DefaultTransport
	http.DefaultTransport = s.Client().Transport
	defer func() { http.DefaultTransport = old }()
	for _, c := range []struct {
		body   string
		status int
		ok     bool
	}{{`{"ok":true}`, 200, true}, {`{"ok":false}`, 503, true}, {`<html>`, 200, false}, {`{}`, 200, false}, {``, 302, false}} {
		body, status = c.body, c.status
		if err := api.Probe(ctx, s.URL); (err == nil) != c.ok || (err != nil && !errors.Is(err, api.ErrNoGateControl)) {
			t.Errorf("%v: %v", c, err)
		}
	}
	s.Close()
	if got := api.NetworkCode(api.Probe(ctx, s.URL)); got != "unreachable" {
		t.Errorf("nobody there: %s", got)
	}
}

func TestBrowserAddress(t *testing.T) {
	key := strings.Repeat("0a", 32)
	for _, c := range []struct {
		in   setupAnswer
		want string
	}{
		{setupAnswer{URL: "http://127.0.0.1:41234/#" + key}, "http://127.0.0.1:41234/#" + key},
		{setupAnswer{Connected: "https://gate.example.com"}, "https://gate.example.com/plugins/gatecontrol-remote"},
		{setupAnswer{Connected: "GateControl"}, "https://GateControl/plugins/gatecontrol-remote"},
		{setupAnswer{URL: "http://127.0.0.1:41234/#" + key + "x"}, ""},
		{setupAnswer{URL: "http://127.0.0.1/#" + key}, ""},
		{setupAnswer{URL: "http://127.0.0.1.example.net:1/#" + key}, ""},
		{setupAnswer{URL: "http://127.0.0.1:1@example.net/#" + key}, ""},
		{setupAnswer{URL: "file:///etc/passwd"}, ""},
		{setupAnswer{URL: "--help"}, ""},
		{setupAnswer{Connected: "javascript://x"}, ""},
		{setupAnswer{Connected: "https://gate.example.com/x"}, ""},
	} {
		if got, ok := browserAddress(c.in); ok != (c.want != "") || (ok && got != c.want) {
			t.Errorf("%+v: %q %v", c.in, got, ok)
		}
	}
}

func TestUnfinished(t *testing.T) {
	was := serviceWait
	serviceWait = 0
	defer func() { serviceWait = was }()
	a, _, _ := testApp(t, "de", 0)
	ctx := context.Background()
	if a.unfinished(ctx) {
		t.Error("nothing was begun")
	}
	cfg := &config.Agent{Server: "https://gate.example.com", Name: "x"}
	cfg.Defaults()
	_, _ = a.store.SaveAgent(cfg), a.store.SaveToken("x")
	p := &config.Pending{Server: "https://gate.example.com", Name: "x", Account: "demo"}
	if err := a.store.SavePending(p); err != nil {
		t.Fatal(err)
	}
	if !a.unfinished(ctx) {
		t.Error("cut off")
	}
	// done by hand: the page does not come back to it
	_ = a.main(ctx, []string{"share", "ssh", "off"})
	if a.unfinished(ctx) {
		t.Error("after share")
	}
	_ = a.store.SavePending(p)
	_ = a.main(ctx, []string{"enroll"})
	if a.unfinished(ctx) {
		t.Error("after enroll")
	}
	_ = a.store.SavePending(p)
	_ = a.store.RemoveAll()
	if a.unfinished(ctx) {
		t.Error("after unenroll")
	}
}

type downSys struct {
	hostSystem
	down  bool
	calls []string
}

func (d *downSys) ShuttingDown(context.Context) bool { return d.down }
func (d *downSys) Systemctl(_ context.Context, args ...string) error {
	d.calls = append(d.calls, strings.Join(args, " "))
	return nil
}

func TestNothingStartsIntoAShutdown(t *testing.T) {
	a, _, _ := testApp(t, "de", 0)
	d := &downSys{down: true}
	a.sys = d
	a.startService(context.Background(), "restart")
	if len(d.calls) != 1 || d.calls[0] != "enable gatecontrol-agent.service" { // with the next start of the computer
		t.Errorf("%v", d.calls)
	}
	if err := (&machine{app: *a}).ShareSSH(context.Background(), "demo", true); err == nil || !strings.Contains(err.Error(), "shuts down") {
		t.Errorf("it does not wait for a service that cannot come: %v", err)
	}
	d.down, d.calls = false, nil
	a.startService(context.Background(), "restart")
	if len(d.calls) != 2 || d.calls[1] != "restart --job-mode=ignore-dependencies gatecontrol-agent.service" {
		t.Errorf("%v", d.calls)
	}
}

func TestUnfinishedElsewhere(t *testing.T) {
	a, _, _ := testApp(t, "de", 0)
	cfg := &config.Agent{Server: "https://other.example.com", Name: "x"}
	cfg.Defaults()
	_, _ = a.store.SaveAgent(cfg), a.store.SaveToken("x")
	_ = a.store.SavePending(&config.Pending{Server: "https://gate.example.com", Name: "x", Account: "demo"})
	if a.unfinished(context.Background()) {
		t.Error("it was for another GateControl")
	}
	if p, _ := a.store.LoadPending(); p != nil {
		t.Error("and does not come back")
	}
}
