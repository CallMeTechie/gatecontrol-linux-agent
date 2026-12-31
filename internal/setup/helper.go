package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/api"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/prepare"
)

// NewAccount is the account the page offers to create: no password, no administrator rights.
const NewAccount = "gcwartung"

// PluginPage is where the button at the end goes.
const PluginPage = "/plugins/gatecontrol-remote"

// Coded is an error with a code of the table of problems; Detail goes into "copy details".
type Coded struct{ Code, Detail string }

func (e *Coded) Error() string { return strings.TrimSpace(e.Code + " " + e.Detail) }

// Progress of the service after signing in.
type Progress struct {
	Connected  bool   // the tunnel stands
	VPNProblem string // dns | interface | connecting | no_handshake
	Registered bool
	Problem    string // why not
	Open       bool   // permitted people connect without a code
	Address    string
}

// Machine is what the helper does to the computer. The commands of the agent do the work (cmd/gatecontrol-agent).
type Machine interface {
	Enrolled() bool
	Server() string // the GateControl this computer is signed in to
	Hostname() string
	// Accounts the page may offer to the person with this uid (-1: not known), never root or an account of the system.
	Accounts(uid int) []Account
	Desktop() string
	Check() error
	Prepare(ctx context.Context, tmux bool) (prepare.Result, func(), error)
	Probe(ctx context.Context, server string) error
	// StartPairing asks GateControl for a code to confirm. api.ErrNoPairing: it does not know that yet.
	StartPairing(ctx context.Context, o Order, a Account) (*api.Pairing, error)
	PollPairing(ctx context.Context, server string, p *api.Pairing) (*api.PairAnswer, error)
	Enroll(ctx context.Context, server, code, name string) error
	// what is left to do after signing in, kept on disk
	SavePending(p *config.Pending) error
	ClearPending()
	StartService(ctx context.Context)
	CreateAccount(ctx context.Context, name string) error
	ShareSSH(ctx context.Context, account string, tmux bool) error
	ShareDesktop(ctx context.Context) error
	Firewall() bool // ufw is on
	Progress(ctx context.Context) (Progress, error)
	Version() string
}

// Helper is the root part.
type Helper struct {
	Machine Machine
	Log     *slog.Logger
	Lang    string
	Until   time.Time

	// how long the page waits for the tunnel and the sign-in before it says that something is wrong (tests shorten it)
	Patience, Tick time.Duration
	// how long signing in and the share go on after a stop: well below TimeoutStopSec of the unit (cmd/gatecontrol-agent,
	// helperUnit), also when the last call takes a minute
	Lingering time.Duration

	part *part // the web part that is open, nil: none

	mu      sync.Mutex
	uid     int
	state   State
	order   Order // without the code
	stage   int
	busy    bool
	again   chan struct{}
	details []string
	notes   []string
	seen    chan struct{}
	wg      sync.WaitGroup
	pairs   pairs
}

// part is one web part.
type part struct {
	wire *wire
	port chan int
	lan  *LAN // nil: on this computer only
}

// NewHelper for the page of the person with this uid.
func NewHelper(m Machine, log *slog.Logger, lang string, uid int, until time.Time) *Helper {
	return &Helper{Machine: m, Log: log, Lang: lang, Until: until, Patience: 30 * time.Second, Tick: time.Second, Lingering: 25 * time.Second, uid: uid,
		again: make(chan struct{}, 1), seen: make(chan struct{}), state: State{Phase: PhaseIdle}}
}

// Serve answers a web part until it is gone. lan: it is open in the network, with less to do (nil: only on this computer).
func (h *Helper) Serve(ctx context.Context, in io.Reader, out io.Writer, lan *LAN) {
	p := &part{wire: newWire(in, out), port: make(chan int, 1), lan: lan}
	h.mu.Lock()
	h.part = p
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		if h.part == p {
			h.part = nil
		}
		h.mu.Unlock()
	}()
	port, questions := false, make(chan struct{}, 8)
	for {
		m, err := p.wire.receive()
		if err != nil {
			return
		}
		switch {
		case m.Port > 0 && m.Port < 65536 && !port:
			port = true
			p.port <- m.Port
		case m.Op == OpSeen:
			h.MarkSeen()
		case m.ID > 0:
			questions <- struct{}{} // a few at a time
			go func() {
				defer func() { <-questions }()
				r := message{ID: m.ID}
				v, err := h.answer(ctx, lan, m.Op, m.Args)
				if err != nil {
					r.Error = err.Error()
				} else {
					r.Data, _ = json.Marshal(v)
				}
				_ = p.wire.send(r)
			}()
		}
	}
}

