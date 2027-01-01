package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"sort"
	"sync"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/api"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/ctl"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/detect"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/fw"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/sshhelper"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/update"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/version"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/wg"
)

// Timing of the service (tests make it shorter).
type Timing struct {
	Heartbeat   time.Duration
	ConfigCheck time.Duration
	RequestWait time.Duration
	RetryMin    time.Duration
	RetryMax    time.Duration
	PluginRetry time.Duration
	Check       time.Duration // the tunnel and the firewall
	Look        time.Duration // how often the state of the tunnel is compared with what the plugin was told
	Update      time.Duration // how often the progress of an update is looked at (0: never)
}

// DefaultTiming as in the contract.
var DefaultTiming = Timing{Heartbeat: 60 * time.Second, ConfigCheck: 5 * time.Minute, RequestWait: 30 * time.Second,
	RetryMin: time.Second, RetryMax: 5 * time.Minute, PluginRetry: time.Hour, Check: 30 * time.Second, Look: 3 * time.Second, Update: 2 * time.Second}

// unavailable: the plugin is missing, stopped or too old — keep the VPN, try again later.
var unavailable = map[string]bool{"not_found": true, "not_running": true, "offline": true, "http_404": true, "http_503": true, "plugin_not_found": true}

type pending struct {
	req     Request
	expires time.Time
}

// Agent is the running service.
type Agent struct {
	Store  config.Store
	API    API
	Tunnel Tunnel
	FW     *fw.Firewall
	Sys    *detect.System
	Log    *slog.Logger
	Timing Timing
	Now    func() time.Time

	// what the root part of an update reports, and the newest release (tests replace them)
	Progress func() (*update.Progress, error)
	Latest   func(context.Context) (string, error)

	mu         sync.Mutex
	cfg        *config.Agent
	wgc        *config.WG
	st         *config.State
	since      time.Time
	registered bool
	host       HostAnswer
	shareMode  string
	allowOpen  bool
	code       *Code
	problem    string
	lastOK     time.Time
	push       string
	waiting    map[string]pending
	reports    SSHInfo
	desk       DesktopInfo
	acks       []int64
	codeTimer  *time.Timer
	net        netState
	beat       chan struct{} // the state of the tunnel changed: tell the plugin now
	upd        updateState
	sshAns     *SSHAnswer // the ssh part of the last answer (keys, from, the switch in the plugin)
}

// New makes the agent from what is on disk.
func New(store config.Store, a API, t Tunnel, f *fw.Firewall, sys *detect.System, log *slog.Logger) (*Agent, error) {
	cfg, err := store.LoadAgent()
	if err != nil {
		return nil, err
	}
	w, err := store.LoadWG()
	if err != nil {
		return nil, err
	}
	st, err := store.LoadState()
	if err != nil {
		return nil, err
	}
	return &Agent{Store: store, API: a, Tunnel: t, FW: f, Sys: sys, Log: log, Timing: DefaultTiming, Now: time.Now,
		cfg: cfg, wgc: w, st: st, waiting: map[string]pending{}, shareMode: cfg.ShareMode, push: "starting", beat: make(chan struct{}, 1),
		Progress: func() (*update.Progress, error) { return update.ReadProgress(update.ProgressFile()) },
		Latest:   func(ctx context.Context) (string, error) { return update.Latest(ctx, update.Client(), update.Releases) }}, nil
}

func (a *Agent) now() time.Time { return a.Now() }

// Run is the service until ctx ends.
func (a *Agent) Run(ctx context.Context) error {
	a.mu.Lock()
	a.since = a.now()
	a.mu.Unlock()
	var wgDone sync.WaitGroup
	start := func(fn func(context.Context)) {
		wgDone.Add(1)
		go func() { defer wgDone.Done(); fn(ctx) }()
	}
	start(a.superviseLoop)
	start(a.watchLoop)
	start(a.registerLoop)
	start(a.pushLoop)
	start(a.configLoop)
	start(a.claudeLoop)
	start(a.updateLoop)
	start(func(ctx context.Context) {
		if err := ctl.Serve(ctx, a.Store.P.Socket(), a.handle); err != nil {
			a.Log.Error("control socket failed", "err", err)
		}
	})
	<-ctx.Done()
	a.mu.Lock()
	if a.codeTimer != nil {
		a.codeTimer.Stop()
	}
	a.mu.Unlock()
	wgDone.Wait()
	return nil
}

