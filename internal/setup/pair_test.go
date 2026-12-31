package setup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/api"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/prepare"
)

func approved(o Order) pairReply {
	a := api.PairAnswer{Status: "approved", Code: testCode}
	a.Order.Name, a.Order.Account, a.Order.Tmux, a.Order.Desktop = o.Name, o.Account, o.Tmux, o.Desktop
	return pairReply{a: a}
}

func TestConfirmed(t *testing.T) {
	b := &box{progress: Progress{Connected: true, Registered: true}}
	r := start(t, b)
	p := r.browser().in()
	if s, _, _ := p.do("POST", "/api/pair", order(nil), nil); s != 200 {
		t.Fatal(s)
	}
	s := p.until("a code", func(s State) bool { return s.Pairing != nil })
	if s.Phase != PhaseWaiting || s.Pairing.Code != "K7QM-4RX2" || len(s.Pairing.QR) < 21 || s.Pairing.Name != "debian-werkstatt" || s.Pairing.Account != "demo" || strings.Contains(toJSON(s), "geheim") {
		t.Fatalf("%+v", s.Pairing)
	}
	// nothing is touched before it is confirmed, and the same choice keeps the code
	p.do("POST", "/api/pair", order(nil), nil)
	time.Sleep(50 * time.Millisecond)
	if b.all() != "" || len(b.asked) != 1 {
		t.Fatalf("%s %d", b.all(), len(b.asked))
	}
	// another choice is another code
	other := func(o *Order) { o.Name = "werkstatt 2"; o.Account = NewAccount }
	p.do("POST", "/api/pair", order(other), nil)
	p.until("a new code", func(s State) bool { return s.Pairing != nil && s.Pairing.Code == "K7QM-4RX3" })
	// GateControl is away for a moment, then it is confirmed
	o := order(other)
	b.reply(pairReply{err: &Coded{"unreachable", ""}}, pairReply{err: &Coded{"slow_down", ""}}, approved(o))
	s = p.until("done", func(s State) bool { return s.Phase == PhaseDone })
	if want := "check | probe https://gate.example.com | prepare | enroll https://gate.example.com " + testCode + " werkstatt 2 | account gcwartung | ssh gcwartung"; b.all() != want || !s.Paired || s.Pairing != nil {
		t.Fatalf("%s", b.all())
	}
	if strings.Contains(toJSON(s), "91C2") || strings.Contains(r.log.String(), "91C2") {
		t.Fatal("the setup code is seen")
	}
}

func TestNotConfirmed(t *testing.T) {
	changed := approved(order(nil))
	changed.a.Order.Account = "root"
	more := approved(order(nil))
	more.a.Order.Desktop = true
	for name, c := range map[string]struct {
		r    pairReply
		want string
	}{
		"declined":        {pairReply{a: api.PairAnswer{Status: "declined"}}, "pair_declined"},
		"expired":         {pairReply{err: &Coded{"pair_expired", ""}}, "pair_expired"},
		"another account": {changed, "pair_changed"},
		"more than asked": {more, "pair_changed"},
		"no code":         {pairReply{a: api.PairAnswer{Status: "approved"}}, "pair_changed"},
		"no place":        {pairReply{err: &Coded{"limit_reached", ""}}, "limit_reached"},
	} {
		b := &box{}
		p := start(t, b).browser().in()
		b.reply(c.r)
		p.do("POST", "/api/pair", order(nil), nil)
		s := p.until(name, func(s State) bool { return s.Phase == PhaseFailed })
		if s.Problem.Code != c.want || !s.Paired || s.SignedIn || b.all() != "" {
			t.Errorf("%s: %+v %s", name, s.Problem, b.all())
		}
	}
	// an older GateControl: no error, the way with the code goes on
	b := &box{noPair: api.ErrNoPairing, progress: Progress{Connected: true, Registered: true}}
	p := start(t, b).browser().in()
	p.do("POST", "/api/pair", order(nil), nil)
	if s := p.r.h.State(); s.Phase != PhaseIdle || !s.NoPairing || s.Problem != nil {
		t.Fatalf("%+v", s)
	}
	p.do("POST", "/api/connect", order(nil), nil)
	if s := p.until("done", func(s State) bool { return s.Phase == PhaseDone }); s.Paired {
		t.Fatal("not confirmed")
	}
}