// MarkSeen: whoever asks has shown the end.
func (h *Helper) MarkSeen() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.state.Phase == PhaseDone {
		select {
		case <-h.seen:
		default:
			close(h.seen)
		}
	}
}

// Again does not wait for the next try.
func (h *Helper) Again() {
	select {
	case h.again <- struct{}{}:
	default:
	}
}

// Language of the person.
func (h *Helper) Language() string { h.mu.Lock(); defer h.mu.Unlock(); return h.Lang }

// Seen is closed when the browser has shown the end.
func (h *Helper) Seen() <-chan struct{} { return h.seen }

// Wait until nothing is being done to the computer any more.
func (h *Helper) Wait() { h.wg.Wait() }

// Settled: nothing more is changed at the computer, at most the tunnel is still awaited.
func (h *Helper) Settled() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.busy || h.stage >= stageVPN
}

// Busy: something is being done to the computer, or the tunnel is awaited.
func (h *Helper) Busy() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.busy }

// Done: the computer is connected.
func (h *Helper) Done() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.state.Phase == PhaseDone }

// Ready waits for the port of the web part (one that was just started) → its number.
func (h *Helper) Ready(ctx context.Context) (int, error) {
	t := time.NewTicker(20 * time.Millisecond)
	defer t.Stop()
	for {
		h.mu.Lock()
		p := h.part
		h.mu.Unlock()
		if p != nil {
			select {
			case n := <-p.port:
				p.port <- n
				return n, nil
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}
		select {
		case <-t.C:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
}

// Person at the computer: whose accounts are offered, and the language.
func (h *Helper) Person(uid int, lang string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.uid = uid
	if lang == "de" || lang == "en" {
		h.Lang = lang
	}
}

// Link makes a new key for the browser of this person → the address to open. An older key ends.
func (h *Helper) Link(ctx context.Context, uid int, lang string) (string, error) {
	port, err := h.Ready(ctx)
	if err != nil {
		return "", err
	}
	h.Person(uid, lang)
	key := token()
	sum := sha256.Sum256([]byte(key))
	h.mu.Lock()
	o, p := open{KeySum: hex.EncodeToString(sum[:]), UID: uid, Lang: h.Lang}, h.part
	h.mu.Unlock()
	if p == nil || p.lan != nil {
		return "", errors.New("no page")
	}
	if err := p.wire.send(message{Open: &o}); err != nil {
		return "", err
	}
	return fmt.Sprintf("http://127.0.0.1:%d/#%s", port, key), nil
}

func (h *Helper) answer(ctx context.Context, lan *LAN, op string, args json.RawMessage) (any, error) {
	if op == OpPIN {
		var a struct {
			PIN string `json:"pin"`
		}
		if lan == nil || json.Unmarshal(args, &a) != nil {
			return nil, errors.New("invalid")
		}
		return lan.try(a.PIN)
	}
	if lan != nil && (!lan.isOpen() || op == OpConnect || op == OpProbe) {
		return nil, errors.New("not_here")
	}
	switch op {
	case OpInfo:
		h.mu.Lock()
		uid := h.uid
		h.mu.Unlock()
		i := Info{Name: h.Machine.Hostname(), Accounts: h.Machine.Accounts(uid), Desktop: h.Machine.Desktop(), Until: h.Until}
		if lan != nil {
			i.LAN, i.Server, i.Until = true, lan.Server, lan.Until
		} else {
			i.AnyAccount = uid < 0
		}
		return i, nil
	case OpName:
		var n struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(args, &n) != nil {
			return nil, errors.New("invalid")
		}
		if !ValidName(cleanName(n.Name)) {
			return probeAnswer{Problem: h.problem("name_invalid")}, nil
		}
		return probeAnswer{Found: true}, nil
	case OpPair:
		var o Order
		if json.Unmarshal(args, &o) != nil {
			return nil, errors.New("invalid")
		}
		if lan != nil {
			o.Server = lan.Server // whatever the page says
		}
		more := func() bool { return true }
		if lan != nil {
			// a choice that does not work is only said to the page: the code that waits stays (anybody who read the PIN along could
			// end it otherwise, as often as they like)
			x := o
			if _, wrong := h.checked(&x); wrong != "" {
				return State{Phase: PhaseFailed, Problem: h.problem(wrong)}, nil
			}
			more = lan.another
		}
		if err := h.pair(ctx, o, more); err != nil {
			return nil, err
		}
		return h.State(), nil
	case OpProbe:
		var p Probe
		if json.Unmarshal(args, &p) != nil {
			return nil, errors.New("invalid")
		}
		return h.probe(ctx, p.Server), nil
	case OpConnect:
		var o Order
		if json.Unmarshal(args, &o) != nil {
			return nil, errors.New("invalid")
		}
		if err := h.Connect(ctx, o); err != nil {
			return nil, err
		}
		return h.State(), nil
	case OpAgain:
		h.Again()
		return h.State(), nil
	case OpState:
		return h.State(), nil
	}
	return nil, errors.New("unknown")
}

// State for the page.
func (h *Helper) State() State {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.state
	s.Steps = append([]Step(nil), s.Steps...)
	s.SignedIn = h.stage >= stageShare
	s.Paired = s.Phase != PhaseIdle && h.pairs.used
	s.NoPairing = h.pairs.none
	if s.Problem != nil {
		s.Details = strings.Join(h.details, "\n")
	}
	return s
}

type probeAnswer struct {
	Found   bool     `json:"found"`
	Server  string   `json:"server,omitempty"`
	Problem *Problem `json:"problem,omitempty"`
}

func (h *Helper) probe(ctx context.Context, server string) probeAnswer {
	s, err := config.NormalizeServer(server)
	if err != nil || len(s) > 260 {
		return probeAnswer{Problem: h.problem("server_invalid")}
	}
	if err := h.Machine.Probe(ctx, s); err != nil {
		return probeAnswer{Problem: h.problem(codeOf(err))}
	}
	return probeAnswer{Found: true, Server: s}
}

func codeOf(err error) string {
	var c *Coded
	var p *prepare.Error
	switch {
	case errors.As(err, &c):
		return c.Code
	case errors.As(err, &p):
		return p.Code
	}
	return "failed"
}

// ── connecting ──

const (
	stageCheck = iota
	stageReach
	stagePrepare
	stageEnroll
	stageShare // from here on the code is used
	stageVPN
	stageRegister
)

// refuse an order before anything was done.
func (h *Helper) refuse(code string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.busy || h.stage >= stageShare {
		return errors.New("busy")
	}
	h.pairs.stop()
	h.state = State{Phase: PhaseFailed, Problem: h.problem(code)}
	h.details = nil
	return nil
}

// checked puts an order in order → its account; code: what is wrong with it.
func (h *Helper) checked(o *Order) (a Account, code string) {
	o.Name = cleanName(o.Name)
	if !ValidName(o.Name) {
		return a, "name_invalid"
	}
	h.mu.Lock()
	uid := h.uid
	h.mu.Unlock()
	for _, x := range h.Machine.Accounts(uid) {
		if x.Name == o.Account {
			a = x
		}
	}
	if a.Name == "" {
		return a, "account_invalid"
	}
	server, err := config.NormalizeServer(o.Server)
	if err != nil || len(server) > 260 {
		return a, "server_invalid"
	}
	if h.Machine.Enrolled() {
		return a, "connected_already"
	}
	o.Server = server
	o.Desktop = o.Desktop && h.Machine.Desktop() != ""
	return a, ""
}

// Connect with a code that was typed in. It is only handed on, never kept.
func (h *Helper) Connect(ctx context.Context, o Order) error {
	_, wrong := h.checked(&o)
	code, ok := NormalizeCode(o.Code)
	if wrong == "" && !ok {
		wrong = "code_invalid"
	}
	if wrong != "" {
		return h.refuse(wrong)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.busy || h.stage >= stageShare {
		return errors.New("busy")
	}
	h.pairs.stop()
	h.pairs.used = false
	h.begin(ctx, o, code)
	return nil
}

// begin the work (h.mu is held).
func (h *Helper) begin(ctx context.Context, o Order, code string) {
	o.Code = ""
	h.busy, h.order, h.stage, h.notes = true, o, stageCheck, nil
	h.details = []string{"gatecontrol-agent " + h.Machine.Version(), "GateControl: " + o.Server, h.t("Konto: ", "Account: ") + o.Account}
	h.state = State{Phase: PhaseWorking, Steps: h.steps()}
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		defer h.idle()
		if h.untilSignedIn(ctx, code) {
			h.afterwards(ctx, false)
		}
	}()
}

func (h *Helper) steps() []Step {
	code := h.t("Code einlösen", "Redeem the code")
	if h.pairs.used {
		code = h.t("In GateControl bestätigt", "Confirmed in GateControl")
	}
	return []Step{
		{ID: "reach", Title: h.t("GateControl ist erreichbar", "GateControl can be reached")},
		{ID: "prepare", Title: h.t("Rechner vorbereiten", "Prepare the computer")},
		{ID: "code", Title: code},
		{ID: "ssh", Title: h.t("Terminalzugang einrichten", "Set terminal access up")},
		{ID: "vpn", Title: h.t("Sichere Verbindung aufbauen", "Build the secure connection")},
		{ID: "register", Title: h.t("In GateControl anmelden", "Sign in to GateControl")},
	}
}

// Resume goes on with a set-up that was cut off after signing in: nothing is asked again, nothing chosen again.
func (h *Helper) Resume(ctx context.Context, p *config.Pending) {
	h.mu.Lock()
	h.busy, h.stage = true, stageShare
	h.order = Order{Name: p.Name, Account: p.Account, Tmux: p.Tmux, Desktop: p.Desktop, Server: p.Server}
	h.details = []string{"gatecontrol-agent " + h.Machine.Version(), "GateControl: " + p.Server, h.t("Konto: ", "Account: ") + p.Account}
	h.state = State{Phase: PhaseWorking, Steps: h.steps()}
	h.mu.Unlock()
	h.step("reach", "ok", "", "")
	h.step("prepare", "ok", h.t("Rechner ist vorbereitet", "The computer is prepared"), "")
	h.step("code", "ok", h.t("Code angenommen", "Code accepted"), "")
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		defer h.idle()
		h.Machine.StartService(ctx)
		h.afterwards(ctx, p.Shared)
	}()
}

func (h *Helper) idle() { h.mu.Lock(); h.busy = false; h.mu.Unlock() }

func (h *Helper) step(id, state, title, text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.state.Steps {
		if s := &h.state.Steps[i]; s.ID == id {
			s.State, s.Text = state, text
			if title != "" {
				s.Title = title
			}
		}
	}
}

func (h *Helper) setStage(n int) {
	h.mu.Lock()
	h.stage = n
	h.mu.Unlock()
}

// fail shows a problem at the running step.
func (h *Helper) fail(id string, err error) {
	code := codeOf(err)
	h.Log.Warn("set-up stopped", "step", id, "code", code)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.Phase, h.state.Problem = PhaseFailed, h.problem(code)
	h.details = append(h.details, time.Now().Format(time.RFC3339)+" "+id+": "+clip(err.Error(), 4000))
	for i := range h.state.Steps {
		if s := &h.state.Steps[i]; s.ID == id {
			s.State, s.Text = "bad", ""
			if id == "vpn" {
				s.Title, s.Text = h.t("Sichere Verbindung", "Secure connection"), h.t("GateControl antwortet nicht auf dem VPN-Weg", "GateControl does not answer on the VPN path")
			}
		}
	}
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return "…" + string(r[len(r)-n:])
	}
	return s
}

// afterwards: nothing needs the code any more. A problem is tried again, by itself or with the button, and when this run ends
// the next one goes on here (Resume).
func (h *Helper) afterwards(ctx context.Context, shared bool) {
	if shared {
		h.step("ssh", "ok", h.t("Terminalzugang eingerichtet", "Terminal access is set up"), "")
	} else if !h.share(ctx) {
		return
	}
	if h.watch(ctx) {
		h.finish(ctx)
	}
}

func (h *Helper) savePending(shared bool) error {
	h.mu.Lock()
	o := h.order
	h.mu.Unlock()
	return h.Machine.SavePending(&config.Pending{Server: o.Server, Name: o.Name, Account: o.Account, Tmux: o.Tmux, Desktop: o.Desktop, Shared: shared})
}

func (h *Helper) untilSignedIn(ctx context.Context, code string) bool {
	o := h.order
	h.step("reach", "run", "", "")
	if err := h.Machine.Check(); err != nil {
		h.step("reach", "", "", "")
		h.fail("prepare", err)
		return false
	}
	h.setStage(stageReach)
	if err := h.Machine.Probe(ctx, o.Server); err != nil {
		h.fail("reach", err)
		return false
	}
	h.step("reach", "ok", "", "")

	h.setStage(stagePrepare)
	h.step("prepare", "run", "", h.t("installiert, was fehlt, das kann ein paar Minuten dauern", "installing what is missing, this can take a few minutes"))
	r, undo, err := h.Machine.Prepare(ctx, o.Tmux)
	if err != nil {
		undo()
		h.fail("prepare", err)
		return false
	}
	h.step("prepare", "ok", h.t("Rechner ist vorbereitet", "The computer is prepared"), "")

	h.setStage(stageEnroll)
	h.step("code", "run", "", "")
	if ctx.Err() != nil {
		undo()
		h.fail("code", ctx.Err())
		return false
	}
	if err := h.savePending(false); err != nil {
		undo()
		h.fail("code", err)
		return false
	}
	// signing in and the share belong together: a stop that comes now waits for both, but not for long (Resume does the rest)
	long, end := h.linger(ctx)
	defer end()
	if err := h.Machine.Enroll(long, o.Server, code, o.Name); err != nil {
		undo() // as before: nobody can sign in over SSH
		h.Machine.ClearPending()
		h.forget(codeOf(err))
		h.fail("code", err)
		return false
	}
	h.forget("")
	accepted := h.t("Code angenommen", "Code accepted")
	if h.wasPaired() {
		accepted = h.t("In GateControl bestätigt", "Confirmed in GateControl")
	}
	h.step("code", "ok", accepted, "")
	h.Log.Info("signed in", "server", o.Server)
	h.setStage(stageShare)
	if r.FreshSSH {
		h.note("", h.t("nur mit Schlüssel, nicht mit Passwort", "with a key only, never a password"))
	}
	if r.OtherSSH {
		h.note(h.t("SSH lauscht hier nicht auf Port 22. GateControl verbindet sich aber mit Port 22.", "SSH does not listen on port 22 here, but GateControl connects to port 22."), "")
	}
	if h.Machine.Firewall() {
		h.note(h.t("Die Firewall ufw ist an. Kommt keine Verbindung zustande, hilft: sudo ufw allow in on wg-gc", "The firewall ufw is on. If no connection comes about: sudo ufw allow in on wg-gc"), "")
	}
	return true
}

// note keeps a hint for the end, or the words below the step of the terminal.
func (h *Helper) note(hint, ssh string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if hint != "" {
		h.notes = append(h.notes, hint)
	}
	for i := range h.state.Steps {
		if ssh != "" && h.state.Steps[i].ID == "ssh" {
			h.state.Steps[i].Text = ssh
		}
	}
}

func (h *Helper) sshText() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.state.Steps {
		if s.ID == "ssh" {
			return s.Text
		}
	}
	return ""
}