func (a *Agent) tunnelUp() error {
	a.mu.Lock()
	cfg, w := a.cfg, a.wgc
	a.mu.Unlock()
	if cfg.WGMode != config.WGNetlink {
		return nil // wg-quick@<iface> holds the tunnel
	}
	err := a.Tunnel.Apply(cfg.Interface, w)
	a.mu.Lock()
	a.net.applied, a.net.applyErr, a.net.appliedAt = err == nil, err, a.now()
	a.mu.Unlock()
	return err
}

// spec of the firewall from the settings.
func (a *Agent) spec() fw.Spec {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := fw.Spec{Interface: a.cfg.Interface, SSHPort: a.cfg.SSH.Port, Desktop: []int{3389, 5900}}
	if p, err := netip.ParsePrefix(a.wgc.AllowedIPs); err == nil {
		s.Subnet = p
	}
	if a.cfg.Desktop.Enabled && a.desk.Port > 0 {
		s.Desktop = append(s.Desktop, a.desk.Port)
	}
	if on, _ := a.sshOnLocked(); on {
		if ip, err := netip.ParseAddr(a.sshFromLocked()); err == nil && ip.Is4() {
			s.SSHFrom = ip
		}
	}
	return s
}

// sshOnLocked: is SSH shared (GateControl's line on), and for which account? The last change wins: a local
// `share ssh …` or the switch in the plugin.
func (a *Agent) sshOnLocked() (bool, string) {
	if a.st.SSHSource == config.SSHByRemote && a.st.SSHRemote != nil {
		w := a.st.SSHRemote
		return w.On && w.Account != "", w.Account
	}
	return a.cfg.SSH.Enabled && a.cfg.SSH.User != "", a.cfg.SSH.User
}

// sshFromLocked: the only address SSH accepts (the plugin's from, else the hub of the enrolment).
func (a *Agent) sshFromLocked() string {
	if a.sshAns != nil && a.sshAns.From != "" {
		return a.sshAns.From
	}
	return a.cfg.Hub
}

// noteSSHLocked takes the ssh part of an answer → whether the share changed (on/off or the account).
func (a *Agent) noteSSHLocked(s *SSHAnswer) bool {
	if s == nil {
		return false
	}
	on0, acc0 := a.sshOnLocked()
	a.sshAns = s
	if s.Wanted != nil {
		w := config.SSHWish{On: s.Wanted.On, Account: s.Wanted.Account}
		if !w.On {
			w.Account = "" // off is off, whichever account it was
		}
		prev := a.st.SSHRemote
		switch {
		case prev != nil && *prev == w:
			// unchanged: whoever switched last still counts
		case prev == nil && (!w.On || (on0 && acc0 == w.Account)):
			// the first switch seen: a baseline — it never turns a local share off
			a.st.SSHRemote = &w
			_ = a.Store.SaveState(a.st)
		default:
			a.st.SSHRemote, a.st.SSHSource = &w, config.SSHByRemote
			_ = a.Store.SaveState(a.st)
			a.Log.Info("SSH switched in Fernzugriff", "on", w.On, "account", w.Account)
		}
	}
	on1, acc1 := a.sshOnLocked()
	return on0 != on1 || acc0 != acc1
}

// sshWant is the wish for the root helper → ok false while a key or the device is not known yet.
func (a *Agent) sshWant() (sshhelper.Want, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.registered {
		return sshhelper.Want{}, false
	}
	on, account := a.sshOnLocked()
	if !on {
		return sshhelper.Want{}, true
	}
	w := sshhelper.Want{On: true, Account: account, From: a.sshFromLocked(), DeviceID: a.host.Host.DeviceID}
	if s := a.sshAns; s != nil {
		switch {
		case len(s.Keys) > 0:
			w.Keys, w.KeyMode = s.Keys, s.KeyMode
		case s.PublicKey != "":
			w.Keys, w.KeyMode = []string{s.PublicKey}, "device"
		}
		if w.KeyMode == "" && len(s.Keys) > 0 {
			w.KeyMode = "core"
		}
	}
	return w, len(w.Keys) > 0 && w.DeviceID > 0
}

