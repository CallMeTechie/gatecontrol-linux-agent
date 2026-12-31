package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/api"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/prepare"
)

const testCode = "7F3A-91C2-0B5D-E448"

// box is a computer that does what the test says.
type box struct {
	mu       sync.Mutex
	did      []string
	enrolled bool
	undone   bool
	fresh    bool
	errs     map[string]error // step → error, once
	progress Progress
	block    chan struct{}
	pending  *config.Pending
	inEnroll func()
	// signed in by hand to another GateControl
	elsewhere bool
	inShare   func(ctx context.Context) error
	// confirming: the answers one after the other, the last one stays
	asked   []Order
	noPair  error
	answers []pairReply
}

type pairReply struct {
	a   api.PairAnswer
	err error
}

func (b *box) StartPairing(_ context.Context, o Order, _ Account) (*api.Pairing, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.asked = append(b.asked, o)
	if b.noPair != nil {
		return nil, b.noPair
	}
	return &api.Pairing{ID: "id", Secret: "geheim", Code: fmt.Sprintf("K7QM-4RX%d", len(b.asked)+1), Interval: 3, Link: "https://gate.example.com/login?returnTo=%2Frechner-verbinden"}, nil
}

func (b *box) PollPairing(context.Context, string, *api.Pairing) (*api.PairAnswer, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.answers) == 0 {
		return &api.PairAnswer{Status: "pending"}, nil
	}
	r := b.answers[0]
	if len(b.answers) > 1 {
		b.answers = b.answers[1:]
	}
	return &r.a, r.err
}

func (b *box) reply(r ...pairReply) { b.mu.Lock(); b.answers = r; b.mu.Unlock() }

