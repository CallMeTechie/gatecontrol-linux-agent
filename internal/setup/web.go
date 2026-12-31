package setup

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed web
var files embed.FS

// everything the page consists of
var static = map[string][2]string{
	"/":              {"web/index.html", "text/html; charset=utf-8"},
	"/page.js":       {"web/page.js", "text/javascript; charset=utf-8"},
	"/texts.js":      {"web/texts.js", "text/javascript; charset=utf-8"},
	"/page.css":      {"web/page.css", "text/css; charset=utf-8"},
	"/icon.svg":      {"web/icon.svg", "image/svg+xml"},
	"/hanken.woff2":  {"web/hanken-grotesk-latin-wght-normal.woff2", "font/woff2"},
	"/hanken2.woff2": {"web/hanken-grotesk-latin-ext-wght-normal.woff2", "font/woff2"},
	"/mono.woff2":    {"web/jetbrains-mono-latin-wght-normal.woff2", "font/woff2"},
}

const policy = "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self'; connect-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// own header of the page: a foreign page cannot send it without being asked for permission, which is never given. It carries
// the session. (No cookie: those of 127.0.0.1 go to every port, so to every other program with a page on this computer.)
const ownHeader = "X-GateControl-Setup"

// Listen in the network instead of on this computer only.
type Listen struct {
	Addr  netip.AddrPort // one private address
	Net   netip.Prefix   // who may come: its network
	Until string         // 15:02, for the page
	Lang  string
	// Loopback: tests listen on an address of 127.0.0.0/8 instead (setup-web cannot say so)
	Loopback bool
}

type web struct {
	log    *slog.Logger
	wire   *wire
	lan    *Listen // nil: only on this computer
	host   string  // 127.0.0.1:<port>, or the address in the network
	uidOf  func(client, server netip.AddrPort) (int, bool)
	finish func()

	mu      sync.Mutex
	open    *open
	session string // of the one browser that is in
	waiting map[int64]chan message
	next    int64
}

// ServeWeb is the web part. It ends with its input (the helper is gone), ctx, or the end of the story.
func ServeWeb(ctx context.Context, in io.Reader, out io.Writer, log *slog.Logger, lan *Listen) error {
	addr := "127.0.0.1:0"
	if lan != nil {
		a := lan.Addr.Addr()
		if home := in4(a, private4) || (lan.Loopback && a.IsLoopback()); !home || !lan.Net.Contains(a) || lan.Addr.Port() == 0 {
			return errors.New("not an address of a home network")
		}
		addr = lan.Addr.String()
	}
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", addr)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w := &web{log: log, lan: lan, wire: newWire(in, out), host: l.Addr().String(), finish: cancel, waiting: map[int64]chan message{},
		uidOf: func(c, s netip.AddrPort) (int, bool) { return peerUID(c, s, "") }}
	srv := &http.Server{Handler: w, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 30 * time.Second,
		MaxHeaderBytes: 16 << 10, ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelDebug)}
	go func() { w.listen(); cancel() }()
	closed := make(chan struct{})
	go func() { // #nosec G118 -- ctx has ended here, the shutdown needs its own time
		defer close(closed)
		<-ctx.Done()
		// (the last answer still goes out)
		sctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		_ = srv.Shutdown(sctx)
	}()
	if err := w.wire.send(message{Port: l.Addr().(*net.TCPAddr).Port}); err != nil {
		_ = l.Close()
		return err
	}
	if err := srv.Serve(&ownListener{Listener: l, w: w}); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-closed
	return nil
}

// listen to the helper until it is gone.
func (w *web) listen() {
	for {
		m, err := w.wire.receive()
		if err != nil {
			return
		}
		w.mu.Lock()
		if m.Open != nil {
			if w.open != nil && w.open.UID != m.Open.UID {
				w.session = "" // another person took over
			}
			w.open = m.Open
		} else if c := w.waiting[m.ID]; c != nil {
			delete(w.waiting, m.ID)
			c <- m
		}
		w.mu.Unlock()
	}
}