// syncWant hands the wish to the root helper when it changed (it writes or removes the line).
func (a *Agent) syncWant() bool {
	w, ok := a.sshWant()
	if !ok {
		return false
	}
	wrote, err := sshhelper.WriteWant(a.Store.P, w)
	if err != nil {
		a.Log.Error("SSH wish not written", "err", err)
		return false
	}
	if wrote {
		a.Log.Info("SSH wish for the helper", "on", w.On, "account", w.Account, "keys", len(w.Keys))
	}
	return w.On
}

func (a *Agent) firewallSetup(ctx context.Context) error {
	a.detectNow(ctx)
	return a.FW.Setup(ctx, a.spec())
}

// detectNow refreshes what the device offers.
func (a *Agent) detectNow(ctx context.Context) {
	a.mu.Lock()
	cfg := *a.cfg
	on, account := a.sshOnLocked()
	from := ""
	if on {
		from = a.sshFromLocked()
	}
	a.mu.Unlock()
	ssh := SSHInfo{Offered: on, User: account, Port: cfg.SSH.Port, Tmux: a.Sys.TmuxOf(ctx), Helper: a.Sys.SSHHelperInstalled(),
		Applied: []string{}, Accounts: sshhelper.Allowed(a.Store.P, &cfg), From: from}
	if k, err := a.Sys.HostKeyOf(); err == nil {
		ssh.HostKey = k
	} else if on {
		a.Log.Warn("SSH shared, but no host key", "err", err)
	}
	if !cfg.SSH.Tmux && cfg.SSH.User != "" {
		ssh.Tmux = detect.Tmux{}
	}
	if st, err := sshhelper.ReadStatus(a.Store.P.SSHStatus()); err == nil && st != nil {
		if st.Account == account || !st.On {
			ssh.Applied = st.Applied
		}
		ssh.Error, ssh.KeyMode = st.Error, st.KeyMode
	}
	d := a.Sys.DesktopOf(cfg.Desktop.Kind, cfg.Desktop.Port)
	desk := DesktopInfo{Offered: cfg.Desktop.Enabled && d.Kind != "", Kind: d.Kind, Protocol: d.Protocol, Port: d.Port, Ready: d.Ready, Session: d.Session}
	a.mu.Lock()
	a.reports, a.desk = ssh, desk
	a.mu.Unlock()
}

// body of host/register (withName) or host/state. It never carries the share mode: see deliverShare.
func (a *Agent) body(withName bool) Register {
	a.mu.Lock()
	defer a.mu.Unlock()
	r := Register{Platform: "linux", AppVersion: version.Version, OS: a.Sys.OSOf(), SSH: a.reports, Desktop: a.desk, VPN: a.vpnInfoLocked(), Update: a.updateInfoLocked()}
	if withName {
		r.Name = a.cfg.Name
	} else {
		r.Online = true
	}
	return r
}

// register once → nil or the error of the plugin.
func (a *Agent) register(ctx context.Context) error {
	a.detectNow(ctx)
	var ans HostAnswer
	b := a.body(true)
	if err := a.API.Plugin(ctx, http.MethodPost, "host/register", b, &ans); err != nil {
		a.mu.Lock()
		a.registered = false
		a.problem = api.CodeOf(err)
		if a.problem == "" {
			a.problem = "unreachable"
		}
		a.mu.Unlock()
		return err
	}
	a.told(b)
	a.mu.Lock()
	a.registered, a.host, a.problem, a.lastOK = true, ans, "", a.now()
	a.shareMode, a.allowOpen = ans.Host.ShareMode, ans.Host.AllowOpen
	a.noteSSHLocked(ans.Host.SSH)
	if a.st.DeviceID != ans.Host.DeviceID {
		a.st.DeviceID = ans.Host.DeviceID
		_ = a.Store.SaveState(a.st)
	}
	a.mu.Unlock()
	a.Log.Info("registered with Fernzugriff", "device", ans.Host.DeviceID, "state", ans.Host.State, "shareMode", ans.Host.ShareMode)
	// the hub may only be known now: SSH from it
	if err := a.FW.Setup(ctx, a.spec()); err != nil {
		a.Log.Error("firewall not set up", "err", err)
	}
	a.syncWant()
	a.noteUpdate(ans.Host.Update)
	a.restoreRules(ctx)
	a.refreshCode(ctx)
	return nil
}