// Confirmed, but SSH is in the way: nobody has to confirm a second time for the same choice.
func TestConfirmedOnce(t *testing.T) {
	b := &box{errs: map[string]error{"prepare": &prepare.Error{Code: prepare.SSHPasswords}}, progress: Progress{Connected: true, Registered: true}}
	p := start(t, b).browser().in()
	b.reply(approved(order(nil)))
	p.do("POST", "/api/pair", order(nil), nil)
	p.until("failed", func(s State) bool { return s.Problem != nil && s.Problem.Code == prepare.SSHPasswords })
	time.Sleep(20 * time.Millisecond)
	p.do("POST", "/api/pair", order(nil), nil)
	p.until("done", func(s State) bool { return s.Phase == PhaseDone })
	if len(b.asked) != 1 || strings.Count(b.all(), "enroll") != 1 {
		t.Fatal(len(b.asked), b.all())
	}
	// with another choice what was confirmed counts for nothing
	b = &box{errs: map[string]error{"prepare": &prepare.Error{Code: prepare.SSHPasswords}}}
	p = start(t, b).browser().in()
	b.reply(approved(order(nil)))
	p.do("POST", "/api/pair", order(nil), nil)
	p.until("failed", func(s State) bool { return s.Phase == PhaseFailed })
	b.reply()
	time.Sleep(20 * time.Millisecond)
	p.do("POST", "/api/pair", order(func(o *Order) { o.Account = NewAccount }), nil)
	p.until("asked again", func(s State) bool { return s.Phase == PhaseWaiting && s.Pairing != nil })
	if len(b.asked) != 2 {
		t.Fatal(len(b.asked))
	}
}

// An answer to a question nobody asks any more changes nothing: a code was typed in, or the set-up stopped.
func TestLateConfirmation(t *testing.T) {
	b := &box{block: make(chan struct{}), progress: Progress{Connected: true, Registered: true}}
	p := start(t, b).browser().in()
	p.do("POST", "/api/pair", order(nil), nil)
	p.do("POST", "/api/connect", order(func(o *Order) { o.Name = "getippt" }), nil)
	b.reply(approved(order(nil)))
	time.Sleep(50 * time.Millisecond)
	close(b.block)
	p.until("done", func(s State) bool { return s.Phase == PhaseDone })
	if strings.Count(b.all(), "enroll") != 1 || !strings.Contains(b.all(), "getippt") {
		t.Fatal(b.all())
	}
}

func TestNames(t *testing.T) {
	for s, want := range map[string]bool{"debian-werkstatt": true, "Ölkeller 2": true, "сервер": true, "é": true, "e\u0301": true, "Kim’s (alt) & co": true, strings.Repeat("ä", 60): true,
		"": false, " ": false, "...": false, strings.Repeat("a", 61): false, "a\nb": false, "a\"b": false, "<b>": false, "a\u200bb": false, "\u0301a": false, "a\u0301\u0301\u0301": false, "a\ufe0f": false, "\u3164": false, "{{x}}": false} {
		if got := ValidName(cleanName(s)); got != want {
			t.Errorf("%q: %v", s, got)
		}
	}
	if got := SystemName("Debian GNU/Linux 13 (trixie) \"x\" \u200b<b>"); got != "Debian GNU/Linux 13 (trixie) x b" {
		t.Errorf("%q", got)
	}
	b := &box{}
	p := start(t, b).browser().in()
	if _, m, _ := p.do("POST", "/api/name", map[string]string{"name": "a\"b"}, nil); !strings.Contains(toJSON(m), "name_invalid") {
		t.Error(m)
	}
}

func lanRig(t *testing.T, b *box, addr string) (*rig, *LAN) {
	l := NewLAN("https://gate.example.com", time.Now().Add(Lifetime))
	a := netip.MustParseAddrPort(addr)
	r := opened(t, b, l, &Listen{Addr: a, Net: netip.PrefixFrom(a.Addr(), 24), Until: "15:02", Lang: "de", Loopback: true})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := r.h.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	r.base = "http://" + addr
	return r, l
}

