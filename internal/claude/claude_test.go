package claude

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const passwd = "root:x:0:0:root:/root:/bin/bash\ntoor:x:0:0::/root:/bin/bash\nwww-data:x:33:33::/var/www:/usr/sbin/nologin\ndemo:x:1000:1000:Demo:/home/demo:/bin/bash\nroot2:x:1001:1001::/home/x:/usr/sbin/nologin\nEr Ika:x:1002:1002::/home/e:/bin/bash\nnobody:x:65534:65534::/:/bin/sh\n"

// gate is GateControl: token and /mcp as in the contract.
type gate struct {
	t      *testing.T
	srv    *httptest.Server
	mcp    http.HandlerFunc
	refuse string       // code of the token endpoint
	pause  string       // Retry-After of a 429 there
	ahead  atomic.Int64 // how far the clock of the hub is ahead
	from   atomic.Value

	mu     sync.Mutex
	tokens int
	seen   []*http.Request
	bodies []string
}

func newGate(t *testing.T) *gate {
	g := &gate{t: t}
	g.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		g.mu.Lock()
		g.seen = append(g.seen, r)
		g.bodies = append(g.bodies, string(b))
		g.mu.Unlock()
		switch r.URL.Path {
		case tokenPath:
			if r.Header.Get("X-API-Token") != "gc_device" || r.Header.Get("X-Client-Features") != "mcp" {
				t.Errorf("token asked without the device: %v", r.Header)
			}
			if g.pause != "" {
				w.Header().Set("Retry-After", g.pause)
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			if g.refuse != "" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = fmt.Fprintf(w, `{"ok":false,"code":%q}`, g.refuse)
				return
			}
			g.mu.Lock()
			g.tokens++
			n := g.tokens
			g.mu.Unlock()
			_, _ = fmt.Fprintf(w, `{"ok":true,"token":"gcm_%d","path":"/mcp"}`, n)
		case mcpPath:
			if r.Header.Get("X-API-Token") != "" {
				t.Error("the device token went to /mcp")
			}
			r.Body = io.NopCloser(strings.NewReader(string(b)))
			g.mcp(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(g.srv.Close)
	g.mcp = func(w http.ResponseWriter, r *http.Request) { reply(w, r, `{"ok":true}`) }
	return g
}

func reply(w http.ResponseWriter, r *http.Request, result string) {
	var m message
	_ = json.NewDecoder(r.Body).Decode(&m)
	if len(m.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, "{\"jsonrpc\":\"2.0\",\n \"id\":%s,\"result\":%s}", m.ID, result)
}

func (g *gate) port() string { u, _ := url.Parse(g.srv.URL); return u.Port() }

// hub under a name this computer does not know, at 127.0.0.1.
func (g *gate) hub(name string) *Hub {
	h, err := NewHub("https://"+name+":"+g.port(), "127.0.0.1", "gc_device", "f", g.own)
	if err != nil {
		g.t.Fatal(err)
	}
	h.now = func() time.Time { return time.Now().Add(time.Duration(g.ahead.Load())) }
	pool := x509.NewCertPool()
	pool.AddCert(g.srv.Certificate())
	h.stream.Transport.(*ownAddress).config.RootCAs = pool
	return h
}

// own address of the computer: 127.0.0.1 unless the test says something else.
func (g *gate) own() netip.Addr {
	if a, ok := g.from.Load().(netip.Addr); ok {
		return a
	}
	return netip.Addr{}
}

func (g *gate) later(d time.Duration) { g.ahead.Add(int64(d)) }

func (g *gate) calls(path string) (n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, r := range g.seen {
		if r.URL.Path == path {
			n++
		}
	}
	return n
}

func (g *gate) lastHeader() http.Header {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.seen[len(g.seen)-1].Header
}

// claudeCode plays Claude Code at the pipe of an account.
type claudeCode struct {
	t   *testing.T
	in  *io.PipeWriter
	out *bufio.Reader
	end chan error
}

func serve(t *testing.T, h *Hub, uid int) string {
	return serveAs(t, h, func() int { return uid }, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func serveAs(t *testing.T, h *Hub, uid func() int, log *slog.Logger) string {
	dir := t.TempDir()
	pw := filepath.Join(dir, "passwd")
	if err := os.WriteFile(pw, []byte(passwd), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Server{Hub: h, Log: log, who: accounts{passwd: pw, loginDefs: filepath.Join(dir, "none")}, uid: func(*net.UnixConn) (int, error) { return uid(), nil }}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	path := filepath.Join(dir, "claude.sock")
	go func() { done <- s.Serve(ctx, path) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	for i := 0; i < 200; i++ {
		if st, err := os.Stat(path); err == nil && st.Mode().Perm() == 0o666 {
			return path
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("no socket every account may open")
	return ""
}

func start(t *testing.T, path string) *claudeCode {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &claudeCode{t: t, in: inW, out: bufio.NewReader(outR), end: make(chan error, 1)}
	go func() {
		err := Pipe(context.Background(), path, "en", inR, outW)
		_ = outW.Close()
		c.end <- err
	}()
	t.Cleanup(func() { _ = inW.Close() })
	return c
}

func (c *claudeCode) say(s string) {
	if _, err := io.WriteString(c.in, s+"\n"); err != nil {
		c.t.Fatal(err)
	}
}

func (c *claudeCode) hear() map[string]any {
	c.t.Helper()
	got := make(chan string, 1)
	go func() { l, _ := c.out.ReadString('\n'); got <- l }()
	select {
	case l := <-got:
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) != nil {
			c.t.Fatalf("not a line of JSON: %q", l)
		}
		if strings.Contains(l, "gcm_") {
			c.t.Fatalf("the key went to Claude Code: %s", l)
		}
		return m
	case <-time.After(5 * time.Second):
		c.t.Fatal("no answer")
	}
	return nil
}

func reasonIn(m map[string]any) any {
	e, _ := m["error"].(map[string]any)
	d, _ := e["data"].(map[string]any)
	return d["reason"]
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(what)
}

func TestOnlyPeopleHaveAnAccount(t *testing.T) {
	dir := t.TempDir()
	a := accounts{passwd: filepath.Join(dir, "passwd"), loginDefs: filepath.Join(dir, "login.defs")}
	_ = os.WriteFile(a.passwd, []byte(passwd), 0o600)
	for uid, want := range map[int]string{0: "", 33: "", 999: "", 1000: "demo", 1001: "", 1002: "", 4000: "", 60100: "", 100000: "", 1200000001: "", 61184: "", 65534: "", -1: ""} {
		got, err := a.name(uid)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%d: %q %v", uid, got, err)
		}
	}
	for uid, want := range map[int]error{0: errNoAccount, 999: errNoAccount, 1001: errNoAccount, 61184: errNoAccount, 65534: errNoAccount, 4000: errUnknown, 60100: errUnknown, 1200000001: errUnknown} {
		if _, err := a.name(uid); err != want {
			t.Errorf("%d: %v", uid, err)
		}
	}
	_ = os.WriteFile(a.loginDefs, []byte("# UID_MIN 5\nUID_MIN\t\t 1001\n"), 0o600)
	if _, err := a.name(1000); err == nil {
		t.Error("below UID_MIN")
	}
	_ = os.WriteFile(a.loginDefs, []byte("UID_MIN 0\n"), 0o600)
	if _, err := a.name(33); err == nil {
		t.Error("never below 1000")
	}
}

func TestNewProtocol(t *testing.T) {
	g := newGate(t)
	c := start(t, serve(t, g.hub("example.com"), 1000))
	c.say(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"gc_read","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`)
	if m := c.hear(); m["id"] != 7.0 || m["result"] == nil {
		t.Fatalf("%v", m)
	}
	h := g.lastHeader()
	for k, want := range map[string]string{"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/call", "Mcp-Name": "gc_read", "Authorization": "Bearer gcm_1", "Accept": "application/json, text/event-stream"} {
		if h.Get(k) != want {
			t.Errorf("%s: %q", k, h.Get(k))
		}
	}
	if g.bodies[0] != `{"account":"demo"}` {
		t.Errorf("the account is the one of the caller: %s", g.bodies[0])
	}
	c.say(`{"jsonrpc":"2.0","id":"ä","method":"tools/call","params":{"name":"grün\n","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`)
	if m := c.hear(); m["id"] != "ä" {
		t.Fatalf("%v", m)
	}
	if got := g.lastHeader().Get("Mcp-Name"); got != "=?base64?Z3LDvG4K?=" {
		t.Errorf("a name a header cannot hold: %q", got)
	}
	if g.tokens != 1 {
		t.Errorf("%d keys for one account", g.tokens)
	}
}

func TestOlderProtocol(t *testing.T) {
	g := newGate(t)
	g.mcp = func(w http.ResponseWriter, r *http.Request) { reply(w, r, `{"protocolVersion":"2025-11-25"}`) }
	c := start(t, serve(t, g.hub("example.com"), 1000))
	c.say(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`)
	if m := c.hear(); m["id"] != 0.0 {
		t.Fatalf("%v", m)
	}
	if v := g.lastHeader().Get("MCP-Protocol-Version"); v != "" {
		t.Errorf("before it was agreed on: %q", v)
	}
	c.say(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	eventually(t, "the notification did not arrive", func() bool { return g.calls(mcpPath) == 2 })
	c.say(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	c.hear()
	if h := g.lastHeader(); h.Get("MCP-Protocol-Version") != "2025-11-25" || h.Get("Mcp-Method") != "" {
		t.Errorf("%v", h)
	}
}

func TestAKeyThatIsNoLongerTaken(t *testing.T) {
	g := newGate(t)
	good := "Bearer gcm_2"
	g.mcp = func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != good {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		reply(w, r, `{}`)
	}
	c := start(t, serve(t, g.hub("example.com"), 1000))
	c.say(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if m := c.hear(); m["result"] == nil || g.tokens != 2 || g.calls(mcpPath) != 2 {
		t.Fatalf("one new key, once more: %v, %d keys, %d calls", m, g.tokens, g.calls(mcpPath))
	}
	good = "none"
	c.say(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if m := c.hear(); reasonIn(m) != "not_vpn" || g.tokens != 3 || g.calls(mcpPath) != 4 {
		t.Fatalf("not for ever: %v, %d keys, %d calls", m, g.tokens, g.calls(mcpPath))
	}
}

func TestSaysWhyNot(t *testing.T) {
	g := newGate(t)
	path := serve(t, g.hub("example.com"), 1000)
	for _, code := range []string{"no_access", "stopped", "license_required", "not_vpn"} {
		g.refuse = code
		g.later(maxNo)
		c := start(t, path)
		c.say(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
		m := c.hear()
		if m["id"] != 1.0 || reasonIn(m) != code || m["error"].(map[string]any)["message"] != texts[code][1] {
			t.Errorf("%s: %v", code, m)
		}
	}
	if g.calls(mcpPath) != 0 {
		t.Error("asked without a key")
	}
	g.refuse = ""
	g.later(maxNo)
	c := start(t, path)
	for status, reason := range map[int]string{404: "server_old", 429: "rate_limited", 502: "unreachable", 500: "failed"} {
		g.mcp = func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":"inner words"}`)
		}
		c.say(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		if m := c.hear(); reasonIn(m) != reason || strings.Contains(fmt.Sprint(m), "inner words") {
			t.Errorf("%d: %v", status, m)
		}
	}
	// an error of the protocol itself is passed on as it is
	g.mcp = func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"Method not found"}}`)
	}
	c.say(`{"jsonrpc":"2.0","id":1,"method":"nope"}`)
	if m := c.hear(); m["error"].(map[string]any)["code"] != -32601.0 {
		t.Errorf("%v", m)
	}
}

func TestOnlyToTheRightCertificate(t *testing.T) {
	g := newGate(t)
	for name, h := range map[string]*Hub{"another name": g.hub("gate.example.org"), "an unknown one": func() *Hub {
		h := g.hub("example.com")
		h.stream.Transport.(*ownAddress).config = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: "example.com"}
		return h
	}()} {
		c := start(t, serve(t, h, 1000))
		c.say(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		if m := c.hear(); reasonIn(m) != "cert" {
			t.Errorf("%s: %v", name, m)
		}
	}
	if len(g.seen) != 0 {
		t.Error("something was sent")
	}
	if _, err := NewHub("https://gate.example.org", "", "t", "f", nil); err == nil {
		t.Error("without the address in the VPN it would go through the internet")
	}
}

func TestDoesNotFollow(t *testing.T) {
	g := newGate(t)
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("followed to another address") }))
	defer other.Close()
	g.mcp = func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}
	c := start(t, serve(t, g.hub("example.com"), 1000))
	c.say(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if m := c.hear(); reasonIn(m) != "failed" {
		t.Errorf("%v", m)
	}
}

func TestStream(t *testing.T) {
	g := newGate(t)
	g.mcp = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, ": hello\n\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progress\":1}}\n\n")
		_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":99,\"result\":{}}\n\n") // not for us
		w.(http.Flusher).Flush()
		if r.Header.Get("Mcp-Name") == "cut" {
			return
		}
		_, _ = io.WriteString(w, "event: message\r\ndata: {\"jsonrpc\":\"2.0\",\r\ndata: \"id\":5,\"result\":{\"a\":1}}\r\n\r\n")
	}
	c := start(t, serve(t, g.hub("example.com"), 1000))
	c.say(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"x","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`)
	if m := c.hear(); m["method"] != "notifications/progress" {
		t.Fatalf("%v", m)
	}
	if m := c.hear(); m["id"] != 5.0 || m["result"] == nil {
		t.Fatalf("%v", m)
	}
	c.say(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"cut","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`)
	c.hear()
	if m := c.hear(); m["id"] != 6.0 || reasonIn(m) != "cut" {
		t.Fatalf("%v", m)
	}
}

func TestGivingUp(t *testing.T) {
	g := newGate(t)
	var mu sync.Mutex
	began, gone := 0, 0
	g.mcp = func(w http.ResponseWriter, r *http.Request) {
		var m message
		_ = json.NewDecoder(r.Body).Decode(&m)
		if m.Method != "wait" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{}}`, m.ID)
			return
		}
		mu.Lock()
		began++
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		mu.Lock()
		gone++
		mu.Unlock()
	}
	count := func(n *int, want int) func() bool {
		return func() bool { mu.Lock(); defer mu.Unlock(); return *n == want }
	}
	c := start(t, serve(t, g.hub("example.com"), 1000))
	c.say(`{"jsonrpc":"2.0","id":1,"method":"wait"}`)
	eventually(t, "not begun", count(&began, 1))
	c.say(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if m := c.hear(); m["id"] != 2.0 {
		t.Fatalf("one that waits holds up the others: %v", m)
	}
	c.say(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
	eventually(t, "a cancelled request went on", count(&gone, 1))
	c.say(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	if m := c.hear(); m["id"] != 3.0 {
		t.Fatalf("a cancelled request is not answered: %v", m)
	}
	c.say(`{"jsonrpc":"2.0","id":4,"method":"wait"}`)
	eventually(t, "not begun", count(&began, 2))
	_ = c.in.Close()
	eventually(t, "it went on without Claude Code", count(&gone, 2))
	if err := <-c.end; err != nil {
		t.Errorf("a normal end: %v", err)
	}
}

// Whoever has the answer may use its number again at once.
func TestTheSameNumberAgain(t *testing.T) {
	g := newGate(t)
	c := start(t, serve(t, g.hub("example.com"), 1000))
	for i := 0; i < 300; i++ {
		c.say(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		if m := c.hear(); m["result"] == nil {
			t.Fatalf("%d: %v", i, m)
		}
	}
}

func TestBadInput(t *testing.T) {
	g := newGate(t)
	c := start(t, serve(t, g.hub("example.com"), 1000))
	for _, s := range []string{`{"jsonrpc":`, `[{"jsonrpc":"2.0","id":1,"method":"x"}]`, `{"jsonrpc":"2.0","id":1,"method":"x","params":"` + strings.Repeat("a", maxLine) + `"}`} {
		c.say(s)
		if m := c.hear(); m["error"].(map[string]any)["code"] != float64(codeInvalid) || m["id"] != nil {
			t.Errorf("%.40s: %v", s, m)
		}
	}
	c.say("")
	c.say(`{"jsonrpc":"2.0","id":9,"result":{}}`) // an answer nobody asked for
	c.say(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if m := c.hear(); m["id"] != 2.0 {
		t.Errorf("%v", m)
	}
	if g.calls(mcpPath) != 1 {
		t.Error("something of it went out")
	}
}

func TestWhoMayNot(t *testing.T) {
	g := newGate(t)
	for _, uid := range []int{0, 33, 65534} {
		err := Pipe(context.Background(), serve(t, g.hub("example.com"), uid), "de", strings.NewReader(""), io.Discard)
		if err == nil || err.Error() != texts["account"][0] {
			t.Errorf("%d: %v", uid, err)
		}
	}
	if err := Pipe(context.Background(), serve(t, g.hub("example.com"), 4000), "de", strings.NewReader(""), io.Discard); err == nil || err.Error() != texts["unknown_account"][0] {
		t.Errorf("from a directory: %v", err)
	}
	if len(g.seen) != 0 {
		t.Error("asked for a key")
	}
	if err := Pipe(context.Background(), filepath.Join(t.TempDir(), "none"), "en", strings.NewReader(""), io.Discard); err != ErrNoService {
		t.Errorf("%v", err)
	}
}

func TestNotTooManyOfOne(t *testing.T) {
	g := newGate(t)
	path := serve(t, g.hub("example.com"), 1000)
	var all []*claudeCode
	for i := 0; i < maxPerUser; i++ {
		c := start(t, path)
		c.say(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		c.hear()
		all = append(all, c)
	}
	if err := Pipe(context.Background(), path, "en", strings.NewReader(""), io.Discard); err != ErrNoService {
		t.Errorf("one too many: %v", err)
	}
	_ = all[0].in.Close()
	<-all[0].end
	eventually(t, "the place was not free again", func() bool {
		r, w := io.Pipe()
		defer func() { _ = w.Close() }()
		ctx, stop := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer stop()
		return Pipe(ctx, path, "en", r, io.Discard) == nil
	})
}

// The kernel says who is at the socket.
func TestPeer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		c, err := net.Dial("unix", path)
		if err == nil {
			time.Sleep(200 * time.Millisecond)
			_ = c.Close()
		}
	}()
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if uid, err := peerUID(c.(*net.UnixConn)); err != nil || uid != os.Getuid() {
		t.Errorf("%d %v", uid, err)
	}
}

// A1: what is no id never gets as far as being compared, and what breaks takes only its own request with it.
func TestAnIDIsAStringOrANumber(t *testing.T) {
	g := newGate(t)
	c := start(t, serve(t, g.hub("example.com"), 1000))
	for _, id := range []string{`{"a":1}`, `[1]`, `true`} {
		c.say(`{"jsonrpc":"2.0","id":` + id + `,"method":"tools/list"}`)
		if m := c.hear(); m["id"] != nil || m["error"].(map[string]any)["code"] != float64(codeInvalid) {
			t.Errorf("%s: %v", id, m)
		}
		if sameID(json.RawMessage(id), json.RawMessage(id)) {
			t.Errorf("%s compared", id)
		}
	}
	g.mcp = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":{"a":1},"result":{}}`)
	}
	c.say(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if m := c.hear(); reasonIn(m) != "failed" {
		t.Errorf("an answer with such an id: %v", m)
	}
}

func TestWhatBreaksTakesNothingWithIt(t *testing.T) {
	g := newGate(t)
	h := g.hub("example.com")
	real := h.stream.Transport
	var broken atomic.Bool
	broken.Store(true)
	h.stream.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if broken.Load() {
			panic("a mistake")
		}
		return real.RoundTrip(r)
	})
	path := serve(t, h, 1000)
	c := start(t, path)
	c.say(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	c.say(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if m := c.hear(); m["id"] != 1.0 || reasonIn(m) != "failed" {
		t.Fatalf("%v", m)
	}
	_ = c.in.Close()
	<-c.end
	broken.Store(false)
	d := start(t, path)
	d.say(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if m := d.hear(); m["result"] == nil {
		t.Fatalf("the service is gone: %v", m)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A2: an account without access must not use up the questions of the computer.
func TestANoIsKeptForAMoment(t *testing.T) {
	g := newGate(t)
	g.refuse = "no_access"
	h := g.hub("example.com")
	ctx := context.Background()
	for i := 0; i < 50; i++ {
		if _, err := h.key(ctx, "demo", ""); reasonOf(err) != "no_access" {
			t.Fatal(err)
		}
	}
	if n := g.calls(tokenPath); n != 1 {
		t.Errorf("%d questions", n)
	}
	if _, err := h.key(ctx, "other", ""); err == nil || g.calls(tokenPath) != 2 {
		t.Error("the no is only for the account that got it")
	}
	g.refuse = ""
	g.later(keepNo)
	if _, err := h.key(ctx, "demo", ""); err != nil {
		t.Errorf("switched on: %v", err)
	}

	g.pause = "120"
	for i := 0; i < 5; i++ {
		if _, err := h.key(ctx, "third", ""); reasonOf(err) != "rate_limited" {
			t.Fatal(err)
		}
	}
	if n := g.calls(tokenPath); n != 4 {
		t.Errorf("asked on during the pause: %d", n)
	}
	if _, err := h.key(ctx, "demo", ""); err != nil {
		t.Errorf("who has a key goes on: %v", err)
	}
	g.pause = ""
	g.later(119 * time.Second)
	if _, err := h.key(ctx, "third", ""); err == nil {
		t.Error("before the pause was over")
	}
	g.later(2 * time.Second)
	if _, err := h.key(ctx, "third", ""); err != nil {
		t.Error(err)
	}
}

// A3: numbers without an account take no place from people.
func TestTheRefusedTakeNoPlaces(t *testing.T) {
	g := newGate(t)
	var uid atomic.Int64
	uid.Store(100000)
	path := serveAs(t, g.hub("example.com"), func() int { return int(uid.Load()) }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	for i := 0; i < 3*maxConns; i++ {
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
	}
	time.Sleep(100 * time.Millisecond) // all of them were asked who they are
	uid.Store(1000)
	c := start(t, path)
	c.say(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if m := c.hear(); m["result"] == nil {
		t.Errorf("%v", m)
	}
}

// A4: nothing bigger than the limit is kept, and one connection holds one answer.
func TestBigAnswers(t *testing.T) {
	g := newGate(t)
	big := strings.Repeat("a", maxAnswer)
	for _, stream := range []bool{false, true} {
		g.mcp = func(w http.ResponseWriter, r *http.Request) {
			var m message
			_ = json.NewDecoder(r.Body).Decode(&m)
			text, before, after := big, "", ""
			if m.Method == "fits" {
				text = big[:maxAnswer/2]
			}
			w.Header().Set("Content-Type", "application/json")
			if stream {
				w.Header().Set("Content-Type", "text/event-stream")
				before, after = "data: ", "\n\n"
			}
			_, _ = fmt.Fprintf(w, `%s{"jsonrpc":"2.0","id":%s,"result":%q}%s`, before, m.ID, text, after)
		}
		c := start(t, serve(t, g.hub("example.com"), 1000))
		c.say(`{"jsonrpc":"2.0","id":1,"method":"too much"}`)
		if m := c.hear(); m["error"] == nil {
			t.Errorf("stream %v: passed on", stream)
		}
		for i := 0; i < atOnce; i++ {
			c.say(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"fits"}`, i))
		}
		for i := 0; i < atOnce; i++ {
			if m := c.hear(); m["result"] == nil {
				t.Errorf("stream %v: %.200v", stream, m)
			}
		}
	}
}

// A6: an error of accept passes.
func TestAcceptGoesOn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	f := &faulty{Listener: l}
	f.left.Store(3)
	s := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), uid: func(*net.UnixConn) (int, error) { return 0, nil }, who: hostAccounts}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.accept(ctx, f) }()
	if err := Pipe(ctx, path, "de", strings.NewReader(""), io.Discard); err == nil || err.Error() != texts["account"][0] {
		t.Errorf("%v", err)
	}
	stop()
	_ = l.Close()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

type faulty struct {
	net.Listener
	left atomic.Int64
}

func (f *faulty) Accept() (net.Conn, error) {
	if f.left.Add(-1) >= 0 {
		return nil, syscall.EMFILE
	}
	return f.Listener.Accept()
}

// A8: connecting again and again does not fill the journal.
func TestTheLogStaysShort(t *testing.T) {
	g := newGate(t)
	var mu sync.Mutex
	lines := 0
	path := serveAs(t, g.hub("example.com"), func() int { return 1000 }, slog.New(slog.NewTextHandler(writer(func(b []byte) { mu.Lock(); lines++; mu.Unlock() }), nil)))
	for i := 0; i < 50; i++ {
		if err := Pipe(context.Background(), path, "de", strings.NewReader(""), io.Discard); err != nil {
			time.Sleep(time.Millisecond) // the last one is still leaving
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if lines != 1 {
		t.Errorf("%d lines", lines)
	}
}

type writer func([]byte)

func (w writer) Write(b []byte) (int, error) { w(b); return len(b), nil }

// A4, A5: the limits of the service.
func TestUnit(t *testing.T) {
	b, err := os.ReadFile("../../packaging/systemd/gatecontrol-agent.service")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"LimitCORE=0", "MemoryMax=640M", "Environment=GOMEMLIMIT=400MiB"} {
		if !strings.Contains(string(b), "\n"+l+"\n") {
			t.Errorf("%s is missing", l)
		}
	}
	// what connections may hold at most: all requests, one answer each twice (read and written), the buffers of the streams
	if most := maxConns * (atOnce*(maxLine+smallEvent+32<<10) + 2*maxAnswer); most > 300<<20 {
		t.Errorf("%d MB, too near to the limit", most>>20)
	}
}

// B1: whoever is told no again and again asks less and less, and starts anew after a yes.
func TestANoLastsLongerEachTime(t *testing.T) {
	g := newGate(t)
	h := g.hub("example.com")
	ctx := context.Background()
	g.refuse = "no_access"
	ask := func() { _, _ = h.key(ctx, "demo", "") }
	ask()
	for i, wait := range []time.Duration{10, 20, 40, 60, 60} {
		g.later(wait*time.Second - time.Second)
		ask()
		if n := g.calls(tokenPath); n != i+1 {
			t.Fatalf("%d: %d questions, too early", i, n)
		}
		g.later(2 * time.Second)
		ask()
		if n := g.calls(tokenPath); n != i+2 {
			t.Fatalf("%d: %d questions, too late", i, n)
		}
	}
	g.refuse = ""
	g.later(maxNo)
	c := start(t, serve(t, h, 1000))
	c.say(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	c.hear()
	g.refuse = "stopped"
	g.later(time.Hour)
	ask()
	n := g.calls(tokenPath)
	g.later(keepNo)
	ask()
	if g.calls(tokenPath) != n+1 {
		t.Error("after a yes it begins with the short wait again")
	}
}

// B2: a name goes into the header as well and would make a request much bigger.
func TestANameIsShort(t *testing.T) {
	g := newGate(t)
	c := start(t, serve(t, g.hub("example.com"), 1000))
	const meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}`
	c.say(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + strings.Repeat("a", maxHeader+1) + `",` + meta + `}}`)
	if m := c.hear(); m["id"] != 1.0 || m["error"].(map[string]any)["code"] != float64(codeInvalid) {
		t.Errorf("%v", m)
	}
	c.say(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"` + strings.Repeat("a", maxHeader) + `",` + meta + `}}`)
	if m := c.hear(); m["result"] == nil || g.calls(mcpPath) != 1 {
		t.Errorf("%v", m)
	}
}
