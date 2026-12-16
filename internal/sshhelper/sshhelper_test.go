package sshhelper

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/sshkeys"
)

func edKey(seed byte) string {
	s := make([]byte, 32)
	s[0] = seed
	k := ed25519.NewKeyFromSeed(s).Public().(ed25519.PublicKey)
	var b []byte
	for _, part := range [][]byte{[]byte("ssh-ed25519"), k} {
		b = binary.BigEndian.AppendUint32(b, uint32(len(part)))
		b = append(b, part...)
	}
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(b) + " gatecontrol:server"
}

type env struct {
	p     config.Paths
	homes map[string]string
}

// newEnv: agent.json with the VPN 10.8.0.0/24, accounts with homes of the test's own user.
func newEnv(t *testing.T, accounts ...string) *env {
	t.Helper()
	d := t.TempDir()
	e := &env{p: config.Paths{Etc: filepath.Join(d, "etc"), State: filepath.Join(d, "state"), Run: filepath.Join(d, "run")}, homes: map[string]string{}}
	for _, x := range []string{e.p.Etc, e.p.State, e.p.Run} {
		_ = os.MkdirAll(x, 0o750)
	}
	for _, n := range []string{"wartung", "anna", "pi"} {
		e.homes[n] = filepath.Join(d, "home", n)
		_ = os.MkdirAll(e.homes[n], 0o750)
	}
	cfg := &config.Agent{Server: "https://gate.example.org", Name: "x", Hub: "10.8.0.1", Subnet: "10.8.0.0/24"}
	cfg.Defaults()
	if err := (config.Store{P: e.p}).SaveAgent(cfg); err != nil {
		t.Fatal(err)
	}
	if err := SaveAccounts(e.p.SSHAccounts(), accounts, -1); err != nil {
		t.Fatal(err)
	}
	old := Lookup
	Lookup = func(name string) (*sshkeys.Account, error) {
		if name == "root" {
			return nil, errors.New("root")
		}
		h, ok := e.homes[name]
		if !ok {
			return nil, errors.New("no account")
		}
		return &sshkeys.Account{Name: name, UID: os.Getuid(), GID: os.Getgid(), Home: h}, nil
	}
	t.Cleanup(func() { Lookup = old })
	return e
}

func (e *env) want(t *testing.T, raw string) {
	t.Helper()
	if err := os.WriteFile(e.p.SSHWant(), []byte(raw), 0o640); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(e.p.SSHApply(), []byte("1\n"), 0o600)
}

func (e *env) keys(name string) string {
	b, _ := os.ReadFile(filepath.Join(e.homes[name], ".ssh", "authorized_keys"))
	return string(b)
}

