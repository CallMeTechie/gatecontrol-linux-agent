package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/agent"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/api"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/ctl"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/logx"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/prepare"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/setup"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/sshkeys"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/version"
)

// The set-up page: three commands.
//
//	setup          what a person calls. As root: starts the helper (a unit of systemd made for this one run) and tells the
//	               address. Without root (the menu entry): asks polkit, then opens the browser of the person.
//	               setup <server> stays in the console instead (setup_console.go).
//	setup-helper   the root part, starts the web part as a second unit without rights
//	setup-web      the web part
const (
	setupUnit    = "gatecontrol-agent-setup"
	setupWrapper = "/usr/lib/gatecontrol-agent/setup" // #nosec G101 -- a path, the one the polkit rule names
	setupRun     = "/run/gatecontrol-agent-setup"     // root only, gone with the unit
)

func setupSocket() string { return filepath.Join(setupRun, "setup.sock") }

// setupAnswer of `setup --json` and of the helper.
type setupAnswer struct {
	URL       string `json:"url,omitempty"`       // the page
	Connected string `json:"connected,omitempty"` // connected already, with this GateControl
	Until     string `json:"until,omitempty"`
	Any       bool   `json:"any,omitempty"` // not kept to one account
}

type linkArgs struct {
	UID  int    `json:"uid"`
	Lang string `json:"lang"`
}

func (a *app) setup(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(a.errw)
	asJSON := fs.Bool("json", false, "for the menu entry")
	lang := fs.String("lang", a.lang, "de | en")
	c := consoleFlags(fs)
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) > 1 {
		return fail(exitUsage, setupUsage)
	}
	if *lang == "de" || *lang == "en" {
		a.lang = *lang
	}
	if len(pos) == 1 {
		// (a setup code may be typed in: no dump of this program)
		_ = unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{})
		return a.setupInConsole(ctx, pos[0], c)
	}
	if c.any() { // nothing of that is for the page on this computer
		return fail(exitUsage, setupUsage)
	}
	if a.uid != 0 {
		return a.setupAsPerson(ctx)
	}
	r, err := a.setupAsRoot(ctx)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(a.out).Encode(r)
	}
	if r.Connected != "" {
		fmt.Fprintln(a.out, a.t("Dieser Rechner ist schon verbunden: "+r.Connected, "This computer is connected already: "+r.Connected))
		return nil
	}
	fmt.Fprintln(a.out, a.t("Öffne diese Adresse im Browser auf diesem Rechner:", "Open this address in the browser of this computer:"))
	fmt.Fprintln(a.out, "\n  "+r.URL+"\n")
	if r.Any {
		fmt.Fprintln(a.out, a.t("Sie gilt einmal und bis "+r.Until+" Uhr. Es ließ sich nicht feststellen, wer du bist: Auch andere Konten dieses Rechners könnten sie benutzen. Gib sie niemandem.",
			"It works once and until "+r.Until+". It is not known who you are: other accounts of this computer could use it too. Give it to nobody."))
		return nil
	}
	fmt.Fprintln(a.out, a.t("Sie gilt einmal, nur für dein Konto und bis "+r.Until+" Uhr. Von anderen Geräten ist sie nicht erreichbar.",
		"It works once, only for your account and until "+r.Until+". Other devices cannot reach it."))
	return nil
}

// person who called: polkit and sudo name it, else the account that signed in (su -). -1: not known.
func callingUID(getenv func(string) string, loginuid []byte) int {
	for _, k := range []string{"PKEXEC_UID", "SUDO_UID"} {
		if n, err := strconv.ParseUint(getenv(k), 10, 31); err == nil {
			return int(n)
		}
	}
	if n, err := strconv.ParseUint(strings.TrimSpace(string(loginuid)), 10, 31); err == nil {
		return int(n)
	}
	return -1
}

func (a *app) setupAsRoot(ctx context.Context) (*setupAnswer, error) {
	// a page that is open goes on with what it does
	if r, err := a.setupLink(ctx); err == nil {
		return r, nil
	}
	// (cut off after signing in: a page opens once more and goes on from there)
	if a.store.Enrolled() && !a.unfinished(ctx) {
		cfg, err := a.store.LoadAgent()
		if err != nil {
			return nil, fail(exitNotEnrolled, err.Error())
		}
		return &setupAnswer{Connected: cfg.Server}, nil
	}
	if err := a.startHelper(ctx); err != nil {
		return nil, err
	}
	var r *setupAnswer
	err := a.untilHelper(ctx, func() (err error) { r, err = a.setupLink(ctx); return err })
	return r, err
}

