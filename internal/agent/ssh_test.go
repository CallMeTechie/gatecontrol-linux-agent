package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/sshhelper"
)

const edPub2 = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGXrR3QKC3LhnKQZ9pW2s0dYJ8dQ0Xk6m4K2fV7d8Y1a"

func readWant(t *testing.T, a *Agent) sshhelper.Want {
	t.Helper()
	b, err := os.ReadFile(a.Store.P.SSHWant())
	if err != nil {
		t.Fatal(err)
	}
	var w sshhelper.Want
	if err := json.Unmarshal(b, &w); err != nil {
		t.Fatal(err)
	}
	return w
}

func coreAnswer(wanted string, keys ...string) string {
	k, _ := json.Marshal(keys)
	w := ""
	if wanted != "" {
		w = `,"wanted":` + wanted
	}
	return `{"host":{"deviceId":100007,"platform":"linux","shareMode":"code","allowOpen":true,"state":"ready","ssh":{"offered":true,"user":"pi","publicKey":"` + edPub +
		`","from":"10.8.0.1","keys":` + string(k) + `,"keyMode":"core"` + w + `,"somethingNew":[1,2]},"desktop":{"offered":true,"protocol":"vnc","port":5900},"future":true},"codeRequired":true}`
}

func TestOldPluginDeviceKey(t *testing.T) {
	a, _, _ := setup(t, "")
	if err := a.register(context.Background()); err != nil {
		t.Fatal(err)
	}
	w := readWant(t, a)
	if !w.On || w.Account != "pi" || len(w.Keys) != 1 || w.Keys[0] != edPub+" gc" || w.From != "10.8.0.1" || w.DeviceID != 100007 || w.KeyMode != "device" {
		t.Fatalf("%+v", w)
	}
	if _, err := os.Stat(a.Store.P.SSHApply()); err != nil {
		t.Fatal("flag for the helper missing")
	}
}

func TestCoreKeysAndRotationByHeartbeat(t *testing.T) {
	a, f, _ := setup(t, "")
	f.answer["POST host/register"] = coreAnswer("", edPub)
	ctx := context.Background()
	if err := a.register(ctx); err != nil {
		t.Fatal(err)
	}
	if w := readWant(t, a); w.KeyMode != "core" || len(w.Keys) != 1 {
		t.Fatalf("%+v", w)
	}
	// GateControl changes its key: the heartbeat brings both
	f.answer["POST host/state"] = `{"shareMode":"code","allowOpen":true,"pending":[],"ssh":{"keys":["` + edPub + `","` + edPub2 + `"],"keyMode":"core","from":"10.8.0.1"}}`
	_ = os.Remove(a.Store.P.SSHApply())
	if err := a.heartbeat(ctx); err != nil {
		t.Fatal(err)
	}
	if w := readWant(t, a); len(w.Keys) != 2 || !w.On {
		t.Fatalf("%+v", w)
	}
	if _, err := os.Stat(a.Store.P.SSHApply()); err != nil {
		t.Fatal("helper not asked")
	}
	// an unchanged heartbeat does not start the helper again
	_ = os.Remove(a.Store.P.SSHApply())
	_ = a.heartbeat(ctx)
	if _, err := os.Stat(a.Store.P.SSHApply()); err == nil {
		t.Fatal("helper asked without a change")
	}
}

