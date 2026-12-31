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
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const passwd = "root:x:0:0:root:/root:/bin/bash\ntoor:x:0:0::/root:/bin/bash\nwww-data:x:33:33::/var/www:/usr/sbin/nologin\ndemo:x:1000:1000:Demo:/home/demo:/bin/bash\nroot2:x:1001:1001::/home/x:/usr/sbin/nologin\nEr Ika:x:1002:1002::/home/e:/bin/bash\nnobody:x:65534:65534::/:/bin/sh\n"

// gate is GateControl: token and /mcp as in the contract.
type gate struct {
	t      *testing.T
	srv    *httptest.Server
	mcp    http.HandlerFunc
	refuse string // code of the token endpoint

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
	h, err := NewHub("https://"+name+":"+g.port(), "127.0.0.1", "gc_device", "f")
	if err != nil {
		g.t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(g.srv.Certificate())
	h.stream.Transport.(*http.Transport).TLSClientConfig.RootCAs = pool
	return h
}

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
	dir := t.TempDir()
	pw := filepath.Join(dir, "passwd")
	if err := os.WriteFile(pw, []byte(passwd), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Server{Hub: h, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), who: accounts{passwd: pw, loginDefs: filepath.Join(dir, "none")}, uid: func(*net.UnixConn) (int, error) { return uid, nil }}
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
	for uid, want := range map[int]string{0: "", 33: "", 999: "", 1000: "demo", 1001: "", 1002: "", 4000: "", 61184: "", 65534: "", -1: ""} {
		got, err := a.name(uid)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%d: %q %v", uid, got, err)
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
		h.stream.Transport.(*http.Transport).TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: "example.com"}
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
	if _, err := NewHub("https://gate.example.org", "", "t", "f"); err == nil {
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