func (a *Agent) backoff(n int, most time.Duration) time.Duration {
	d := a.Timing.RetryMin << min(n, 20)
	if d > most || d <= 0 {
		d = most
	}
	return d/2 + time.Duration(rand.Int64N(int64(d/2)+1)) // #nosec G404 -- jitter only
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// registerLoop registers, then beats; it registers again when the plugin forgets the device.
func (a *Agent) registerLoop(ctx context.Context) {
	fails := 0
	for ctx.Err() == nil {
		err := a.register(ctx)
		if err != nil {
			code := api.CodeOf(err)
			wait := a.backoff(fails, a.Timing.RetryMax)
			if unavailable[code] {
				// seconds at first — GateControl or the plugin may just be restarting —, later once an hour
				wait = a.backoff(fails, a.Timing.PluginRetry)
				a.Log.Warn("plugin Fernzugriff not available — only the VPN runs", "code", code)
			} else {
				a.Log.Warn("registering failed", "code", code, "err", err)
			}
			fails++
			if !sleep(ctx, wait) {
				return
			}
			continue
		}
		fails = 0
		if err := a.deliverShare(ctx, false); err != nil {
			a.Log.Warn("share mode not delivered — trying again", "code", api.CodeOf(err), "err", err)
		}
		missed := 0
		for ctx.Err() == nil {
			// news of the tunnel go at once, after a failed report with growing pauses
			if !a.waitBeat(ctx, min(a.backoff(missed, a.Timing.Heartbeat), a.Timing.Heartbeat)) {
				return
			}
			if err := a.heartbeat(ctx); err != nil {
				if c := api.CodeOf(err); c == "not_found" || unavailable[c] {
					break // register again
				}
				missed++
				a.Log.Warn("heartbeat failed", "code", api.CodeOf(err), "err", err)
				continue
			}
			missed = 0
		}
	}
}

func (a *Agent) heartbeat(ctx context.Context) error {
	a.detectNow(ctx)
	var ans StateAnswer
	b := a.body(false)
	if err := a.API.Plugin(ctx, http.MethodPost, "host/state", b, &ans); err != nil {
		return err
	}
	a.told(b)
	a.mu.Lock()
	a.lastOK = a.now()
	a.shareMode, a.allowOpen = ans.ShareMode, ans.AllowOpen
	changed := a.noteSSHLocked(ans.SSH)
	a.mu.Unlock()
	if changed {
		// switched in the plugin: SSH from the hub (or not), a code for the share
		if err := a.FW.Setup(ctx, a.spec()); err != nil {
			a.Log.Error("firewall not set up", "err", err)
		}
	}
	// a new key (GateControl changes its key) or the switch: the helper writes the line
	a.syncWant()
	a.noteUpdate(ans.Update)
	if err := a.deliverShare(ctx, false); err != nil {
		a.Log.Warn("share mode not delivered — trying again", "code", api.CodeOf(err), "err", err)
	}
	for _, r := range ans.Pending {
		a.onRequest(ctx, r)
	}
	a.expireWaiting()
	a.mu.Lock()
	needCode := a.code == nil || !a.code.ExpiresAt.After(a.now())
	a.mu.Unlock()
	if needCode {
		a.refreshCode(ctx)
	}
	return nil
}

// shared: something is offered (else no code is needed).
func (a *Agent) shared() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	on, _ := a.sshOnLocked()
	return a.registered && (on || a.cfg.Desktop.Enabled)
}