// wait for the button or the time. false: the end.
func (h *Helper) pause(ctx context.Context, d time.Duration) (pressed, ok bool) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-h.again:
		return true, true
	case <-t.C:
		return false, true
	case <-ctx.Done():
		return false, false
	}
}

// linger goes on for a moment when ctx ends.
func (h *Helper) linger(ctx context.Context) (context.Context, context.CancelFunc) {
	long, end := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(h.Lingering, end) })
	return long, func() { stop(); end() }
}

func (h *Helper) share(ctx context.Context) bool {
	long, end := h.linger(ctx)
	defer end()
	o, text := h.order, h.sshText()
	if text == "" {
		text = h.t("GateControl meldet sich mit einem Schlüssel an", "GateControl signs in with a key")
	}
	for {
		h.resume()
		h.step("ssh", "run", "", text)
		err := h.shareOnce(long, o)
		if err == nil {
			h.step("ssh", "ok", h.t("Terminalzugang eingerichtet", "Terminal access is set up"), text)
			break
		}
		h.fail("ssh", err)
		if codeOf(err) == "other_server" {
			return false
		}
		if _, ok := h.pause(ctx, 30*h.Tick); !ok {
			return false
		}
	}
	if o.Desktop {
		if err := h.Machine.ShareDesktop(long); err != nil {
			h.note(h.t("Der Desktop ist nicht freigegeben. Alles andere ist eingerichtet.", "The desktop is not shared. Everything else is set up."), "")
			h.mu.Lock()
			h.order.Desktop = false
			h.mu.Unlock()
		}
	}
	if err := h.savePending(true); err != nil {
		h.Log.Warn("not noted that the share is done", "err", err)
	}
	return true
}