func (a *app) startHelper(ctx context.Context) error {
	if fi, err := os.Stat("/run/systemd/system"); err != nil || !fi.IsDir() {
		return fail(exitUsage, a.t("Hier läuft kein systemd. Der Agent braucht es.", "systemd is not running here. The agent needs it."))
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "systemd-run", helperUnit(self, a.lang)...) // #nosec G204 -- fixed program and arguments
	// (called twice at the same moment: the other one started it, it serves both)
	if out, err := cmd.CombinedOutput(); err != nil && a.sys.Systemctl(ctx, "is-active", "--quiet", setupUnit+".service") != nil {
		return fail(exitDaemon, a.t("Die Einrichtungsseite startet nicht: ", "The set-up page does not start: ")+strings.TrimSpace(string(out)))
	}
	return nil
}

// untilHelper asks the helper until it answers: it was just started.
func (a *app) untilHelper(ctx context.Context, ask func() error) error {
	end := time.Now().Add(20 * time.Second)
	for {
		err := ask()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil || time.Now().After(end) {
			return fail(exitDaemon, a.t("Die Einrichtungsseite startet nicht (journalctl -u "+setupUnit+").", "The set-up page does not start (journalctl -u "+setupUnit+")."))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// unfinished: the page signed the computer in, but did not get to the end.
func (a *app) unfinished(ctx context.Context) bool {
	p, err := a.store.LoadPending()
	if err != nil || p == nil {
		return false
	}
	m := &machine{app: *a}
	if m.Server() != p.Server {
		a.store.ClearPending() // it was for another GateControl
		return false
	}
	if s, err := m.Progress(ctx); p.Shared && err == nil && s.Connected && s.Registered {
		a.store.ClearPending() // the tunnel came by itself in the meantime
		return false
	}
	return true
}

func (a *app) setupLink(ctx context.Context) (*setupAnswer, error) {
	var r setupAnswer
	loginuid, _ := os.ReadFile("/proc/self/loginuid")
	err := ctl.Call(ctx, setupSocket(), "link", linkArgs{UID: callingUID(os.Getenv, loginuid), Lang: a.lang}, &r)
	return &r, err
}

// helperUnit: root, because it installs packages and creates an account. It exists only for this run and does not start with
// the computer. (A longer time than the page has: an installation that began is finished.)
func helperUnit(self, lang string) []string {
	return []string{"--quiet", "--collect", "--unit=" + setupUnit, "--description=GateControl agent: set-up page (root helper)",
		"--property=RuntimeMaxSec=2h", "--property=KillMode=mixed", "--property=TimeoutStopSec=2min", "--property=After=network.target", "--property=UMask=0022",
		"--property=LimitCORE=0", // (a dump would hold the setup code or the access)
		"--property=RuntimeDirectory=" + filepath.Base(setupRun), "--property=RuntimeDirectoryMode=0700",
		"--", self, "setup-helper", "--lang", lang}
}

// webUnit: an account that exists only while the page is open, without any rights, that reaches nothing but 127.0.0.1. lan: it
// listens on one address of the home network and reaches nothing but that.
func webUnit(self string, lan *setup.Listen) []string {
	args := []string{"--quiet", "--collect", "--wait", "--pipe", "--unit=" + setupUnit + "-web", "--description=GateControl agent: set-up page"}
	reach := "127.0.0.0/8"
	if lan != nil {
		reach = lan.Net.Masked().String()
	}
	for _, p := range []string{
		"BindsTo=" + setupUnit + ".service", fmt.Sprintf("RuntimeMaxSec=%d", int(setup.Lifetime.Seconds())), "TimeoutStopSec=5s",
		"DynamicUser=yes", "NoNewPrivileges=yes", "CapabilityBoundingSet=", "UMask=0077", "LimitCORE=0", "MemoryMax=256M", "TasksMax=64",
		"ProtectSystem=strict", "ProtectHome=yes", "PrivateTmp=yes", "PrivateDevices=yes", "ProtectKernelModules=yes", "ProtectKernelTunables=yes", "ProtectKernelLogs=yes",
		"ProtectControlGroups=yes", "ProtectClock=yes", "ProtectHostname=yes", "ProtectProc=invisible", "InaccessiblePaths=-/etc/gatecontrol-agent -/var/lib/gatecontrol-agent -/run/gatecontrol-agent",
		"RestrictAddressFamilies=AF_INET", "IPAddressDeny=any", "IPAddressAllow=" + reach,
		"LockPersonality=yes", "MemoryDenyWriteExecute=yes", "RestrictRealtime=yes", "RestrictSUIDSGID=yes", "RestrictNamespaces=yes",
		"SystemCallArchitectures=native", "SystemCallFilter=@system-service", "SystemCallFilter=~@privileged @resources",
	} {
		args = append(args, "--property="+p)
	}
	args = append(args, "--", self, "setup-web")
	if lan != nil {
		args = append(args, "--listen", lan.Addr.String(), "--net", lan.Net.String(), "--until", lan.Until, "--lang", lan.Lang)
	}
	return args
}

func (a *app) setupWeb(ctx context.Context, args []string) error {
	if a.uid == 0 {
		return fail(exitUsage, "setup-web runs without rights, started by setup")
	}
	fs := flag.NewFlagSet("setup-web", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	listen, network := fs.String("listen", "", ""), fs.String("net", "", "")
	until, lang := fs.String("until", "", ""), fs.String("lang", "en", "")
	if err := fs.Parse(args); err != nil {
		return fail(exitUsage, "")
	}
	var lan *setup.Listen
	if *listen != "" {
		addr, err1 := netip.ParseAddrPort(*listen)
		from, err2 := netip.ParsePrefix(*network)
		if _, err := time.Parse("15:04", *until); err != nil || err1 != nil || err2 != nil {
			return fail(exitUsage, "")
		}
		lan = &setup.Listen{Addr: addr, Net: from, Until: *until, Lang: *lang}
	}
	log := logx.New(a.errw, levelOf(os.Getenv("GATECONTROL_AGENT_LOG")), false)
	return setup.ServeWeb(ctx, a.in, a.out, log, lan)
}

// ── the menu entry ──

// setupAsPerson asks for administrator rights with a window (polkit) and opens the browser with the rights of the person.
func (a *app) setupAsPerson(ctx context.Context) error {
	needSudo := fail(exitUsage, a.t("Dafür braucht es root: sudo gatecontrol-agent setup", "This needs root: sudo gatecontrol-agent setup"))
	if _, err := os.Stat(setupWrapper); err != nil || !have("pkexec") {
		return needSudo
	}
	cmd := exec.CommandContext(ctx, "pkexec", setupWrapper, "--json", "--lang", a.lang) // #nosec G204 -- fixed program and arguments
	cmd.Stderr = a.errw
	out, err := cmd.Output()
	var x *exec.ExitError
	if errors.As(err, &x) && (x.ExitCode() == 126 || x.ExitCode() == 127) {
		return needSudo // declined, or nobody who asks
	}
	if err != nil {
		return a.tell(ctx, a.t("Die Einrichtungsseite startet nicht. Versuche es in der Konsole: sudo gatecontrol-agent setup", "The set-up page does not start. Try it in the console: sudo gatecontrol-agent setup"))
	}
	var r setupAnswer
	if err := json.Unmarshal(out, &r); err != nil {
		return err
	}
	page, ok := browserAddress(r)
	if !ok {
		return fail(exitUsage, "")
	}
	for _, b := range [][]string{{"xdg-open"}, {"gio", "open"}, {"x-www-browser"}} {
		if !have(b[0]) {
			continue
		}
		cmd := exec.CommandContext(ctx, b[0], append(b[1:], page)...) // #nosec G204 -- fixed programs, an address put together from checked parts
		if err := cmd.Run(); err == nil {
			return nil
		}
	}
	fmt.Fprintln(a.out, page)
	return a.tell(ctx, a.t("Es wurde kein Browser gefunden.", "No browser was found."))
}

// browserAddress puts the address together anew from its checked parts: the page on 127.0.0.1, or, when the computer is
// connected already (there is nothing to set up here any more), GateControl.
func browserAddress(r setupAnswer) (string, bool) {
	if r.URL == "" {
		server, err := config.NormalizeServer(r.Connected)
		return server + setup.PluginPage, err == nil
	}
	u, err := url.Parse(r.URL)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" {
		return "", false
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 {
		return "", false
	}
	key, err := hex.DecodeString(u.Fragment)
	if err != nil || len(key) != 32 {
		return "", false
	}
	return fmt.Sprintf("http://127.0.0.1:%d/#%x", port, key), true
}

// tell a person who started it from the menu and sees no console.
func (a *app) tell(ctx context.Context, text string) error {
	if have("notify-send") {
		_ = exec.CommandContext(ctx, "notify-send", "--icon=gatecontrol-agent", "GateControl", text).Run() // #nosec G204 -- fixed program, own text
	}
	return fail(exitDaemon, text)
}

// ── what the helper does, with the commands of the agent ──

type machine struct {
	app app
	sys *prepare.System
}

// quiet: a command of the agent without its output; in is its standard input. The reason of a problem becomes the code.
func (m *machine) quiet(in string, f func(a *app) error) error {
	a := m.app
	var out bytes.Buffer
	a.in, a.out, a.errw, a.lang = strings.NewReader(in), io.Discard, &out, "en"
	err := f(&a)
	if err == nil {
		return nil
	}
	var e *exitError
	if errors.As(err, &e) {
		c := &setup.Coded{Code: e.reason, Detail: strings.TrimSpace(out.String() + "\n" + e.msg)}
		if c.Code == "" {
			c.Code = "failed"
		}
		return c
	}
	return &setup.Coded{Code: "failed", Detail: err.Error()}
}

func (m *machine) Enrolled() bool { return m.app.store.Enrolled() }
func (m *machine) Server() string {
	if cfg, err := m.app.store.LoadAgent(); err == nil && m.Enrolled() {
		return cfg.Server
	}
	return ""
}
func (m *machine) Hostname() string { return m.app.sys.Hostname() }
func (m *machine) Version() string  { return version.Version }
func (m *machine) Desktop() string  { return m.app.sys.Detect().DesktopOf("", 0).Kind }
func (m *machine) Check() error     { return m.sys.Check() }
func (m *machine) Firewall() bool   { return m.app.sys.Detect().UFWActive() }

func (m *machine) SavePending(p *config.Pending) error { return m.app.store.SavePending(p) }
func (m *machine) ClearPending()                       { m.app.store.ClearPending() }

func (m *machine) StartService(ctx context.Context) {
	m.app.startService(ctx, "start")
}

func (m *machine) Accounts(uid int) []setup.Account {
	f, err := os.Open("/etc/passwd")
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	return accountsFor(f, uid, isAdmin)
}

// accountsFor: the account of the person, or, when it is not known or root, those of the people of this computer; and always
// the account for maintenance. Never root, a second name of root or an account of the system.
func accountsFor(passwd io.Reader, uid int, admin func(name string) bool) []setup.Account {
	var own, others []setup.Account
	extra := setup.Account{Name: setup.NewAccount, Kind: "new"}
	usable := true
	sc := bufio.NewScanner(passwd)
	for sc.Scan() {
		p := strings.Split(sc.Text(), ":")
		if len(p) != 7 || !sshkeys.ValidName(p[0]) {
			continue
		}
		id, err := strconv.Atoi(p[2])
		if err != nil {
			continue
		}
		if p[0] == setup.NewAccount {
			// it is there already: it is offered as what it is
			extra.Kind, extra.Admin, usable = "other", admin(p[0]), id >= 1000
			continue
		}
		if id < 1000 || id >= 60000 || p[0] == ServiceAccount || strings.HasSuffix(p[6], "/nologin") || strings.HasSuffix(p[6], "/false") || !strings.HasPrefix(p[5], "/") {
			continue
		}
		if id == uid {
			own = append(own, setup.Account{Name: p[0], Kind: "own", Admin: admin(p[0])})
		} else if len(others) < 8 {
			others = append(others, setup.Account{Name: p[0], Kind: "other", Admin: admin(p[0])})
		}
	}
	list := own
	if len(own) == 0 {
		list = others
	}
	if usable {
		list = append(list, extra)
	}
	return list
}

// groups whose members are administrators or can become root
var adminGroups = []string{"root", "sudo", "wheel", "admin", "docker", "lxd", "incus", "incus-admin", "libvirt", "disk", "shadow"}

func isAdmin(name string) bool {
	if u, err := user.Lookup(name); err == nil {
		ids, _ := u.GroupIds()
		for _, id := range ids {
			if g, err := user.LookupGroupId(id); err == nil && slices.Contains(adminGroups, g.Name) {
				return true
			}
		}
	}
	if !have("sudo") {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sudo", "-n", "-l", "-U", name) // #nosec G204 -- fixed program, a checked name
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, _ := cmd.Output()
	return strings.Contains(string(out), " may run ")
}

func (m *machine) Prepare(ctx context.Context, tmux bool) (prepare.Result, func(), error) {
	return m.sys.Prepare(ctx, tmux)
}

func (m *machine) Probe(ctx context.Context, server string) error {
	err := api.Probe(ctx, server)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, api.ErrNoGateControl):
		return &setup.Coded{Code: "no_gatecontrol"}
	}
	return &setup.Coded{Code: api.NetworkCode(err), Detail: err.Error()}
}

func (m *machine) client(server string) *api.Client {
	return api.New(server, "", api.Fingerprint("/etc/machine-id"))
}

func (m *machine) StartPairing(ctx context.Context, o setup.Order, a setup.Account) (*api.Pairing, error) {
	p, err := m.client(o.Server).PairStart(ctx, api.PairRequest{Name: o.Name, Account: o.Account, Tmux: o.Tmux, Desktop: o.Desktop,
		System: setup.SystemName(m.app.sys.Detect().PrettyName()), NewAccount: a.Kind == "new", Admin: a.Admin})
	return p, pairError(err)
}

func (m *machine) PollPairing(ctx context.Context, server string, p *api.Pairing) (*api.PairAnswer, error) {
	a, err := m.client(server).PairPoll(ctx, p)
	return a, pairError(err)
}

// pairError gives an error a code of the page.
func pairError(err error) error {
	var e *api.Error
	switch {
	case err == nil, errors.Is(err, api.ErrNoPairing):
		return err
	case !errors.As(err, &e):
		return &setup.Coded{Code: api.NetworkCode(err), Detail: err.Error()}
	}
	code := "pair_failed"
	switch {
	case e.Code == "invalid" && e.Field == "name":
		code = "name_invalid"
	case e.Code == "invalid" && e.Field == "account":
		code = "account_invalid"
	case e.Code == "invalid_or_expired":
		code = "pair_expired"
	case e.Code == "forbidden", e.Code == "limit_reached", e.Code == "slow_down":
		code = e.Code
	case e.Status == http.StatusTooManyRequests, e.Status == http.StatusServiceUnavailable:
		code = "pair_busy"
	}
	return &setup.Coded{Code: code, Detail: e.Error()}
}

func (m *machine) Enroll(ctx context.Context, server, code, name string) error {
	return m.quiet(code+"\n", func(a *app) error { return a.enroll(ctx, []string{server, "--code-stdin", "--name=" + name}) })
}

func (m *machine) CreateAccount(ctx context.Context, name string) error {
	return m.quiet("", func(a *app) error { return a.accountCreate(ctx, []string{name}) })
}

func (m *machine) ShareSSH(ctx context.Context, account string, tmux bool) error {
	return m.share(ctx, "ssh", "--as", account, "--tmux="+strconv.FormatBool(tmux))
}

func (m *machine) ShareDesktop(ctx context.Context) error { return m.share(ctx, "desktop") }

// share: the service needs a moment after its start.
func (m *machine) share(ctx context.Context, args ...string) error {
	for i := 0; ; i++ {
		if m.app.sys.ShuttingDown(ctx) {
			return &setup.Coded{Code: "share_failed", Detail: "the computer shuts down"} // the next run makes up for it
		}
		err := m.quiet("", func(a *app) error { return a.share(ctx, args) })
		var c *setup.Coded
		if err == nil || i == 7 || (errors.As(err, &c) && slices.Contains([]string{"no_share_right", "http_401", "http_404", "not_running"}, c.Code)) {
			if c != nil && c.Code == "failed" {
				c.Code = "share_failed"
			}
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(2 * time.Second):
		}
	}
}

func (m *machine) Progress(ctx context.Context) (setup.Progress, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var s agent.Status
	if err := ctl.Call(ctx, m.app.store.P.Socket(), "status", nil, &s); err != nil {
		return setup.Progress{}, err
	}
	return setup.Progress{Connected: s.VPN.Connected, VPNProblem: s.VPN.Problem, Registered: s.Registered, Problem: s.Problem,
		Open: s.ShareMode == "open" && s.AllowOpen, Address: s.VPN.Address}, nil
}