// ask the helper.
func (w *web) ask(ctx context.Context, op string, args json.RawMessage) (json.RawMessage, error) {
	c := make(chan message, 1)
	w.mu.Lock()
	w.next++
	id := w.next
	w.waiting[id] = c
	w.mu.Unlock()
	defer func() { w.mu.Lock(); delete(w.waiting, id); w.mu.Unlock() }()
	if err := w.wire.send(message{ID: id, Op: op, Args: args}); err != nil {
		return nil, err
	}
	select {
	case m := <-c:
		if m.Error != "" {
			return nil, errors.New(m.Error)
		}
		return m.Data, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ownListener lets only the account in that opened the page (another account of this computer can reach 127.0.0.1 too).
type ownListener struct {
	net.Listener
	w    *web
	open atomic.Int32
}

// so many connections at the same time in the network
const maxConns = 48

type counted struct {
	net.Conn
	once sync.Once
	open *atomic.Int32
}

func (c *counted) Close() error {
	c.once.Do(func() { c.open.Add(-1) })
	return c.Conn.Close()
}

func (l *ownListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		n := &counted{Conn: c, open: &l.open}
		if l.open.Add(1) <= maxConns && l.w.own(c) {
			return n, nil
		}
		_ = n.Close()
	}
}

func (w *web) own(c net.Conn) bool {
	if w.lan != nil { // only neighbours
		a, err := netip.ParseAddrPort(c.RemoteAddr().String())
		return err == nil && w.lan.Net.Contains(a.Addr().Unmap())
	}
	w.mu.Lock()
	o := w.open
	w.mu.Unlock()
	if o == nil {
		return false
	}
	if o.UID < 0 {
		return true
	}
	client, err1 := netip.ParseAddrPort(c.RemoteAddr().String())
	server, err2 := netip.ParseAddrPort(c.LocalAddr().String())
	if err1 != nil || err2 != nil {
		return false
	}
	uid, ok := w.uidOf(client, server)
	return ok && uid == o.UID
}

func (w *web) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	h := rw.Header()
	h.Set("Content-Security-Policy", policy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), geolocation=(), microphone=()")
	h.Set("Cache-Control", "no-store")
	// a foreign name that points to 127.0.0.1 (DNS rebinding) ends here
	if r.Host != w.host {
		http.Error(rw, "wrong address", http.StatusMisdirectedRequest)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		w.static(rw, r)
		return
	}
	if site := r.Header.Get("Sec-Fetch-Site"); r.Header.Get(ownHeader) == "" || (site != "" && site != "same-origin") {
		answer(rw, http.StatusForbidden, "foreign", nil)
		return
	}
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		if r.Header.Get("Origin") != "http://"+w.host || r.Header.Get("Content-Type") != "application/json" {
			answer(rw, http.StatusForbidden, "foreign", nil)
			return
		}
	default:
		answer(rw, http.StatusMethodNotAllowed, "method", nil)
		return
	}
	w.api(rw, r)
}