func (h *Helper) shareOnce(ctx context.Context, o Order) error {
	// signed in somewhere else by hand in the meantime: what was chosen here was for this one
	if h.Machine.Server() != o.Server {
		h.Machine.ClearPending()
		return &Coded{"other_server", h.Machine.Server()}
	}
	if o.Account == NewAccount {
		if err := h.Machine.CreateAccount(ctx, NewAccount); err != nil {
			return &Coded{"account_failed", err.Error()}
		}
	}
	return h.Machine.ShareSSH(ctx, o.Account, o.Tmux)
}

// resume: working again.
func (h *Helper) resume() {
	h.mu.Lock()
	h.state.Phase, h.state.Problem = PhaseWorking, nil
	h.mu.Unlock()
}

// watch until the tunnel stands and GateControl has the computer. After Patience it says what is wrong and goes on looking.
func (h *Helper) watch(ctx context.Context) bool {
	h.setStage(stageVPN)
	h.step("vpn", "run", h.t("Sichere Verbindung wird aufgebaut", "The secure connection is being built"), h.t("dauert meist nur ein paar Sekunden", "mostly takes only a few seconds"))
	since, vpn, failed := time.Now(), false, false
	for {
		p, err := h.Machine.Progress(ctx)
		if err == nil && p.Connected && !vpn {
			vpn = true
			if failed {
				h.resume()
			}
			since, failed = time.Now(), false
			h.step("vpn", "ok", h.t("Sichere Verbindung steht", "The secure connection stands"), p.Address)
			h.setStage(stageRegister)
			h.step("register", "run", "", "")
		}
		if err == nil && vpn && p.Registered {
			h.step("register", "ok", h.t("In GateControl angemeldet", "Signed in to GateControl"), "")
			return true
		}
		if !failed && time.Since(since) > h.Patience {
			failed = true
			h.fail(stuck(vpn, p, err))
		}
		pressed, ok := h.pause(ctx, h.Tick)
		if !ok {
			return false
		}
		if pressed && failed {
			since, failed = time.Now(), false
			h.resume()
			if vpn {
				h.step("register", "run", "", "")
			} else {
				h.step("vpn", "run", h.t("Sichere Verbindung wird aufgebaut", "The secure connection is being built"), "")
			}
		}
	}
}