func TestReportsAppliedAccountsHelper(t *testing.T) {
	a, f, _ := setup(t, "")
	p := a.Store.P
	_ = sshhelper.SaveAccounts(p.SSHAccounts(), []string{"wartung"}, -1)
	st := sshhelper.Status{V: 1, On: true, Account: "pi", From: "10.8.0.1", KeyMode: "core", Applied: []string{"SHA256:abc"}}
	b, _ := json.Marshal(st)
	_ = os.WriteFile(p.SSHStatus(), b, 0o644)
	unit := filepath.Join(a.Sys.Root, "usr/lib/systemd/system/gatecontrol-agent-ssh.path")
	_ = os.MkdirAll(filepath.Dir(unit), 0o755)
	_ = os.WriteFile(unit, []byte("[Path]\n"), 0o644)
	ctx := context.Background()
	_ = a.register(ctx)
	_ = a.heartbeat(ctx)
	c := f.find("POST", "host/state")
	ssh := c[len(c)-1].body["ssh"].(map[string]any)
	acc := ssh["accounts"].([]any)
	if ssh["helper"] != true || ssh["applied"].([]any)[0] != "SHA256:abc" || len(acc) != 2 || acc[0] != "wartung" || acc[1] != "pi" {
		t.Fatalf("%v", ssh)
	}
	s := a.Status()
	if len(s.SSH.Applied) != 1 || s.SSH.From != "10.8.0.1" || s.SSH.KeyMode != "core" {
		t.Fatalf("%+v", s.SSH)
	}
}

func TestSwitchInThePluginLastChangeWins(t *testing.T) {
	a, f, n := setup(t, "")
	ctx := context.Background()
	// the plugin's first switch is off: a baseline, the local share stays
	f.answer["POST host/register"] = coreAnswer(`{"on":false}`, edPub)
	_ = a.register(ctx)
	if w := readWant(t, a); !w.On || w.Account != "pi" {
		t.Fatalf("baseline switched the local share off: %+v", w)
	}
	// switched to the account wartung in Fernzugriff
	f.answer["POST host/state"] = `{"shareMode":"code","allowOpen":true,"pending":[],"ssh":{"keys":["` + edPub + `"],"keyMode":"core","from":"10.8.0.1","wanted":{"on":true,"account":"wartung"}}}`
	_ = a.heartbeat(ctx)
	if w := readWant(t, a); !w.On || w.Account != "wartung" {
		t.Fatalf("%+v", w)
	}
	st, _ := a.Store.LoadState()
	if st.SSHSource != config.SSHByRemote {
		t.Fatal("source not remote")
	}
	// switched off in Fernzugriff: the line goes, SSH closes at the firewall
	f.answer["POST host/state"] = `{"shareMode":"code","allowOpen":true,"pending":[],"ssh":{"keys":["` + edPub + `"],"wanted":{"on":false,"account":"wartung"}}}`
	_ = a.heartbeat(ctx)
	if w := readWant(t, a); w.On {
		t.Fatalf("%+v", w)
	}
	if strings.HasSuffix(n.all(), "ssh_from { 10.8.0.1 }\n") {
		t.Fatal("SSH still open at the firewall")
	}
	// a local share ssh wins again, though the plugin still says off
	if _, err := a.reload(ctx, false, true); err != nil {
		t.Fatal(err)
	}
	if w := readWant(t, a); !w.On || w.Account != "pi" {
		t.Fatalf("%+v", w)
	}
	_ = a.heartbeat(ctx)
	if w := readWant(t, a); !w.On {
		t.Fatal("an unchanged switch overrode the local share")
	}
}

func TestSwitchOnFromThePluginWithoutLocalShare(t *testing.T) {
	a, f, n := setup(t, "")
	cfg, _ := a.Store.LoadAgent()
	cfg.SSH.Enabled = false
	_ = a.Store.SaveAgent(cfg)
	a.cfg = cfg
	f.answer["POST host/register"] = coreAnswer(`{"on":true,"account":"wartung"}`, edPub)
	if err := a.register(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w := readWant(t, a); !w.On || w.Account != "wartung" {
		t.Fatalf("%+v", w)
	}
	if !strings.Contains(n.all(), "add element inet gatecontrol ssh_from { 10.8.0.1 }") {
		t.Fatal(n.all())
	}
	c := f.find("POST", "host/register")
	if ssh := c[0].body["ssh"].(map[string]any); ssh["offered"] != false {
		t.Fatal("offered before the switch was known")
	}
}