// refreshCode fetches a new code (the plugin replaces the old one) and plans the next.
func (a *Agent) refreshCode(ctx context.Context) {
	if !a.shared() {
		return
	}
	var c struct {
		Code      string `json:"code"`
		ExpiresAt string `json:"expiresAt"`
	}
	if err := a.API.Plugin(ctx, http.MethodPost, "host/code", nil, &c); err != nil {
		a.Log.Warn("no new code", "code", api.CodeOf(err))
		return
	}
	exp, err := time.Parse(time.RFC3339Nano, c.ExpiresAt)
	if err != nil {
		exp = a.now().Add(10 * time.Minute)
	}
	a.mu.Lock()
	a.code = &Code{Code: c.Code, ExpiresAt: exp}
	if a.codeTimer != nil {
		a.codeTimer.Stop()
	}
	d := exp.Sub(a.now()) + time.Second
	if d < time.Second {
		d = time.Second
	}
	a.codeTimer = time.AfterFunc(d, func() {
		if ctx.Err() == nil {
			a.refreshCode(ctx)
		}
	})
	a.mu.Unlock()
	a.Log.Info("new code ready", "until", exp.Format(time.RFC3339))
}

// configLoop applies a changed WireGuard config (key rotation).
func (a *Agent) configLoop(ctx context.Context) {
	for sleep(ctx, a.Timing.ConfigCheck) {
		a.mu.Lock()
		peer, hash, subnet := a.st.PeerID, a.wgc.Hash, a.cfg.Subnet
		a.mu.Unlock()
		ans, err := a.API.ConfigCheck(ctx, peer, hash)
		if err != nil {
			a.Log.Debug("config check failed", "code", api.CodeOf(err))
			continue
		}
		if !ans.Updated || ans.Config == "" {
			continue
		}
		w, _, err := wg.Parse(ans.Config, subnet, ans.Hash)
		if err != nil {
			a.Log.Warn("new WireGuard config not usable", "err", err)
			continue
		}
		if err := a.Store.SaveWG(w); err != nil {
			a.Log.Error("WireGuard config not stored", "err", err)
			continue
		}
		a.mu.Lock()
		a.wgc = w
		mode := a.cfg.WGMode
		a.mu.Unlock()
		if mode == config.WGQuick {
			a.Log.Warn("WireGuard config changed — run: sudo gatecontrol-agent wg-sync")
			continue
		}
		if err := a.tunnelUp(); err != nil {
			a.Log.Error("WireGuard not updated — trying again", "err", err)
		} else {
			a.Log.Info("WireGuard config updated")
		}
	}
}

// pushLoop keeps the push stream open.
func (a *Agent) pushLoop(ctx context.Context) {
	fails := 0
	for ctx.Err() == nil {
		a.mu.Lock()
		last := a.st.LastSeq
		a.push = "connecting"
		a.mu.Unlock()
		opened := a.now()
		err := a.API.Stream(ctx, last, func(n api.Notification) { a.onNotification(ctx, n) })
		if ctx.Err() != nil {
			return
		}
		code := api.CodeOf(err)
		a.mu.Lock()
		a.push = "disconnected"
		if code != "" {
			a.push = code
		}
		a.mu.Unlock()
		if a.now().Sub(opened) > time.Minute {
			fails = 0
		}
		wait := a.backoff(fails, a.Timing.RetryMax)
		fails++
		switch code {
		case "http_404", "push_disabled", "direct_not_allowed":
			wait = a.Timing.PluginRetry
			a.Log.Warn("push stream not available — signals come with the heartbeat", "code", code)
		case "http_401", "token_required", "invalid_token":
			wait = a.Timing.PluginRetry
			a.Log.Error("the server refused the token — set the device up again (gatecontrol-agent enroll)")
		default:
			a.Log.Debug("push stream ended", "code", code, "err", err)
		}
		if !sleep(ctx, wait) {
			return
		}
	}
}

