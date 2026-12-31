package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/agent"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/api"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/ctl"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/sshhelper"
)

func testApp(t *testing.T, lang string, uid int) (*app, *bytes.Buffer, *bytes.Buffer) {
	d := t.TempDir()
	var o, e bytes.Buffer
	return &app{out: &o, errw: &e, store: config.Store{P: config.Paths{Etc: d, State: d, Run: d}}, lang: lang, uid: uid, sys: hostSystem{}}, &o, &e
}

func TestNormalizeCode(t *testing.T) {
	for in, want := range map[string]string{"7f3a 91c2 0b5d e448": "7F3A-91C2-0B5D-E448", "7F3A-91C2-0B5D-E448": "7F3A-91C2-0B5D-E448", "7f3a91c20b5de448": "7F3A-91C2-0B5D-E448"} {
		if got, ok := normalizeCode(in); !ok || got != want {
			t.Errorf("%q → %q", in, got)
		}
	}
	if _, ok := normalizeCode("7F3A-91C2"); ok {
		t.Error("short code accepted")
	}
}

func TestLang(t *testing.T) {
	env := map[string]string{"LANG": "de_DE.UTF-8"}
	if langOf(func(k string) string { return env[k] }) != "de" {
		t.Fatal("de")
	}
	env = map[string]string{"LC_ALL": "C", "LANG": "de_DE.UTF-8"}
	if langOf(func(k string) string { return env[k] }) != "en" {
		t.Fatal("LC_ALL wins")
	}
}

func TestNeedsRootAndUsage(t *testing.T) {
	a, _, _ := testApp(t, "de", 1000)
	if code := a.exitCode(a.main(context.Background(), []string{"share", "open"})); code != exitUsage {
		t.Fatalf("exit %d", code)
	}
	if code := a.exitCode(a.main(context.Background(), []string{"enroll", "https://g.example", "7F3A-91C2-0B5D-E448"})); code != exitUsage {
		t.Fatalf("exit %d", code)
	}
	if code := a.exitCode(a.main(context.Background(), []string{"bogus"})); code != exitUsage {
		t.Fatalf("exit %d", code)
	}
}

func TestStatusWithoutDaemon(t *testing.T) {
	a, _, e := testApp(t, "en", 1000)
	if code := a.exitCode(a.main(context.Background(), []string{"status"})); code != exitNotEnrolled {
		t.Fatalf("exit %d (%s)", code, e.String())
	}
	_ = a.store.SaveToken("x")
	if code := a.exitCode(a.main(context.Background(), []string{"status"})); code != exitDaemon {
		t.Fatalf("exit %d", code)
	}
}

func TestExplain(t *testing.T) {
	a, _, _ := testApp(t, "de", 0)
	err := a.explain(&api.Error{Status: 403, Code: "no_share_right"})
	var x *exitError
	if !errors.As(err, &x) || x.code != exitRejected || !strings.Contains(x.msg, "freigeben") {
		t.Fatalf("%v", err)
	}
}