func (b *box) do(s string, key string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.did = append(b.did, s)
	err := b.errs[key]
	delete(b.errs, key)
	return err
}
func (b *box) all() string    { b.mu.Lock(); defer b.mu.Unlock(); return strings.Join(b.did, " | ") }
func (b *box) Enrolled() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.enrolled }
func (b *box) Server() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.enrolled {
		return ""
	}
	return "https://" + map[bool]string{true: "other", false: "gate"}[b.elsewhere] + ".example.com"
}
func (b *box) Hostname() string { return "debian-werkstatt" }
func (b *box) Accounts(int) []Account {
	return []Account{{Name: "demo", Kind: "own", Admin: true}, {Name: NewAccount, Kind: "new"}}
}
func (b *box) Desktop() string { return "" }
func (b *box) Check() error    { return b.do("check", "check") }
func (b *box) Prepare(context.Context, bool) (prepare.Result, func(), error) {
	if b.block != nil {
		<-b.block
	}
	err := b.do("prepare", "prepare")
	return prepare.Result{FreshSSH: b.fresh}, func() { b.mu.Lock(); b.undone = true; b.mu.Unlock() }, err
}
func (b *box) Probe(_ context.Context, s string) error { return b.do("probe "+s, "probe") }
func (b *box) Enroll(ctx context.Context, s, c, n string) error {
	if b.left() == nil {
		return errors.New("nothing noted before the code is used")
	}
	if b.inEnroll != nil {
		b.inEnroll()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	err := b.do("enroll "+s+" "+c+" "+n, "enroll")
	if err == nil {
		b.mu.Lock()
		b.enrolled = true
		b.mu.Unlock()
	}
	return err
}
func (b *box) SavePending(p *config.Pending) error {
	b.mu.Lock()
	b.pending = p
	b.mu.Unlock()
	return nil
}
func (b *box) ClearPending()                                   { b.mu.Lock(); b.pending = nil; b.mu.Unlock() }
func (b *box) left() *config.Pending                           { b.mu.Lock(); defer b.mu.Unlock(); return b.pending }
func (b *box) StartService(context.Context)                    { _ = b.do("service", "service") }
func (b *box) CreateAccount(_ context.Context, n string) error { return b.do("account "+n, "account") }
func (b *box) ShareSSH(ctx context.Context, n string, _ bool) error {
	if b.inShare != nil {
		if err := b.inShare(ctx); err != nil {
			return err
		}
	}
	return b.do("ssh "+n, "ssh")
}
func (b *box) ShareDesktop(context.Context) error { return b.do("desktop", "desktop") }
func (b *box) Firewall() bool                     { return false }
func (b *box) Version() string                    { return "test" }
func (b *box) Progress(context.Context) (Progress, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.progress, nil
}
func (b *box) set(p Progress) { b.mu.Lock(); b.progress = p; b.mu.Unlock() }

type rig struct {
	t      *testing.T
	b      *box
	h      *Helper
	log    *bytes.Buffer
	base   string
	key    string
	closed chan struct{}
}

func start(t *testing.T, b *box) *rig {
	r := opened(t, b, nil, nil)
	r.link(os.Getuid())
	return r
}

func opened(t *testing.T, b *box, lan *LAN, listen *Listen) *rig {
	if b.errs == nil {
		b.errs = map[string]error{}
	}
	r := &rig{t: t, b: b, log: &bytes.Buffer{}, closed: make(chan struct{})}
	log := slog.New(slog.NewTextHandler(r.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.h = NewHelper(b, log, "de", -1, time.Now().Add(Lifetime))
	r.h.Patience, r.h.Tick = 60*time.Millisecond, 5*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	webIn, toWeb := io.Pipe()
	fromWeb, webOut := io.Pipe()
	go r.h.Serve(ctx, fromWeb, toWeb, lan)
	go func() { _ = ServeWeb(ctx, webIn, webOut, log, listen); _ = webOut.Close(); close(r.closed) }()
	t.Cleanup(func() { cancel(); _ = toWeb.Close(); <-r.closed; r.h.Wait() })
	return r
}

func (r *rig) link(uid int) {
	r.t.Helper()
	u, err := r.h.Link(context.Background(), uid, "de")
	if err != nil {
		r.t.Fatal(err)
	}
	m := regexp.MustCompile(`^(http://127\.0\.0\.1:\d+)/#([0-9a-f]{64})$`).FindStringSubmatch(u)
	if m == nil {
		r.t.Fatal(u)
	}
	r.base, r.key = m[1], m[2]
	time.Sleep(20 * time.Millisecond) // the web part reads it
}

type browser struct {
	r       *rig
	c       *http.Client
	session string
}

func (r *rig) browser() *browser {
	return &browser{r, &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}, "none"}
}

// do sends what the page sends; change bends it.
func (b *browser) do(method, path string, body any, change func(*http.Request)) (int, map[string]any, http.Header) {
	b.r.t.Helper()
	var rd io.Reader
	if body != nil {
		j, _ := json.Marshal(body)
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, b.r.base+path, rd)
	req.Header.Set(ownHeader, b.session)
	if method == http.MethodPost {
		req.Header.Set("Origin", b.r.base)
		req.Header.Set("Content-Type", "application/json")
	}
	if change != nil {
		change(req)
	}
	res, err := b.c.Do(req)
	if err != nil {
		return 0, nil, nil
	}
	defer res.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(res.Body).Decode(&m)
	return res.StatusCode, m, res.Header
}

func (b *browser) in() *browser {
	b.r.t.Helper()
	s, m, h := b.do("POST", "/api/open", map[string]string{"key": b.r.key}, nil)
	if s != 200 || len(h.Values("Set-Cookie")) > 0 {
		b.r.t.Fatalf("not let in: %d %v", s, h)
	}
	b.session = m["data"].(map[string]any)["session"].(string)
	return b
}

func order(change func(o *Order)) Order {
	o := Order{Name: "debian-werkstatt", Account: "demo", Tmux: true, Server: "gate.example.com", Code: strings.ToLower(testCode)}
	if change != nil {
		change(&o)
	}
	return o
}

// until the state fits
func (b *browser) until(what string, f func(s State) bool) State {
	b.r.t.Helper()
	for range 400 {
		s := b.r.h.State()
		if f(s) {
			return s
		}
		time.Sleep(5 * time.Millisecond)
	}
	b.r.t.Fatalf("never: %s (%+v, %s)", what, b.r.h.State(), b.r.b.all())
	return State{}
}

func TestConnects(t *testing.T) {
	b := &box{fresh: true, progress: Progress{Connected: true, Registered: true, Open: true}}
	r := start(t, b)
	p := r.browser().in()
	if s, m, _ := p.do("GET", "/api/info", nil, nil); s != 200 || m["data"].(map[string]any)["name"] != "debian-werkstatt" {
		t.Fatal(s, m)
	}
	if s, _, _ := p.do("POST", "/api/connect", order(nil), nil); s != 200 {
		t.Fatal(s)
	}
	p.until("done", func(s State) bool { return s.Phase == PhaseDone })
	want := "check | probe https://gate.example.com | prepare | enroll https://gate.example.com " + testCode + " debian-werkstatt | ssh demo"
	if b.all() != want || b.undone {
		t.Fatalf("%s", b.all())
	}
	s, m, _ := p.do("GET", "/api/state", nil, nil)
	if s != 200 || !strings.Contains(toJSON(m), `"url":"https://gate.example.com/plugins/gatecontrol-remote"`) || !strings.Contains(toJSON(m), "nur mit Schlüssel, nicht mit Passwort") {
		t.Fatal(s, toJSON(m))
	}
	// the end was fetched: the port closes
	select {
	case <-r.closed:
	case <-time.After(4 * time.Second):
		t.Fatal("the page stays open")
	}
	if c, err := net.Dial("tcp4", strings.TrimPrefix(r.base, "http://")); err == nil {
		_ = c.Close()
		t.Fatal("the port is open")
	}
	<-r.h.Seen()
	if strings.Contains(r.log.String(), "91C2") || strings.Contains(strings.ToLower(r.log.String()), "91c2") || strings.Contains(r.log.String(), r.key) {
		t.Fatal("the code or the key is in the log")
	}
}

func toJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestForeignPagesAndNames(t *testing.T) {
	r := start(t, &box{})
	p := r.browser().in()
	host := strings.TrimPrefix(r.base, "http://")
	for name, c := range map[string]struct {
		method, path string
		body         any
		change       func(*http.Request)
		want         int
	}{
		"another name for 127.0.0.1": {"GET", "/", nil, func(q *http.Request) { q.Host = "evil.example.net:" + host[strings.IndexByte(host, ':')+1:] }, 421},
		"localhost":                  {"GET", "/api/state", nil, func(q *http.Request) { q.Host = strings.Replace(host, "127.0.0.1", "localhost", 1) }, 421},
		"no own header":              {"GET", "/api/state", nil, func(q *http.Request) { q.Header.Del(ownHeader) }, 403},
		"a foreign page reads":       {"GET", "/api/state", nil, func(q *http.Request) { q.Header.Set("Sec-Fetch-Site", "cross-site") }, 403},
		"another port of this host":  {"GET", "/api/state", nil, func(q *http.Request) { q.Header.Set("Sec-Fetch-Site", "same-site") }, 403},
		"a foreign page writes":      {"POST", "/api/connect", order(nil), func(q *http.Request) { q.Header.Set("Origin", "https://evil.example.net") }, 403},
		"no origin":                  {"POST", "/api/connect", order(nil), func(q *http.Request) { q.Header.Del("Origin") }, 403},
		"origin null":                {"POST", "/api/open", map[string]string{"key": r.key}, func(q *http.Request) { q.Header.Set("Origin", "null") }, 403},
		"a form":                     {"POST", "/api/connect", order(nil), func(q *http.Request) { q.Header.Set("Content-Type", "text/plain") }, 403},
		"asking for permission":      {"OPTIONS", "/api/connect", nil, func(q *http.Request) { q.Header.Set("Origin", "https://evil.example.net") }, 405},
		"another method":             {"PUT", "/api/state", nil, nil, 405},
		"something else":             {"GET", "/api/files", nil, nil, 404},
		"a path":                     {"GET", "/web/../../etc/passwd", nil, nil, 404},
		"too much":                   {"POST", "/api/connect", order(func(o *Order) { o.Name = strings.Repeat("x", 5000) }), nil, 400},
	} {
		s, _, h := p.do(c.method, c.path, c.body, c.change)
		if s != c.want {
			t.Errorf("%s: %d, want %d", name, s, c.want)
		}
		if h.Get("Access-Control-Allow-Origin") != "" || h.Get("Access-Control-Allow-Headers") != "" {
			t.Errorf("%s: permission given", name)
		}
		if h.Get("Content-Security-Policy") != policy || h.Get("X-Frame-Options") != "DENY" || h.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: headers missing", name)
		}
	}
	if r.b.all() != "" {
		t.Fatalf("something happened: %s", r.b.all())
	}
}

func TestOneBrowser(t *testing.T) {
	r := start(t, &box{})
	first := r.browser().in()
	second := r.browser()
	if s, m, _ := second.do("POST", "/api/open", map[string]string{"key": r.key}, nil); s != 401 || m["code"] != "closed" {
		t.Fatal("the key worked twice", s, m)
	}
	for _, k := range []string{"", "x"} {
		if s, _, _ := second.do("POST", "/api/open", map[string]string{"key": k}, nil); s != 401 {
			t.Fatal("no key", s)
		}
	}
	if s, _, _ := second.do("GET", "/api/state", nil, nil); s != 401 {
		t.Fatal("without a session", s)
	}
	second.session = strings.Repeat("0", 64)
	if s, _, _ := second.do("GET", "/api/state", nil, nil); s != 401 {
		t.Fatal("a made up session", s)
	}
	if s, _, _ := first.do("GET", "/api/state", nil, nil); s != 200 {
		t.Fatal("the first one lost it", s)
	}
	// called again: a new link. Until it is used the first window goes on, then it ends
	r.link(os.Getuid())
	if s, _, _ := first.do("GET", "/api/state", nil, nil); s != 200 {
		t.Fatal(s)
	}
	second.in()
	if s, _, _ := first.do("GET", "/api/state", nil, nil); s != 401 {
		t.Fatal("two windows", s)
	}
	// another person called it: the window of the earlier one ends at once, and theirs is the only account let in
	r.link(os.Getuid() + 1)
	if s, _, _ := second.do("GET", "/api/state", nil, nil); s != 0 {
		t.Fatal("another account of this computer reaches the page", s)
	}
}

func TestWrongEntries(t *testing.T) {
	for name, c := range map[string]struct {
		change     func(o *Order)
		code, step string
	}{
		"root":              {func(o *Order) { o.Account = "root" }, "account_invalid", "name"},
		"an account unseen": {func(o *Order) { o.Account = "www-data" }, "account_invalid", "name"},
		"no name":           {func(o *Order) { o.Name = " " }, "name_invalid", "name"},
		"a line in it":      {func(o *Order) { o.Name = "a\nb" }, "name_invalid", "name"},
		"http":              {func(o *Order) { o.Server = "http://gate.example.com" }, "server_invalid", "server"},
		"a path":            {func(o *Order) { o.Server = "gate.example.com/x" }, "server_invalid", "server"},
		"a user":            {func(o *Order) { o.Server = "a@gate.example.com" }, "server_invalid", "server"},
		"a short code":      {func(o *Order) { o.Code = "7F3A" }, "code_invalid", "code"},
		"letters":           {func(o *Order) { o.Code = "7F3A-91C2-0B5D-E44G" }, "code_invalid", "code"},
	} {
		b := &box{}
		p := start(t, b).browser().in()
		s, _, _ := p.do("POST", "/api/connect", order(c.change), nil)
		st := p.r.h.State()
		if s != 200 || st.Phase != PhaseFailed || st.Problem.Code != c.code || st.Problem.Step != c.step || b.all() != "" {
			t.Errorf("%s: %d %+v %s", name, s, st.Problem, b.all())
		}
	}
	b := &box{enrolled: true}
	p := start(t, b).browser().in()
	p.do("POST", "/api/connect", order(nil), nil)
	if s := p.r.h.State(); s.Problem == nil || s.Problem.Code != "connected_already" || b.all() != "" {
		t.Errorf("%+v", s)
	}
}

// A problem before the code is used changes nothing for good, and the same page goes on afterwards.
func TestStopsAndGoesOn(t *testing.T) {
	for key, err := range map[string]error{"check": &prepare.Error{Code: prepare.NoWireGuard}, "probe": &Coded{"cert", "x509"}, "prepare": &prepare.Error{Code: prepare.InstallError, Detail: "E: x"}, "enroll": &Coded{"invalid_or_expired", ""}} {
		b := &box{errs: map[string]error{key: err}, progress: Progress{Connected: true, Registered: true}}
		p := start(t, b).browser().in()
		p.do("POST", "/api/connect", order(nil), nil)
		s := p.until("failed", func(s State) bool { return s.Phase == PhaseFailed })
		if s.SignedIn || s.Problem.Code != codeOf(err) || s.Details == "" || strings.Contains(s.Details, "91C2") {
			t.Errorf("%s: %+v", key, s)
		}
		if touched := key == "prepare" || key == "enroll"; b.undone != touched {
			t.Errorf("%s: SSH taken back: %v", key, b.undone)
		}
		for range 100 { // (the worker says goodbye)
			if st, _, _ := p.do("POST", "/api/connect", order(nil), nil); st == 200 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		p.until("done "+key, func(s State) bool { return s.Phase == PhaseDone })
	}
}

func TestAfterTheCode(t *testing.T) {
	b := &box{errs: map[string]error{"ssh": &Coded{"no_share_right", ""}}, progress: Progress{VPNProblem: "connecting"}}
	r := start(t, b)
	p := r.browser().in()
	p.do("POST", "/api/connect", order(func(o *Order) { o.Account = NewAccount }), nil)
	s := p.until("no right", func(s State) bool { return s.Problem != nil && s.Problem.Code == "no_share_right" })
	if !s.SignedIn {
		t.Fatal("the code is used")
	}
	if st, _, _ := p.do("POST", "/api/connect", order(nil), nil); st != 409 {
		t.Fatal("a second sign-in", st)
	}
	p.do("POST", "/api/again", map[string]any{}, nil)
	s = p.until("no tunnel", func(s State) bool { return s.Problem != nil && s.Problem.Code == "vpn" })
	if last := s.Steps[4]; last.State != "bad" || !r.h.Settled() {
		t.Fatalf("%+v", s.Steps)
	}
	// the way is open: it goes on without anybody
	b.set(Progress{Connected: true, Problem: "http_404"})
	p.until("the plugin is missing", func(s State) bool { return s.Problem != nil && s.Problem.Code == "http_404" })
	b.set(Progress{Connected: true, Registered: true})
	s = p.until("done", func(s State) bool { return s.Phase == PhaseDone })
	if s.Result.Open || s.Result.Account != NewAccount || strings.Count(b.all(), "enroll") != 1 {
		t.Fatalf("%+v %s", s.Result, b.all())
	}
}

// The browser or the time ends in the middle: what began is brought to a good end, only the port is gone.
func TestPageEndsInTheMiddle(t *testing.T) {
	b := &box{block: make(chan struct{}), progress: Progress{Connected: true, Registered: true}}
	r := start(t, b)
	p := r.browser().in()
	p.do("POST", "/api/connect", order(nil), nil)
	p.until("working", func(s State) bool { return s.Phase == PhaseWorking })
	if r.h.Settled() {
		t.Fatal("settled in the middle")
	}
	if s, _, _ := p.do("POST", "/api/connect", order(nil), nil); s != 409 {
		t.Fatal("twice at the same time", s)
	}
	close(b.block)
	p.until("done", func(s State) bool { return s.Phase == PhaseDone })
}

// A stop while the code is redeemed waits for the share; a stop later, or a power failure, is made up for the next time.
func TestCutOffAfterTheCode(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	b := &box{inEnroll: stop}
	h := NewHelper(b, slog.Default(), "de", -1, time.Now())
	h.Tick = time.Millisecond
	if err := h.Connect(ctx, order(nil)); err != nil {
		t.Fatal(err)
	}
	h.Wait()
	if p := b.left(); !strings.HasSuffix(b.all(), "| ssh demo") || p == nil || !p.Shared {
		t.Fatalf("%s %+v", b.all(), p)
	}

	// the service does not come up any more, the computer shuts down: it ends soon, and the rest is noted
	ctx, stop = context.WithCancel(context.Background())
	b = &box{inEnroll: stop, inShare: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
	h = NewHelper(b, slog.Default(), "de", -1, time.Now())
	h.Lingering = 20 * time.Millisecond
	h.Tick = time.Millisecond
	if err := h.Connect(ctx, order(nil)); err != nil {
		t.Fatal(err)
	}
	h.Wait()
	if p := b.left(); !b.Enrolled() || p == nil || p.Shared || h.Done() {
		t.Fatalf("%s %+v", b.all(), p)
	}

	// cut off between the code and the share
	b = &box{enrolled: true, progress: Progress{Connected: true, Registered: true}, pending: &config.Pending{Server: "https://gate.example.com", Name: "werkstatt", Account: NewAccount, Tmux: true}}
	r := start(t, b)
	r.h.Resume(context.Background(), b.left())
	p := r.browser().in()
	s := p.until("done", func(s State) bool { return s.Phase == PhaseDone })
	if b.all() != "service | account gcwartung | ssh gcwartung" || s.Result.Name != "werkstatt" || !s.SignedIn || b.left() != nil {
		t.Fatalf("%s %+v %+v", b.all(), s.Result, b.left())
	}
	// by hand to another GateControl in the meantime: nothing is shared there
	b = &box{enrolled: true, elsewhere: true, pending: &config.Pending{Server: "https://gate.example.com", Name: "werkstatt", Account: "demo"}}
	h = NewHelper(b, slog.Default(), "de", -1, time.Now())
	h.Resume(context.Background(), b.left())
	h.Wait()
	if s := h.State(); b.all() != "service" || s.Problem == nil || s.Problem.Code != "other_server" || b.left() != nil {
		t.Fatalf("%s %+v", b.all(), s.Problem)
	}
	// only the tunnel was missing: nothing is shared a second time
	b = &box{enrolled: true, progress: Progress{Connected: true, Registered: true}, pending: &config.Pending{Server: "https://gate.example.com", Name: "werkstatt", Account: "demo", Shared: true}}
	h = NewHelper(b, slog.Default(), "de", -1, time.Now())
	h.Tick = time.Millisecond
	h.Resume(context.Background(), b.left())
	h.Wait()
	if b.all() != "service" || !h.Done() {
		t.Fatal(b.all())
	}
}

func TestProblemsHaveWords(t *testing.T) {
	steps := map[string]bool{"": true, "name": true, "server": true, "code": true, "again": true, "pair": true}
	for c, p := range problems {
		for i := range 4 {
			if p[i] == "" {
				t.Errorf("%s: text %d is missing", c, i)
			}
		}
		if !steps[p[4]] {
			t.Errorf("%s: %q", c, p[4])
		}
	}
	h := NewHelper(&box{}, slog.Default(), "en", -1, time.Now())
	if p := h.problem("nobody knows"); p.Title != "This did not work" {
		t.Error(p.Title)
	}
	if codeOf(errors.New("x")) != "failed" {
		t.Error("unknown")
	}
}

// The page keeps to its policy: nothing from elsewhere, no code in the document, no markup out of data.
func TestPageFiles(t *testing.T) {
	for p, f := range static {
		b, err := files.ReadFile(f[0])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(f[1], "text/") {
			continue
		}
		for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "style=", " onclick", "//cdn", "https://fonts", "localStorage"} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s: %s", p, bad)
			}
		}
	}
}