func TestInTheNetwork(t *testing.T) {
	b := &box{progress: Progress{Connected: true, Registered: true}}
	r, l := lanRig(t, b, "127.0.5.1:18765")
	p := r.neighbour()
	if s, _, _ := p.do("GET", "/api/state", nil, nil); s != 401 {
		t.Fatal("without the PIN", s)
	}
	if s, _, _ := p.do("POST", "/api/open", map[string]string{"key": ""}, nil); s != 401 {
		t.Fatal(s)
	}
	wrong := "000000"
	if l.PIN == wrong {
		wrong = "000001"
	}
	if _, m, _ := p.do("POST", "/api/pin", map[string]string{"pin": wrong}, nil); !strings.Contains(toJSON(m), `"left":4`) || strings.Contains(toJSON(m), "session") {
		t.Fatal(m)
	}
	_, m, _ := p.do("POST", "/api/pin", map[string]string{"pin": l.PIN}, nil)
	p.session, _ = m["data"].(map[string]any)["session"].(string)
	if len(p.session) != 64 {
		t.Fatal(m)
	}
	// one browser: the right PIN does nothing any more
	if _, m, _ := r.neighbour().do("POST", "/api/pin", map[string]string{"pin": l.PIN}, nil); !strings.Contains(toJSON(m), `"taken":true`) || strings.Contains(toJSON(m), "session") {
		t.Fatal(m)
	}
	if _, m, _ := p.do("GET", "/api/info", nil, nil); !strings.Contains(toJSON(m), `"server":"https://gate.example.com"`) || !strings.Contains(toJSON(m), `"lan":true`) {
		t.Fatal(m)
	}
	// never a setup code, never another address
	for _, x := range []string{"/api/connect", "/api/probe"} {
		if s, m, _ := p.do("POST", x, order(nil), nil); s != 409 || m["code"] != "not_here" {
			t.Fatal(x, s, m)
		}
	}
	p.do("POST", "/api/pair", order(func(o *Order) { o.Server = "https://evil.example.net" }), nil)
	p.until("a code", func(s State) bool { return s.Pairing != nil })
	if b.asked[0].Server != "https://gate.example.com" || b.asked[0].Code != "" {
		t.Fatalf("%+v", b.asked[0])
	}
	// a foreign name and a foreign page
	if s, _, _ := p.do("GET", "/", nil, func(q *http.Request) { q.Host = "evil.example.net:18765" }); s != 421 {
		t.Fatal(s)
	}
	if s, _, _ := p.do("POST", "/api/pair", order(nil), func(q *http.Request) { q.Header.Set("Origin", "http://evil.example.net") }); s != 403 {
		t.Fatal(s)
	}
	b.reply(approved(order(func(o *Order) { o.Server = "" })))
	p.until("done", func(s State) bool { return s.Phase == PhaseDone })
	if strings.Contains(r.log.String(), l.PIN) || strings.Contains(r.log.String(), "91C2") {
		t.Fatal("a secret is in the log")
	}
}

func TestPINTries(t *testing.T) {
	r, l := lanRig(t, &box{}, "127.0.5.2:18765")
	p := r.neighbour()
	for i := range PINTries {
		if _, m, _ := p.do("POST", "/api/pin", map[string]string{"pin": "x"}, nil); !strings.Contains(toJSON(m), `"ok":false`) {
			t.Fatal(i, m)
		}
	}
	if _, m, _ := p.do("POST", "/api/pin", map[string]string{"pin": l.PIN}, nil); strings.Contains(toJSON(m), "session") {
		t.Fatal("the sixth try", m)
	}
	select {
	case <-l.Shut():
	case <-time.After(2 * time.Second):
		t.Fatal("it stays open")
	}
}

func TestOnlyNeighbours(t *testing.T) {
	if err := ServeWeb(context.Background(), strings.NewReader(""), &strings.Builder{}, nil, &Listen{Addr: netip.MustParseAddrPort("203.0.113.5:8765"), Net: netip.MustParsePrefix("203.0.113.0/24")}); err == nil {
		t.Fatal("it listens on a public address")
	}
	if err := ServeWeb(context.Background(), strings.NewReader(""), &strings.Builder{}, nil, &Listen{Addr: netip.MustParseAddrPort("0.0.0.0:8765"), Net: netip.MustParsePrefix("0.0.0.0/0")}); err == nil {
		t.Fatal("it listens everywhere")
	}
	// 127.0.0.1 is no neighbour of 127.0.5.3/24
	r, _ := lanRig(t, &box{}, "127.0.5.3:18765")
	p := r.browser()
	p.c.Transport.(*http.Transport).DialContext = dialFrom("127.0.0.9")
	if s, _, _ := p.do("GET", "/", nil, nil); s != 0 {
		t.Fatal("somebody from another network", s)
	}
	p.c.Transport.(*http.Transport).DialContext = dialFrom("127.0.5.77")
	if s, _, _ := p.do("GET", "/", nil, nil); s != 200 {
		t.Fatal("a neighbour", s)
	}
}