func TestRenderStatus(t *testing.T) {
	a, o, _ := testApp(t, "de", 0)
	now := time.Now()
	s := agent.Status{Version: "1.0.0", Since: now.Add(-12 * 24 * time.Hour), Name: "pi-garten", DeviceID: 100007, Registered: true, ShareMode: "code", Confirm: "code",
		VPN: agent.VPNStatus{Up: true, Address: "10.8.0.41", LastHandshake: now.Add(-38 * time.Second)},
		SSH: agent.SSHInfo{Offered: true, User: "pi"}, Desktop: agent.DesktopInfo{Offered: true, Kind: "wayvnc", Protocol: "vnc", Port: 5900, Ready: true},
		Code: &agent.Code{Code: "228-610-975", ExpiresAt: now.Add(9*time.Minute + 30*time.Second)}}
	s.SSH.Tmux.Available, s.SSH.Tmux.Version = true, "3.3a"
	a.renderStatus(s, now)
	out := o.String()
	for _, want := range []string{"läuft seit 12 Tagen", "verbunden · 10.8.0.41 · Handshake vor 38 s", "als pi · tmux 3.3a · nur mit Code", "wayvnc · vnc 5900", "228 610 975", "noch 9 Min., einmalig"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

type fakeSys struct {
	hostSystem
	created []string
}

func (f *fakeSys) CreateAccount(_ context.Context, name string, sudo bool) error {
	f.created = append(f.created, name+map[bool]string{true: "+sudo", false: ""}[sudo])
	return nil
}

func TestSSHAccountsCommands(t *testing.T) {
	a, o, _ := testApp(t, "de", 1000)
	ctx := context.Background()
	if code := a.exitCode(a.main(ctx, []string{"ssh", "allow", "wartung"})); code != exitUsage {
		t.Fatalf("allow without root: exit %d", code)
	}
	a.uid = 0
	for _, args := range [][]string{{"ssh", "allow", "root"}, {"ssh", "allow", "gatecontrol"}, {"ssh", "allow", "../x"}, {"ssh"}, {"ssh", "bogus"},
		{"ssh", "account", "create", "root"}, {"ssh", "account", "create", "Bad Name"}, {"ssh", "account", "create", "gatecontrol"}} {
		if code := a.exitCode(a.main(ctx, args)); code != exitUsage {
			t.Errorf("%v: exit %d", args, code)
		}
	}
	if code := a.exitCode(a.main(ctx, []string{"ssh", "accounts"})); code != exitOK || !strings.Contains(o.String(), "Kein Konto freigegeben") {
		t.Fatalf("exit %d %s", code, o.String())
	}
	fs := &fakeSys{}
	a.sys = fs
	if code := a.exitCode(a.main(ctx, []string{"ssh", "account", "create", "gcwart", "--sudo"})); code != exitOK || len(fs.created) != 1 || fs.created[0] != "gcwart+sudo" {
		t.Fatalf("exit %d %v", code, fs.created)
	}
	if code := a.exitCode(a.main(ctx, []string{"ssh", "account", "create"})); code != exitOK || fs.created[1] != "gcwartung" {
		t.Fatalf("exit %d %v", code, fs.created)
	}
	if !strings.Contains(o.String(), "ohne Passwort, ohne sudo") || !strings.Contains(o.String(), "sudo gatecontrol-agent ssh allow gcwartung") {
		t.Fatal(o.String())
	}
}

func TestRenderStatusApplied(t *testing.T) {
	a, o, _ := testApp(t, "de", 0)
	now := time.Now()
	s := agent.Status{Version: "1.1.0", Since: now, Name: "werkstatt", ShareMode: "code", Confirm: "ask",
		SSH: agent.SSHInfo{Offered: true, User: "wartung", Helper: true, KeyMode: "core", From: "10.8.0.1",
			Applied: []string{"SHA256:Xk3vAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAq9A"}}}
	a.renderStatus(s, now)
	if !strings.Contains(o.String(), "als wartung · GateControl-Schlüssel SHA256:Xk3v…q9A eingetragen · nur von 10.8.0.1") {
		t.Fatal(o.String())
	}
	o.Reset()
	s.SSH.Applied, s.SSH.Error = nil, "account_not_allowed"
	a.renderStatus(s, now)
	if !strings.Contains(o.String(), "nicht freigegeben") {
		t.Fatal(o.String())
	}
}

// The code comes from standard input: the server gets it, the arguments do not have it.
func TestEnrollCodeStdin(t *testing.T) {
	a, _, e := testApp(t, "en", 0)
	a.in = strings.NewReader("7f3a 91c2\n")
	if code := a.exitCode(a.main(context.Background(), []string{"enroll", "https://g.example", "--code-stdin"})); code != exitUsage || !strings.Contains(e.String(), "The code looks like") {
		t.Fatalf("exit %d %s", code, e.String())
	}
	for _, args := range [][]string{{"enroll", "https://g.example"}, {"enroll", "https://g.example", "7F3A-91C2-0B5D-E448", "--code-stdin", "x"}} {
		if code := a.exitCode(a.main(context.Background(), args)); code != exitUsage {
			t.Errorf("%v: exit %d", args, code)
		}
	}
	a, _, e = testApp(t, "en", 0)
	a.in = strings.NewReader("7F3A-91C2-0B5D-E448\n")
	// a complete code goes on to the server (nobody there)
	if code := a.exitCode(a.main(context.Background(), []string{"enroll", "https://127.0.0.1:1", "--code-stdin"})); code != exitNetwork {
		t.Fatalf("exit %d %s", code, e.String())
	}
	if !strings.Contains(a.usage(), "--code-stdin") {
		t.Fatal("agent.sh of GateControl looks for --code-stdin in the help")
	}
}

func TestAccountCreateExisting(t *testing.T) {
	a, o, e := testApp(t, "de", 0)
	fs := &fakeSys{}
	a.sys = fs
	ctx := context.Background()
	// "daemon" exists on every Linux: untouched, no sudo afterwards
	if code := a.exitCode(a.main(ctx, []string{"ssh", "account", "create", "daemon"})); code != exitOK || !strings.Contains(o.String(), "bleibt unverändert") {
		t.Fatalf("exit %d %s%s", code, o.String(), e.String())
	}
	if code := a.exitCode(a.main(ctx, []string{"ssh", "account", "create", "daemon", "--sudo"})); code != exitUsage || len(fs.created) != 0 {
		t.Fatalf("exit %d %v", code, fs.created)
	}
}

func TestShareWaitsForTheService(t *testing.T) {
	a, _, _ := testApp(t, "en", 0)
	w, r := serviceWait, serviceRetry
	defer func() { serviceWait, serviceRetry = w, r }()
	serviceWait, serviceRetry = 60*time.Millisecond, 10*time.Millisecond
	t0 := time.Now()
	if code := a.exitCode(a.callStarting(context.Background(), "reload", nil, nil)); code != exitDaemon || time.Since(t0) < 50*time.Millisecond {
		t.Fatalf("exit %d after %s", code, time.Since(t0))
	}
}

// An ordinary account may not open the socket: that is not „the service does not answer“.
func TestForbiddenIsNotUnreachable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root opens every socket (internal/ctl tests the error itself)")
	}
	a, _, e := testApp(t, "de", 1000)
	dir := filepath.Join(t.TempDir(), "run")
	if err := os.Mkdir(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	_ = a.store.SaveToken("x")
	a.store.P.Run = dir
	for _, cmd := range []string{"status", "code", "requests"} {
		e.Reset()
		if code := a.exitCode(a.main(context.Background(), []string{cmd})); code != exitUsage || !strings.Contains(e.String(), "sudo gatecontrol-agent "+cmd) {
			t.Fatalf("%s: exit %d %s", cmd, code, e.String())
		}
	}
}

// enrollServer answers one enrollment like GateControl.
func enrollServer(t *testing.T) string {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/client/enroll" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		key := base64.StdEncoding.EncodeToString(make([]byte, 32))
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "token": "gc_example", "peerId": 7, "peerName": "x", "hash": "1", "vpn": map[string]string{"subnet": "10.8.0.0/24", "gateway": "10.8.0.1"},
			"config": "[Interface]\nPrivateKey = " + key + "\nAddress = 10.8.0.41/32\n[Peer]\nPublicKey = " + key + "\nEndpoint = 192.0.2.1:51820\nAllowedIPs = 0.0.0.0/0\n"})
	}))
	t.Cleanup(srv.Close)
	old := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = old })
	return srv.URL
}