func (a *Agent) onNotification(ctx context.Context, n api.Notification) {
	a.mu.Lock()
	a.push = "connected"
	if n.Seq > 0 {
		a.acks = append(a.acks, n.Seq)
	}
	fresh := n.Seq == 0 || n.Seq > a.st.LastSeq
	if fresh && n.Seq > 0 {
		a.st.LastSeq = n.Seq
		_ = a.Store.SaveState(a.st)
	}
	acks := a.acks
	a.acks = nil
	a.mu.Unlock()
	if len(acks) > 0 {
		go func() {
			if err := a.API.Ack(ctx, acks); err != nil {
				a.Log.Debug("push ack failed", "code", api.CodeOf(err))
			}
		}()
	}
	if !fresh || n.Kind != "data" || n.Topic != api.SignalTopic || len(n.Data) == 0 {
		return
	}
	var s Signal
	if err := json.Unmarshal(n.Data, &s); err != nil {
		return
	}
	s.Raw = n.Data
	a.onSignal(ctx, s)
}

// onSignal handles one signal of the plugin.
func (a *Agent) onSignal(ctx context.Context, s Signal) {
	switch s.Type {
	case "remote.request":
		var r Request
		if json.Unmarshal(s.Raw, &r) == nil {
			a.onRequest(ctx, r)
		}
	case "remote.request.cancel":
		a.mu.Lock()
		delete(a.waiting, s.RequestID)
		a.mu.Unlock()
	case "remote.firewall.open":
		a.openRule(ctx, s.SessionKey, s.Allow, s.Port, s.Until)
	case "remote.firewall.close":
		a.closeRule(ctx, s.SessionKey, true)
	case "remote.update":
		a.tellNow() // what is wanted stands in the answer to the report
	case "remote.code.void":
		a.refreshCode(ctx)
	}
}

func (a *Agent) onRequest(ctx context.Context, r Request) {
	if r.RequestID == "" || len(r.RequestID) > 64 {
		return
	}
	exp, err := time.Parse(time.RFC3339Nano, r.ExpiresAt)
	if err != nil {
		exp = a.now().Add(a.Timing.RequestWait)
	}
	a.mu.Lock()
	confirm := a.cfg.Confirm
	_, known := a.waiting[r.RequestID]
	if !known {
		a.waiting[r.RequestID] = pending{req: r, expires: exp}
	}
	a.mu.Unlock()
	if known {
		return
	}
	a.Log.Info("request", "id", r.RequestID, "from", r.From.Name, "kind", r.Kind, "mode", r.Mode, "via", r.Via)
	if confirm != config.ConfirmCode {
		// the default: the person at the device confirms within 30 s
		a.Log.Warn("request waits for confirmation — run: sudo gatecontrol-agent allow "+r.RequestID+" (or deny)", "from", r.From.Name, "kind", r.Kind)
		return
	}
	// confirm "code", set on purpose: the person here handed out the code — the consent for this one session
	if err := a.decide(ctx, r.RequestID, "allow", r.Mode); err != nil {
		a.Log.Warn("request not answered", "id", r.RequestID, "code", api.CodeOf(err))
	}
}

func (a *Agent) decide(ctx context.Context, id, decision, mode string) error {
	a.mu.Lock()
	p, ok := a.waiting[id]
	delete(a.waiting, id)
	a.mu.Unlock()
	if !ok {
		return errors.New("request_expired")
	}
	body := map[string]string{"decision": decision}
	if decision == "allow" {
		if mode != "view" {
			mode = p.req.Mode
		}
		if mode != "" {
			body["mode"] = mode
		}
	}
	err := a.API.Plugin(ctx, http.MethodPost, "host/requests/"+id, body, nil)
	if err == nil {
		a.Log.Info("request answered", "id", id, "decision", decision, "mode", body["mode"])
	}
	return err
}

func (a *Agent) expireWaiting() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, p := range a.waiting {
		if !p.expires.After(a.now()) {
			delete(a.waiting, id)
		}
	}
}

func (a *Agent) report(ctx context.Context, key, state, reason string) {
	body := map[string]string{"sessionKey": key, "state": state}
	if reason != "" {
		body["reason"] = reason
	}
	if err := a.API.Plugin(ctx, http.MethodPost, "host/firewall", body, nil); err != nil {
		a.Log.Warn("firewall state not reported", "state", state, "code", api.CodeOf(err))
	}
}