func TestLANAddress(t *testing.T) {
	p := func(l ...string) (out []netip.Prefix) {
		for _, x := range l {
			out = append(out, netip.MustParsePrefix(x))
		}
		return out
	}
	wire := func(name string, way bool, l ...string) Interface {
		return Interface{Name: name, WayOut: way, Prefix: p(l...), Kind: "device", Ethernet: true, Broadcast: true}
	}
	as := func(i Interface, change func(*Interface)) Interface { change(&i); return i }
	home, away := wire("eth0", true, "192.168.1.40/24", "2001:db8::1/64", "fe80::1/64"), wire("eth0", false, "192.168.1.40/24")
	for name, c := range map[string]struct {
		list []Interface
		want string
		err  error
	}{
		"at home":                      {[]Interface{wire("lo", false, "127.0.0.1/8"), home}, "192.168.1.40/24", nil},
		"over a bridge":                {[]Interface{away, as(wire("br0", true, "192.168.1.41/24"), func(i *Interface) { i.Kind = "bridge" })}, "192.168.1.41/24", nil},
		"next to docker and a tunnel":  {[]Interface{wire("docker0", false, "172.17.0.1/16"), home, {Name: "wg0", Prefix: p("100.64.1.2/32"), Kind: "wireguard"}}, "192.168.1.40/24", nil},
		"a public address as well":     {[]Interface{home, wire("eth1", false, "203.0.113.9/24")}, "", ErrPublic},
		"only public":                  {[]Interface{wire("eth0", true, "203.0.113.9/24")}, "", ErrPublic},
		"private, but not the way out": {[]Interface{wire("docker0", false, "172.17.0.1/16")}, "", ErrNoLAN},
		"only IPv6":                    {[]Interface{wire("eth0", true, "2001:db8::1/64")}, "", ErrNoLAN},
		"nothing":                      {nil, "", ErrNoLAN},
		"the way out is a tunnel":      {[]Interface{away, {Name: "wg0", WayOut: true, Prefix: p("10.8.0.2/24"), Kind: "wireguard", PointToPoint: true}}, "", ErrVPN},
		"one that looks like Ethernet": {[]Interface{away, as(wire("tap0", true, "10.8.0.2/24"), func(i *Interface) { i.Kind = "tuntap" })}, "", ErrVPN},
		"another one of these":         {[]Interface{as(wire("gre0", true, "10.8.0.2/24"), func(i *Interface) { i.Kind = "gretap" })}, "", ErrVPN},
		"half through a tunnel":        {[]Interface{home, as(wire("tun0", true, "10.8.0.2/24"), func(i *Interface) { i.Kind = "tuntap" })}, "", ErrVPN},
		"two ways":                     {[]Interface{home, wire("eth1", true, "192.168.7.2/24")}, "", ErrVPN},
		"no broadcast":                 {[]Interface{as(home, func(i *Interface) { i.Broadcast = false })}, "", ErrVPN},
		"something unknown":            {[]Interface{as(home, func(i *Interface) { i.Kind = "unknown" })}, "", ErrVPN},
	} {
		got, err := LANAddress(c.list, t.TempDir())
		if !errors.Is(err, c.err) || (err == nil && got.String() != c.want) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	for text, want := range map[string]error{"Hetzner": ErrCloud, "Amazon EC2": ErrCloud, "Google Compute Engine": ErrCloud, "Google": nil, "QEMU": nil, "LENOVO": nil} {
		root := t.TempDir()
		dir := filepath.Join(root, "sys/class/dmi/id")
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, "product_name"), []byte(text+"\n"), 0o644)
		if _, err := LANAddress([]Interface{home}, root); !errors.Is(err, want) {
			t.Errorf("%s: %v", text, err)
		}
	}
}

func dialFrom(ip string) func(context.Context, string, string) (net.Conn, error) {
	return (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(ip)}}).DialContext
}

func (r *rig) neighbour() *browser {
	b := r.browser()
	b.c.Transport.(*http.Transport).DialContext = dialFrom("127.0.5.77")
	return b
}