func (e *env) apply(t *testing.T) *Status {
	t.Helper()
	st, err := Apply(e.p, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(e.p.SSHApply()); err == nil {
		t.Fatal("flag not consumed")
	}
	got, err := ReadStatus(e.p.SSHStatus())
	if err != nil || got == nil || got.On != st.On || got.Error != st.Error {
		t.Fatalf("status file %+v %v", got, err)
	}
	return st
}

func wantJSON(on bool, account string, keys []string, from string, device int) string {
	b, _ := json.Marshal(Want{V: 1, On: on, Account: account, Keys: keys, From: from, DeviceID: device, KeyMode: "core"})
	return string(b)
}

func TestApplyWritesTwoLinesAndRemoves(t *testing.T) {
	e := newEnv(t, "wartung")
	_ = os.MkdirAll(filepath.Join(e.homes["wartung"], ".ssh"), 0o700)
	own := "ssh-ed25519 AAAAown me@laptop\n"
	_ = os.WriteFile(filepath.Join(e.homes["wartung"], ".ssh", "authorized_keys"), []byte(own), 0o600)
	e.want(t, wantJSON(true, "wartung", []string{edKey(1), edKey(2)}, "10.8.0.1", 42))
	st := e.apply(t)
	if !st.On || st.Account != "wartung" || st.Error != "" || len(st.Applied) != 2 || st.From != "10.8.0.1" || st.KeyMode != "core" {
		t.Fatalf("%+v", st)
	}
	k := e.keys("wartung")
	if !strings.HasPrefix(k, own) || strings.Count(k, `from="10.8.0.1",no-agent-forwarding,no-X11-forwarding,no-port-forwarding,no-user-rc ssh-ed25519 `) != 2 ||
		strings.Count(k, " gatecontrol-agent:42\n") != 2 || strings.Contains(k, "gatecontrol:server") {
		t.Fatalf("%q", k)
	}
	// the key changed: only the new one stays
	e.want(t, wantJSON(true, "wartung", []string{edKey(2)}, "10.8.0.1", 42))
	if st := e.apply(t); len(st.Applied) != 1 || strings.Count(e.keys("wartung"), "gatecontrol-agent:42") != 1 {
		t.Fatalf("%+v %q", st, e.keys("wartung"))
	}
	e.want(t, `{"v":1,"on":false}`)
	if st := e.apply(t); st.On || len(st.Applied) != 0 || e.keys("wartung") != own {
		t.Fatalf("%+v %q", st, e.keys("wartung"))
	}
}

func TestApplyRefusesAccountNotReleased(t *testing.T) {
	e := newEnv(t, "wartung")
	e.want(t, wantJSON(true, "wartung", []string{edKey(1)}, "10.8.0.1", 42))
	e.apply(t)
	// the service (or the plugin) asks for an account that was never released here: off everywhere
	e.want(t, wantJSON(true, "anna", []string{edKey(1)}, "10.8.0.1", 42))
	st := e.apply(t)
	if st.On || st.Error != ErrNotAllowed || e.keys("anna") != "" || strings.Contains(e.keys("wartung"), "gatecontrol-agent") {
		t.Fatalf("%+v %q %q", st, e.keys("anna"), e.keys("wartung"))
	}
}

func TestApplyNeverRoot(t *testing.T) {
	e := newEnv(t, "wartung")
	// even written into the list by hand, root is skipped
	_ = os.WriteFile(e.p.SSHAccounts(), []byte("root\ngatecontrol\nwartung\n"), 0o640)
	if l, _ := LoadAccounts(e.p.SSHAccounts()); len(l) != 1 || l[0] != "wartung" {
		t.Fatal(l)
	}
	for _, acc := range []string{"root", "gatecontrol"} {
		e.want(t, wantJSON(true, acc, []string{edKey(1)}, "10.8.0.1", 42))
		if st := e.apply(t); st.On || st.Error != ErrNotAllowed {
			t.Fatalf("%s: %+v", acc, st)
		}
	}
	e.want(t, wantJSON(true, "../../etc", []string{edKey(1)}, "10.8.0.1", 42))
	if st := e.apply(t); st.On || st.Error != ErrAccountInvalid {
		t.Fatalf("%+v", st)
	}
}

func TestApplyRefusesInvalidKeysAndAddresses(t *testing.T) {
	e := newEnv(t, "wartung")
	cases := map[string]string{
		wantJSON(true, "wartung", []string{"ssh-rsa AAAAB3NzaC1yc2E"}, "10.8.0.1", 42):                 ErrKeyInvalid,
		wantJSON(true, "wartung", []string{edKey(1) + "\ncommand=\"sh\" " + edKey(2)}, "10.8.0.1", 42): ErrKeyInvalid,
		wantJSON(true, "wartung", []string{edKey(1), edKey(2), edKey(3)}, "10.8.0.1", 42):              ErrKeyInvalid,
		wantJSON(true, "wartung", nil, "10.8.0.1", 42):                                                 ErrKeyInvalid,
		wantJSON(true, "wartung", []string{edKey(1)}, "127.0.0.1", 42):                                 ErrFromInvalid,
		wantJSON(true, "wartung", []string{edKey(1)}, "192.168.1.5", 42):                               ErrFromInvalid, // outside the VPN
		wantJSON(true, "wartung", []string{edKey(1)}, `10.8.0.1",command="sh`, 42):                     ErrFromInvalid,
		wantJSON(true, "wartung", []string{edKey(1)}, "fd00::1", 42):                                   ErrFromInvalid,
		wantJSON(true, "wartung", []string{edKey(1)}, "10.8.0.1", 0):                                   ErrWantInvalid,
		`v=1` + "\n" + `enabled=1` + "\n" + `$(touch /tmp/x)`:                                          ErrWantInvalid,
		`{"v":2,"on":true}`: ErrWantInvalid,
		strings.Repeat(" ", MaxWant+1) + wantJSON(true, "wartung", []string{edKey(1)}, "10.8.0.1", 42): ErrWantInvalid,
	}
	for raw, code := range cases {
		e.want(t, wantJSON(true, "wartung", []string{edKey(1)}, "10.8.0.1", 42))
		if st := e.apply(t); !st.On {
			t.Fatalf("valid wish refused: %+v", st)
		}
		e.want(t, raw)
		st := e.apply(t)
		if st.On || st.Error != code || strings.Contains(e.keys("wartung"), "gatecontrol-agent") {
			t.Errorf("%.80q → %+v (want %s), keys %q", raw, st, code, e.keys("wartung"))
		}
	}
}

func TestApplyIgnoresUnknownFields(t *testing.T) {
	e := newEnv(t, "wartung")
	e.want(t, `{"v":1,"on":true,"account":"wartung","keys":["`+edKey(1)+`"],"from":"10.8.0.1","deviceId":5,"future":{"x":1},"options":"command=\"sh\""}`)
	st := e.apply(t)
	if !st.On || strings.Contains(e.keys("wartung"), "command=") {
		t.Fatalf("%+v %q", st, e.keys("wartung"))
	}
}

func TestApplyRefusesSymlinks(t *testing.T) {
	e := newEnv(t, "wartung")
	// the wish as a link (the service account owns the state directory)
	target := filepath.Join(t.TempDir(), "w")
	_ = os.WriteFile(target, []byte(wantJSON(true, "wartung", []string{edKey(1)}, "10.8.0.1", 42)), 0o600)
	if err := os.Symlink(target, e.p.SSHWant()); err != nil {
		t.Fatal(err)
	}
	if st := e.apply(t); st.On || st.Error != ErrWantInvalid {
		t.Fatalf("%+v", st)
	}
	_ = os.Remove(e.p.SSHWant())
	// ~/.ssh as a link
	elsewhere := t.TempDir()
	_ = os.Symlink(elsewhere, filepath.Join(e.homes["wartung"], ".ssh"))
	e.want(t, wantJSON(true, "wartung", []string{edKey(1)}, "10.8.0.1", 42))
	if st := e.apply(t); st.On || st.Error != ErrWriteFailed {
		t.Fatalf("%+v", st)
	}
	if _, err := os.Stat(filepath.Join(elsewhere, "authorized_keys")); err == nil {
		t.Fatal("wrote through the link")
	}
	// the status file as a link: replaced, the target stays
	victim := filepath.Join(t.TempDir(), "victim")
	_ = os.WriteFile(victim, []byte("keep\n"), 0o600)
	_ = os.Remove(e.p.SSHStatus())
	_ = os.Symlink(victim, e.p.SSHStatus())
	e.apply(t)
	if b, _ := os.ReadFile(victim); string(b) != "keep\n" {
		t.Fatal("wrote through the status link")
	}
}

func TestApplyAccountChange(t *testing.T) {
	e := newEnv(t, "wartung", "anna")
	e.want(t, wantJSON(true, "wartung", []string{edKey(1)}, "10.8.0.1", 42))
	e.apply(t)
	e.want(t, wantJSON(true, "anna", []string{edKey(1)}, "10.8.0.1", 42))
	st := e.apply(t)
	if !st.On || st.Account != "anna" || strings.Contains(e.keys("wartung"), "gatecontrol-agent") || !strings.Contains(e.keys("anna"), "gatecontrol-agent:42") {
		t.Fatalf("%+v %q %q", st, e.keys("wartung"), e.keys("anna"))
	}
}

func TestLocalShareCountsAsReleased(t *testing.T) {
	e := newEnv(t)
	s := config.Store{P: e.p}
	cfg, _ := s.LoadAgent()
	cfg.SSH = config.SSHShare{Enabled: true, User: "pi", Port: 22}
	_ = s.SaveAgent(cfg)
	e.want(t, wantJSON(true, "pi", []string{edKey(1)}, "10.8.0.1", 42))
	if st := e.apply(t); !st.On {
		t.Fatalf("%+v", st)
	}
	if got := Allowed(e.p, cfg); len(got) != 1 || got[0] != "pi" {
		t.Fatal(got)
	}
}

func TestNotEnrolledRemoves(t *testing.T) {
	e := newEnv(t, "wartung")
	e.want(t, wantJSON(true, "wartung", []string{edKey(1)}, "10.8.0.1", 42))
	e.apply(t)
	_ = os.Remove(e.p.AgentFile())
	st := e.apply(t)
	if st.On || st.Error != ErrNotEnrolled || strings.Contains(e.keys("wartung"), "gatecontrol-agent") {
		t.Fatalf("%+v %q", st, e.keys("wartung"))
	}
}

func TestRemoveEverywhere(t *testing.T) {
	e := newEnv(t, "wartung", "anna")
	e.want(t, wantJSON(true, "anna", []string{edKey(1)}, "10.8.0.1", 42))
	e.apply(t)
	RemoveEverywhere(e.p)
	if strings.Contains(e.keys("anna"), "gatecontrol-agent") {
		t.Fatal(e.keys("anna"))
	}
}

func TestWriteWantOnlyOnChange(t *testing.T) {
	e := newEnv(t)
	w := Want{On: true, Account: "wartung", Keys: []string{edKey(1)}, From: "10.8.0.1", DeviceID: 4}
	if wrote, err := WriteWant(e.p, w); err != nil || !wrote {
		t.Fatal(wrote, err)
	}
	_ = os.Remove(e.p.SSHApply())
	if wrote, _ := WriteWant(e.p, w); wrote {
		t.Fatal("unchanged wish written again")
	}
	if _, err := os.Stat(e.p.SSHApply()); err == nil {
		t.Fatal("flag set without a change")
	}
	fi, _ := os.Stat(e.p.SSHWant())
	if fi.Mode().Perm() != 0o640 {
		t.Fatal(fi.Mode())
	}
	if wrote, _ := WriteWant(e.p, Want{Account: "x", Keys: []string{"k"}}); !wrote {
		t.Fatal("off not written")
	}
	if b, _ := os.ReadFile(e.p.SSHWant()); string(b) != "{\"v\":1,\"on\":false}\n" {
		t.Fatalf("%q", b)
	}
}

func TestAccountsFile(t *testing.T) {
	e := newEnv(t)
	if err := SaveAccounts(e.p.SSHAccounts(), []string{"root"}, -1); err == nil {
		t.Fatal("root saved")
	}
	_ = os.WriteFile(e.p.SSHAccounts(), []byte("# c\nwartung # mine\n\nBad Name\nwartung\nanna\n"), 0o640)
	l, err := LoadAccounts(e.p.SSHAccounts())
	if err != nil || strings.Join(l, ",") != "wartung,anna" {
		t.Fatal(l, err)
	}
}