func (a *Agent) openRule(ctx context.Context, key, allow string, port int, until string) {
	if !fw.SessionKeyRE.MatchString(key) {
		return
	}
	a.mu.Lock()
	deskOn, deskPort := a.cfg.Desktop.Enabled && a.desk.Offered, a.desk.Port
	a.mu.Unlock()
	if !deskOn || port != deskPort {
		a.report(ctx, key, "failed", "port_not_shared")
		return
	}
	u, err := time.Parse(time.RFC3339Nano, until)
	if err != nil {
		u = a.now().Add(fw.MaxRule)
	}
	if err := a.FW.Open(ctx, key, allow, port, u); err != nil {
		reason := "nft"
		if errors.Is(err, fw.ErrInvalid) {
			reason = "invalid"
		}
		a.Log.Warn("rule not opened", "reason", reason, "err", err)
		a.report(ctx, key, "failed", reason)
		return
	}
	a.Log.Info("desktop open for one session", "allow", allow, "port", port)
	a.report(ctx, key, "open", "")
}

func (a *Agent) closeRule(ctx context.Context, key string, report bool) {
	if !fw.SessionKeyRE.MatchString(key) {
		return
	}
	_ = a.FW.Close(ctx, key)
	if report {
		a.report(ctx, key, "closed", "")
		// the session is over: a new code
		a.refreshCode(ctx)
	}
}

// restoreRules: the rules the plugin still wants after a start (the table was emptied).
func (a *Agent) restoreRules(ctx context.Context) {
	var ans struct {
		Open []struct {
			SessionKey string `json:"sessionKey"`
			Allow      string `json:"allow"`
			Port       int    `json:"port"`
			Until      string `json:"until"`
		} `json:"open"`
	}
	if err := a.API.Plugin(ctx, http.MethodGet, "host/firewall", nil, &ans); err != nil {
		return
	}
	for _, r := range ans.Open {
		a.openRule(ctx, r.SessionKey, r.Allow, r.Port, r.Until)
	}
}

// Status for the CLI.
func (a *Agent) Status() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := Status{Version: version.Version, Since: a.since, Server: a.cfg.Server, Name: a.cfg.Name, DeviceID: a.st.DeviceID, Registered: a.registered,
		State: a.host.Host.State, Problem: a.problem, ShareMode: a.shareMode, AllowOpen: a.allowOpen, Confirm: a.cfg.Confirm,
		SSH: a.reports, Desktop: a.desk, Sessions: len(a.FW.Keys()), LastContact: a.lastOK, Push: a.push,
		VPN: VPNStatus{Interface: a.cfg.Interface, Mode: a.cfg.WGMode}}
	if a.code != nil && a.code.ExpiresAt.After(a.now()) {
		c := *a.code
		s.Code = &c
	}
	t := a.Tunnel.Read(a.cfg.Interface)
	s.VPN.Up, s.VPN.Address = t.Up, t.Address
	if t.LastHandshake > 0 {
		s.VPN.LastHandshake = time.Unix(t.LastHandshake, 0)
	} else if a.net.lastHandshake > 0 {
		s.VPN.LastHandshake = time.Unix(a.net.lastHandshake, 0)
	}
	s.VPN.Problem = a.vpnProblemLocked(t)
	s.VPN.Connected = s.VPN.Problem == ""
	s.Firewall = a.net.fwOK
	s.Requests = a.pendingLocked()
	return s
}

func (a *Agent) pendingLocked() []PendingView {
	out := []PendingView{}
	for id, p := range a.waiting {
		if p.expires.After(a.now()) {
			out = append(out, PendingView{ID: id, From: p.req.From.Name, Mode: p.req.Mode, Kind: p.req.Kind, ExpiresAt: p.expires})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ExpiresAt.Before(out[j].ExpiresAt) })
	return out
}