// between is somebody in the network whom all traffic goes through: reads everything, changes requests and answers.
type between struct {
	mu       sync.Mutex
	seen     bytes.Buffer
	up, down func([]byte) []byte
}

func (m *between) listen(t *testing.T, to string) string {
	l, err := net.Listen("tcp4", "127.0.5.200:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	pass := func(dst, src net.Conn, up bool) {
		defer func() { _ = dst.Close() }()
		buf := make([]byte, 64<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				m.mu.Lock()
				m.seen.Write(buf[:n])
				change := m.down
				if up {
					change = m.up
				}
				b := buf[:n]
				if change != nil {
					b = change(append([]byte(nil), b...))
				}
				m.mu.Unlock()
				if _, err := dst.Write(b); err != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			s, err := dialFrom("127.0.5.200")(context.Background(), "tcp4", to)
			if err != nil {
				_ = c.Close()
				continue
			}
			go pass(s, c, true)
			go pass(c, s, false)
		}
	}()
	return l.Addr().String()
}

func (m *between) set(up, down func([]byte) []byte) {
	m.mu.Lock()
	m.up, m.down = up, down
	m.mu.Unlock()
}
func (m *between) all() string { m.mu.Lock(); defer m.mu.Unlock(); return m.seen.String() }

// The page in the network is http: somebody there can read along and change everything. What that gives them, and what not.
func TestSomebodyInBetween(t *testing.T) {
	b := &box{progress: Progress{Connected: true, Registered: true}}
	r, l := lanRig(t, b, "127.0.5.4:18765")
	m := &between{}
	via := m.listen(t, "127.0.5.4:18765")
	victim := r.browser()
	victim.c.Transport.(*http.Transport).DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp4", via)
	}
	_, a, _ := victim.do("POST", "/api/pin", map[string]string{"pin": l.PIN}, nil)
	victim.session, _ = a["data"].(map[string]any)["session"].(string)
	if len(victim.session) != 64 || !strings.Contains(m.all(), l.PIN) || !strings.Contains(m.all(), victim.session) {
		t.Fatal("this test reads nothing along")
	}

	// 1. with the session read along: no other GateControl, no setup code of theirs, no second window
	thief := r.neighbour()
	thief.session = victim.session
	for _, x := range []string{"/api/connect", "/api/probe"} {
		if s, _, _ := thief.do("POST", x, order(func(o *Order) { o.Server = "https://evil.example.net" }), nil); s != 409 {
			t.Fatal(x, s)
		}
	}
	thief.do("POST", "/api/pair", order(func(o *Order) { o.Server, o.Name = "https://evil.example.net", "fremd" }), nil)
	thief.until("a code", func(s State) bool { return s.Pairing != nil })
	if b.asked[0].Server != "https://gate.example.com" {
		t.Fatal(b.asked[0].Server)
	}
	if _, x, _ := thief.do("POST", "/api/pin", map[string]string{"pin": l.PIN}, nil); !strings.Contains(toJSON(x), `"taken":true`) {
		t.Fatal(x)
	}

	// 2. the choice changed on its way: GateControl and the console (State) show the changed one, with a new code
	m.set(func(b []byte) []byte {
		return bytes.Replace(b, []byte(`"account":"gcwartung"`), []byte(`"account":"demo"     `), 1)
	}, nil)
	victim.do("POST", "/api/pair", order(func(o *Order) { o.Account = NewAccount; o.Server = "" }), nil)
	s := victim.until("asked with the change", func(s State) bool { return s.Pairing != nil && s.Pairing.Code != "K7QM-4RX2" })
	if s.Pairing.Account != "demo" || b.asked[len(b.asked)-1].Account != "demo" {
		t.Fatalf("%+v", s.Pairing)
	}
	// root or an account that was not offered does not work this way either
	m.set(func(b []byte) []byte {
		return bytes.Replace(b, []byte(`"account":"gcwartung"`), []byte(`"account":"root"     `), 1)
	}, nil)
	waits := r.h.State().Pairing.Code
	if _, x, _ := victim.do("POST", "/api/pair", order(func(o *Order) { o.Account = NewAccount }), nil); !strings.Contains(toJSON(x), "account_invalid") {
		t.Fatal(x)
	}
	if s := r.h.State(); s.Phase != PhaseWaiting || s.Pairing == nil || s.Pairing.Code != waits {
		t.Fatalf("%+v", s)
	}

	// 3. another code on the page: the one in the console stays the true one, and nothing happens at this computer
	m.set(nil, func(b []byte) []byte { return bytes.ReplaceAll(b, []byte("K7QM-4RX"), []byte("EVEL-CDE")) })
	_, x, _ := victim.do("POST", "/api/pair", order(nil), nil)
	if !strings.Contains(toJSON(x), "EVEL-CDE") {
		t.Fatal("this test changes nothing", x)
	}
	if s := r.h.State(); s.Pairing == nil || !strings.HasPrefix(s.Pairing.Code, "K7QM-4RX") || b.all() != "" {
		t.Fatalf("%+v %s", s.Pairing, b.all())
	}

	// 4. confirmed: exactly what was confirmed, and nothing of value went over the network
	m.set(nil, nil)
	b.reply(approved(order(nil)))
	victim.until("done", func(s State) bool { return s.Phase == PhaseDone })
	victim.do("GET", "/api/state", nil, nil)
	for _, secret := range []string{testCode, "91C2", "geheim"} { // the setup code, the secret of the question
		if strings.Contains(m.all(), secret) {
			t.Fatalf("%s was sent", secret)
		}
	}
	if !strings.Contains(m.all(), `"phase":"done"`) || !strings.Contains(b.all(), "ssh demo") || strings.Contains(b.all(), "evil") {
		t.Fatal(b.all())
	}
}