func (w *web) static(rw http.ResponseWriter, r *http.Request) {
	f, ok := static[r.URL.Path]
	if !ok {
		http.NotFound(rw, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(rw, "method", http.StatusMethodNotAllowed)
		return
	}
	b, err := files.ReadFile(f[0])
	if err != nil {
		http.NotFound(rw, r)
		return
	}
	if r.URL.Path == "/" {
		lang, more := "en", ""
		w.mu.Lock()
		if w.open != nil {
			lang = w.open.Lang
		}
		w.mu.Unlock()
		if w.lan != nil {
			lang, more = w.lan.Lang, ` data-lan="`+w.lan.Until+`"`
		}
		if lang != "de" {
			lang = "en"
		}
		b = []byte(strings.Replace(string(b), `lang="en"`, `lang="`+lang+`"`+more, 1))
	}
	rw.Header().Set("Content-Type", f[1])
	_, _ = rw.Write(b)
}

func answer(rw http.ResponseWriter, status int, code string, data json.RawMessage) {
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(status)
	_ = json.NewEncoder(rw).Encode(struct {
		OK   bool            `json:"ok"`
		Code string          `json:"code,omitempty"`
		Data json.RawMessage `json:"data,omitempty"`
	}{code == "", code, data})
}

func (w *web) api(rw http.ResponseWriter, r *http.Request) {
	var body json.RawMessage
	if r.Method == http.MethodPost {
		b, err := io.ReadAll(http.MaxBytesReader(rw, r.Body, 4096))
		if err != nil || !json.Valid(b) {
			answer(rw, http.StatusBadRequest, "invalid", nil)
			return
		}
		body = b
	}
	route := r.Method + " " + r.URL.Path
	switch {
	case route == "POST /api/open" && w.lan == nil:
		w.login(rw, body)
		return
	case route == "POST /api/pin" && w.lan != nil:
		w.pin(rw, r, body)
		return
	}
	if !w.inside(r) {
		answer(rw, http.StatusUnauthorized, "closed", nil)
		return
	}
	op := map[string]string{"GET /api/info": OpInfo, "GET /api/state": OpState, "POST /api/probe": OpProbe, "POST /api/name": OpName, "POST /api/pair": OpPair, "POST /api/connect": OpConnect, "POST /api/again": OpAgain}[route]
	if op == "" {
		answer(rw, http.StatusNotFound, "not_found", nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 50*time.Second)
	defer cancel()
	data, err := w.ask(ctx, op, body)
	if err != nil {
		answer(rw, http.StatusConflict, err.Error(), nil)
		return
	}
	answer(rw, http.StatusOK, "", data)
	var s struct {
		Phase string `json:"phase"`
	}
	if op == OpState && json.Unmarshal(data, &s) == nil && s.Phase == PhaseDone {
		// the browser has everything it shows: the page closes
		_ = w.wire.send(message{Op: OpSeen})
		w.finish()
	}
}

// login trades the key for a session. It works once.
func (w *web) login(rw http.ResponseWriter, body []byte) {
	var b struct {
		Key string `json:"key"`
	}
	_ = json.Unmarshal(body, &b)
	sum := sha256.Sum256([]byte(b.Key))
	w.mu.Lock()
	ok := w.open != nil && w.open.KeySum != "" && subtle.ConstantTimeCompare([]byte(w.open.KeySum), []byte(hex.EncodeToString(sum[:]))) == 1
	id := ""
	if ok {
		w.open.KeySum = ""
		id = token()
		w.session = id
	}
	w.mu.Unlock()
	if !ok {
		answer(rw, http.StatusUnauthorized, "closed", nil)
		return
	}
	data, _ := json.Marshal(map[string]string{"session": id})
	answer(rw, http.StatusOK, "", data)
}

// pin trades the number in the console for a session. The helper knows it and counts, not this part.
func (w *web) pin(rw http.ResponseWriter, r *http.Request, body []byte) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	data, err := w.ask(ctx, OpPIN, body)
	var a struct {
		pinAnswer
		Session string `json:"session,omitempty"`
	}
	if err != nil || json.Unmarshal(data, &a) != nil {
		answer(rw, http.StatusBadRequest, "invalid", nil)
		return
	}
	if a.OK {
		a.Session = token()
		w.mu.Lock()
		w.session = a.Session
		w.mu.Unlock()
	}
	data, _ = json.Marshal(a)
	answer(rw, http.StatusOK, "", data)
}

func (w *web) inside(r *http.Request) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.session != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get(ownHeader)), []byte(w.session)) == 1
}

// token: 256 random bits.
func token() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("no random numbers: %v", err))
	}
	return hex.EncodeToString(b)
}