// handle answers the CLI.
func (a *Agent) handle(ctx context.Context, req ctl.Request, _ bool) (any, error) {
	switch req.Op {
	case "status":
		return a.Status(), nil
	case "code":
		s := a.Status()
		if s.Code == nil {
			if !a.shared() {
				return nil, errors.New("nothing_shared")
			}
			a.refreshCode(ctx)
			s = a.Status()
			if s.Code == nil {
				return nil, errors.New("no_code")
			}
		}
		return s.Code, nil
	case "requests":
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.pendingLocked(), nil
	case "allow", "deny":
		var d Decision
		if err := json.Unmarshal(req.Args, &d); err != nil || d.ID == "" {
			return nil, errors.New("invalid")
		}
		mode := ""
		if d.View {
			mode = "view"
		}
		if err := a.decide(ctx, d.ID, req.Op, mode); err != nil {
			return nil, err
		}
		return map[string]bool{"done": true}, nil
	case "reload":
		var o struct {
			SetShare bool `json:"setShare"`
			SSH      bool `json:"ssh"` // the CLI switched SSH (share ssh …, ssh disallow): the local change wins
		}
		if len(req.Args) > 0 {
			_ = json.Unmarshal(req.Args, &o)
		}
		return a.reload(ctx, o.SetShare, o.SSH)
	case "unregister":
		err := a.API.Plugin(ctx, http.MethodDelete, "host", nil, nil)
		a.mu.Lock()
		a.registered = false
		a.mu.Unlock()
		_ = a.FW.Teardown(ctx)
		return map[string]bool{"removed": err == nil}, err
	}
	return nil, fmt.Errorf("unknown op %q", req.Op)
}

// reload: the CLI changed agent.json — read it, set up the firewall, register again; setShare: the CLI
// switched "share open|code" (else a choice made in the portal stays); ssh: the CLI switched SSH (it
// wins over an older switch in the plugin).
func (a *Agent) reload(ctx context.Context, setShare, ssh bool) (*ReloadAnswer, error) {
	cfg, err := a.Store.LoadAgent()
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.cfg = cfg
	if ssh && a.st.SSHSource != config.SSHByLocal {
		a.st.SSHSource = config.SSHByLocal
		_ = a.Store.SaveState(a.st)
	}
	a.mu.Unlock()
	if err := a.register(ctx); err != nil {
		return nil, err
	}
	if err := a.deliverShare(ctx, setShare); err != nil {
		return nil, err
	}
	w, ok := a.sshWant()
	a.mu.Lock()
	defer a.mu.Unlock()
	r := &ReloadAnswer{DeviceID: a.host.Host.DeviceID, State: a.host.Host.State, ShareMode: a.shareMode}
	if h := a.sshAns; h != nil && h.Offered {
		r.SSHUser, r.SSHPublicKey, r.SSHFrom, r.SSHKeyMode = h.User, h.PublicKey, h.From, h.KeyMode
	}
	if on, account := a.sshOnLocked(); on {
		r.SSHUser = account
		r.SSHWantOn = ok && w.On
	}
	return r, nil
}

// deliverShare tells the plugin what `share open|code` set (now: the command waits for it) and is not confirmed yet. The
// stricter way is never lost: "code" is told with every report until the server names it. "open" counts only at once: whether an
// administrator locked and allowed it again in the meantime cannot be known here, so the person repeats the command.
func (a *Agent) deliverShare(ctx context.Context, now bool) error {
	a.mu.Lock()
	mode, seq, server := a.cfg.ShareMode, a.cfg.ShareSeq, a.shareMode
	waits := seq != a.st.ShareSeq
	a.mu.Unlock()
	if !waits && !now {
		return nil
	}
	var err error
	if mode == "code" || now {
		if server != mode {
			var ans struct {
				ShareMode string `json:"shareMode"`
			}
			err = a.API.Plugin(ctx, http.MethodPut, "host/share", map[string]string{"shareMode": mode}, &ans)
			if err == nil && ans.ShareMode != "" && ans.ShareMode != mode {
				err = &api.Error{Code: "share_not_confirmed", Text: "the server still says " + ans.ShareMode}
			}
		}
		if err != nil && mode == "code" {
			return err
		}
	} else {
		a.Log.Warn("share open did not get through when it was set — not made up for, run it again")
		mode = server
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err == nil {
		a.shareMode = mode
	}
	if a.st.ShareSeq != seq {
		a.st.ShareSeq = seq
		if e := a.Store.SaveState(a.st); e != nil && err == nil {
			err = e
		}
	}
	return err
}

func (a *Agent) shareModeNow() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.shareMode
}