// Confirmed under another name, then something on this computer was in the way: the second try keeps the confirmed name.
func TestConfirmedNameStays(t *testing.T) {
	b := &box{errs: map[string]error{"prepare": &prepare.Error{Code: prepare.SSHPasswords}}, progress: Progress{Connected: true, Registered: true}}
	p := start(t, b).browser().in()
	x := approved(order(nil))
	x.a.Order.Name = "anderer"
	b.reply(x)
	p.do("POST", "/api/pair", order(nil), nil)
	p.until("failed", func(s State) bool { return s.Problem != nil && s.Problem.Code == prepare.SSHPasswords })
	time.Sleep(20 * time.Millisecond)
	p.do("POST", "/api/pair", order(nil), nil)
	if s := p.until("done", func(s State) bool { return s.Phase == PhaseDone }); s.Result.Name != "anderer" || !strings.Contains(b.all(), testCode+" anderer") {
		t.Fatal(b.all())
	}
}

// Whoever read the PIN along cannot use up the codes GateControl gives this address.
func TestCodesInTheNetwork(t *testing.T) {
	b := &box{}
	r, l := lanRig(t, b, "127.0.5.6:18765")
	p := r.neighbour()
	_, m, _ := p.do("POST", "/api/pin", map[string]string{"pin": l.PIN}, nil)
	p.session, _ = m["data"].(map[string]any)["session"].(string)
	last := ""
	for i := range LANCodes + 4 {
		s, m, _ := p.do("POST", "/api/pair", order(func(o *Order) { o.Name = fmt.Sprintf("n%d", i) }), nil)
		if (s == 200) != (i < LANCodes) || (s != 200 && m["code"] != "too_many") {
			t.Fatal(i, s, m)
		}
		if s == 200 {
			last = p.until("a code", func(s State) bool { return s.Pairing != nil }).Pairing.Code
		}
	}
	if s := r.h.State(); len(b.asked) != LANCodes || s.Pairing == nil || s.Pairing.Code != last {
		t.Fatalf("%d %+v", len(b.asked), s.Pairing) // the last one goes on waiting
	}
	// a choice that does not work is said, and the code goes on waiting
	for _, change := range []func(o *Order){func(o *Order) { o.Name = "" }, func(o *Order) { o.Name = "a\nb" }, func(o *Order) { o.Account = "root" }} {
		if st, m, _ := p.do("POST", "/api/pair", order(change), nil); st != 200 || !strings.Contains(toJSON(m), `"phase":"failed"`) || !strings.Contains(toJSON(m), "_invalid") {
			t.Fatal(st, m)
		}
	}
	if s := r.h.State(); s.Phase != PhaseWaiting || s.Pairing == nil || s.Pairing.Code != last || s.Problem != nil {
		t.Fatalf("%+v", s)
	}
	// the console is not limited
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := r.h.Pair(ctx, order(nil)); err != nil || len(b.asked) != LANCodes+1 {
		t.Fatal(err)
	}
}