func stuck(vpn bool, p Progress, err error) (string, error) {
	detail := "vpn: " + p.VPNProblem + " · " + p.Problem
	if err != nil {
		detail += " · " + err.Error()
	}
	switch {
	case !vpn && p.VPNProblem == "dns":
		return "vpn", &Coded{"vpn_dns", detail}
	case !vpn:
		return "vpn", &Coded{"vpn", detail}
	}
	if _, ok := problems[p.Problem]; ok {
		return "register", &Coded{p.Problem, detail}
	}
	return "register", &Coded{"register", detail}
}

func (h *Helper) finish(ctx context.Context) {
	p, _ := h.Machine.Progress(ctx)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state.Phase, h.state.Problem = PhaseDone, nil
	h.state.Result = &Result{Name: h.order.Name, Account: h.order.Account, Desktop: h.order.Desktop, Open: p.Open, URL: h.order.Server + PluginPage, Notes: h.notes}
	h.Machine.ClearPending()
	h.Log.Info("the computer is connected")
}

// NormalizeCode accepts the code as typed (lower case, spaces, no dashes).
func NormalizeCode(s string) (string, bool) {
	if len(s) > 64 {
		return "", false
	}
	k := strings.ToUpper(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == '-' || r == '–' {
			return -1
		}
		return r
	}, s))
	if len(k) != 16 || strings.Trim(k, "0123456789ABCDEF") != "" {
		return "", false
	}
	return k[0:4] + "-" + k[4:8] + "-" + k[8:12] + "-" + k[12:16], true
}