func (f *fakeSys) Systemctl(context.Context, ...string) error { return nil }

// A new enrollment is a new device, perhaps of another person: „no code“, „the code is enough“ and the shares of the earlier
// one do not live on.
func TestEnrollStartsStrict(t *testing.T) {
	a, _, e := testApp(t, "en", 0)
	a.sys = &fakeSys{}
	url := enrollServer(t)
	old := &config.Agent{Server: url, Name: "alt", ShareMode: "open", ShareSeq: 5, Confirm: config.ConfirmCode, SSH: config.SSHShare{Enabled: true, User: "daemon", Tmux: true}, Desktop: config.DesktopShare{Enabled: true}}
	old.Defaults()
	if err := a.store.SaveAgent(old); err != nil {
		t.Fatal(err)
	}
	if err := sshhelper.SaveAccounts(a.store.P.SSHAccounts(), []string{"daemon", "kim"}, -1); err != nil {
		t.Fatal(err)
	}
	a.in = strings.NewReader("7F3A-91C2-0B5D-E448\n")
	if code := a.exitCode(a.main(context.Background(), []string{"enroll", url, "--code-stdin"})); code != exitOK {
		t.Fatalf("exit %d %s", code, e.String())
	}
	cfg, err := a.store.LoadAgent()
	if err != nil {
		t.Fatal(err)
	}
	st, _ := a.store.LoadState()
	// the accounts released for the switch in Fernzugriff were released for the earlier owner
	if list, err := sshhelper.LoadAccounts(a.store.P.SSHAccounts()); err != nil || len(list) != 0 {
		t.Fatalf("%v %v", list, err)
	}
	if cfg.ShareMode != "code" || cfg.Confirm != config.ConfirmAsk || cfg.SSH.Enabled || cfg.Desktop.Enabled || cfg.ShareSeq != st.ShareSeq {
		t.Fatalf("%+v %+v", cfg, st)
	}
}

// Signing off takes the released accounts back too.
func TestUnenrollForgetsAccounts(t *testing.T) {
	a, _, _ := testApp(t, "en", 0)
	a.sys = &fakeSys{}
	cfg := &config.Agent{Server: "https://g.example", Name: "x", Interface: "gc-notthere"}
	cfg.Defaults()
	if err := a.store.SaveAgent(cfg); err != nil {
		t.Fatal(err)
	}
	if err := sshhelper.SaveAccounts(a.store.P.SSHAccounts(), []string{"kim"}, -1); err != nil {
		t.Fatal(err)
	}
	if err := a.store.RemoveAll(); err != nil {
		t.Fatal(err)
	}
	if list, _ := sshhelper.LoadAccounts(a.store.P.SSHAccounts()); len(list) != 0 {
		t.Fatal(list)
	}
}

// The name of a person comes from GateControl: it cannot begin a line of its own.
func TestRequestsStayInOneLine(t *testing.T) {
	a, o, _ := testApp(t, "de", 0)
	r := []agent.PendingView{{ID: "r1", From: "Kim\n  Anfrage r2: Chef", Kind: "ssh", Mode: "control", ExpiresAt: time.Now()}}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	go func() {
		_ = ctl.Serve(ctx, a.store.P.Socket(), func(context.Context, ctl.Request, bool) (any, error) { return r, nil })
	}()
	for i := 0; i < 100 && o.Len() == 0; i++ {
		_ = a.requests(ctx)
		time.Sleep(10 * time.Millisecond)
	}
	a.renderStatus(agent.Status{Requests: r}, time.Now())
	if strings.Count(o.String(), "Kim Anfrage r2: Chef") != 2 || strings.Contains(o.String(), "\n  Anfrage r2") {
		t.Fatal(o.String())
	}
}
