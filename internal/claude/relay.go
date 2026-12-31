package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/api"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/version"
)

const (
	maxLine     = 256 << 10 // what the server takes
	maxAnswer   = 1 << 20   // the server cuts its answers to 40,000 characters
	smallEvent  = 64 << 10
	maxHeader   = 4 << 10 // of a name that also goes into the header
	atOnce      = 16
	requestTime = 5 * time.Minute // the server lets nothing wait longer than 100 seconds
	metaVersion = "io.modelcontextprotocol/protocolVersion"

	codeInvalid  = -32600
	codeInternal = -32603
	// outside of what JSON-RPC and MCP keep for themselves; data.reason says which
	codeAgent = 1001
)

type message struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// running is a request under way. done frees its id and its place: before the answer goes out, because whoever reads the
// answer may use the id again at once.
type running struct {
	cancel context.CancelFunc
	done   func()
}

// relay is one Claude Code.
type relay struct {
	hub     *Hub
	account string
	lang    string
	log     *slog.Logger

	wmu sync.Mutex
	w   io.Writer

	mu       sync.Mutex
	open     map[string]*running // the requests under way, by id
	protocol string              // what `initialize` agreed on (older clients)
	slots    chan struct{}
	big      chan struct{} // who holds an answer in memory: one at a time, they go out one after the other anyway
	wg       sync.WaitGroup
}

func newRelay(h *Hub, account, lang string, w io.Writer, log *slog.Logger) *relay {
	return &relay{hub: h, account: account, lang: lang, log: log, w: w, open: map[string]*running{}, slots: make(chan struct{}, atOnce), big: make(chan struct{}, 1)}
}

// run carries messages until the input ends; what is still under way is given up then.
func (r *relay) run(ctx context.Context, in *bufio.Reader) {
	ctx, stop := context.WithCancel(ctx)
	defer r.wg.Wait()
	defer stop()
	for {
		line, err := readLine(in, maxLine)
		if errors.Is(err, errTooLong) {
			r.fail(nil, codeInvalid, "message too large", "")
			continue
		}
		if len(bytes.TrimSpace(line)) > 0 {
			r.take(ctx, line)
		}
		if err != nil {
			return
		}
	}
}

var errTooLong = errors.New("line too long")

// readEvent: a line of a stream; one that is not small has to ask for its place first.
func readEvent(in *bufio.Reader, place func() bool) ([]byte, error) {
	var line []byte
	for {
		part, err := in.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > maxAnswer || (len(line) > smallEvent && !place()) {
			return nil, errTooLong
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return line, err
	}
}

// readLine: one line; one that is too long is read to its end and thrown away.
func readLine(in *bufio.Reader, most int) ([]byte, error) {
	var line []byte
	long := false
	for {
		part, err := in.ReadSlice('\n')
		if !long {
			line = append(line, part...)
		}
		if len(line) > most {
			long, line = true, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if long && (err == nil || errors.Is(err, io.EOF)) {
			return nil, errTooLong
		}
		return line, err
	}
}

func (r *relay) take(ctx context.Context, line []byte) {
	var m message
	if err := json.Unmarshal(line, &m); err != nil || m.Method == "" {
		if err != nil {
			r.fail(nil, codeInvalid, "not a request", "")
		}
		return // an answer: the server never asks
	}
	if len(m.ID) == 0 || string(m.ID) == "null" {
		r.notify(ctx, m, line)
		return
	}
	if !isID(m.ID) {
		r.fail(nil, codeInvalid, "the id must be a string or a number", "")
		return
	}
	head, ok := r.mirror(m)
	if !ok {
		r.fail(m.ID, codeInvalid, "a name in it is too long", "")
		return
	}
	m.Params = nil // it is in the line; a request may wait for long, and once is enough
	id := string(m.ID)
	select {
	case r.slots <- struct{}{}:
	default:
		r.fail(m.ID, codeAgent, "too many requests at once", "busy")
		return
	}
	c, cancel := context.WithTimeout(ctx, requestTime)
	r.mu.Lock()
	if _, twice := r.open[id]; twice {
		r.mu.Unlock()
		cancel()
		<-r.slots
		r.fail(m.ID, codeInvalid, "this id is in use", "")
		return
	}
	run := &running{cancel: cancel}
	run.done = sync.OnceFunc(func() {
		r.mu.Lock()
		delete(r.open, id)
		r.mu.Unlock()
		<-r.slots
	})
	r.open[id] = run
	r.mu.Unlock()
	r.wg.Add(1)
	go func() {
		defer func() {
			if caught(r.log, recover()) {
				run.done()
				reason, text := r.explain(errBroken)
				r.fail(m.ID, codeAgent, text, reason)
			}
			run.done()
			cancel()
			r.wg.Done()
		}()
		r.request(c, m, head, line, run.done)
	}()
}

// notify: a cancelled request ends as a closed stream, that is how HTTP says it. The rest goes on without an answer.
func (r *relay) notify(ctx context.Context, m message, line []byte) {
	if m.Method == "notifications/cancelled" {
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(m.Params, &p) == nil {
			r.mu.Lock()
			if run := r.open[string(p.RequestID)]; run != nil {
				run.cancel()
			}
			r.mu.Unlock()
		}
		return
	}
	head, ok := r.mirror(m)
	if !ok {
		return
	}
	select {
	case r.slots <- struct{}{}:
	default:
		return
	}
	r.wg.Add(1)
	go func() {
		defer func() { caught(r.log, recover()); <-r.slots; r.wg.Done() }()
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if res, err := r.send(c, head, line); err == nil {
			_ = res.Body.Close()
		}
	}()
}

func (r *relay) request(ctx context.Context, m message, head http.Header, line []byte, done func()) {
	res, err := r.send(ctx, head, line)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return // nobody waits for it any more
		}
		reason, text := r.explain(err)
		done()
		r.fail(m.ID, codeAgent, text, reason)
		return
	}
	defer func() { _ = res.Body.Close() }()
	if strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		if !r.events(ctx, res.Body, m, done) && !errors.Is(ctx.Err(), context.Canceled) {
			reason, text := r.explain(errCut)
			done()
			r.fail(m.ID, codeAgent, text, reason)
		}
		return
	}
	if !r.hold(ctx) {
		return
	}
	defer r.letGo()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer+1))
	if errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	if err != nil || len(body) > maxAnswer || !r.answer(body, m, done) {
		reason, text := r.explain(&api.Error{Status: res.StatusCode, Code: fmt.Sprintf("http_%d", res.StatusCode)})
		done()
		r.fail(m.ID, codeAgent, text, reason)
	}
}

// answer passes a JSON-RPC message on when it is the one for m.
func (r *relay) answer(body []byte, m message, done func()) bool {
	var a struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  json.RawMessage `json:"result"`
	}
	if json.Unmarshal(body, &a) != nil || a.JSONRPC != "2.0" || !sameID(a.ID, m.ID) {
		return false
	}
	if m.Method == "initialize" {
		var v struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if json.Unmarshal(a.Result, &v) == nil && v.ProtocolVersion != "" {
			r.mu.Lock()
			r.protocol = v.ProtocolVersion
			r.mu.Unlock()
		}
	}
	done()
	r.write(body)
	return true
}

func sameID(a, b json.RawMessage) bool {
	if !isID(a) || !isID(b) {
		return false
	}
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && x == y
}

// isID: a string or a number, nothing else is an id (and nothing else can be compared).
func isID(b json.RawMessage) bool {
	var v any
	if json.Unmarshal(b, &v) != nil {
		return false
	}
	switch v.(type) {
	case string, float64:
		return true
	}
	return false
}

// hold waits for the place of the one big answer of this connection.
func (r *relay) hold(ctx context.Context) bool {
	select {
	case r.big <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (r *relay) letGo() { <-r.big }

// errBroken: a mistake of this program.
var errBroken = errors.New("broken")

// caught says whether something broke. One connection must never take the rest of the service with it.
func caught(log *slog.Logger, v any) bool {
	if v == nil {
		return false
	}
	stack := debug.Stack()
	log.Error("claude code: a request broke", "stack", string(stack[:min(len(stack), 3000)])) // where, not with what
	return true
}

// events passes on what a stream says, until the answer to m came. → did it?
func (r *relay) events(ctx context.Context, body io.Reader, m message, done func()) bool {
	in := bufio.NewReaderSize(body, 16<<10)
	var data []byte
	holds := false
	defer func() {
		if holds {
			r.letGo()
		}
	}()
	for {
		line, err := readEvent(in, func() bool {
			if !holds {
				holds = r.hold(ctx)
			}
			return holds
		})
		if errors.Is(err, errTooLong) {
			return false
		}
		line = bytes.TrimRight(line, "\r\n")
		switch {
		case bytes.HasPrefix(line, []byte("data:")):
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, bytes.TrimPrefix(line[5:], []byte(" "))...)
			if len(data) > smallEvent && !holds {
				if holds = r.hold(ctx); !holds {
					return false
				}
			}
			if len(data) > maxAnswer {
				return false
			}
		case len(line) == 0 && len(data) > 0:
			if r.answer(data, m, done) {
				return true
			}
			var n message // progress on the way
			if json.Unmarshal(data, &n) == nil && n.Method != "" && len(n.ID) == 0 {
				r.write(data)
			}
			data = nil
			if holds {
				r.letGo()
				holds = false
			}
		}
		if err != nil {
			return false
		}
	}
}

// send with the key of the account; one the server no longer takes is replaced once.
func (r *relay) send(ctx context.Context, head http.Header, line []byte) (*http.Response, error) {
	old := ""
	for {
		k, err := r.hub.key(ctx, r.account, old)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.hub.server+mcpPath, bytes.NewReader(line))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+k)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("User-Agent", version.UserAgent())
		for k, v := range head {
			req.Header[k] = v
		}
		res, err := r.hub.stream.Do(req)
		if err != nil {
			return nil, err
		}
		if res.StatusCode != http.StatusUnauthorized {
			r.hub.taken(r.account)
			return res, nil
		}
		_ = res.Body.Close()
		if old != "" { // a fresh key, but not from the address of this computer
			err := &api.Error{Status: res.StatusCode, Code: "not_vpn"}
			r.hub.refuse(r.account, k, err)
			return nil, err
		}
		old = k
	}
}

// mirror: over HTTP some fields of the message also stand in the header. (2026-07-28; before that only the version.)
// → false: one of them is longer than any name can be.
func (r *relay) mirror(m message) (http.Header, bool) {
	var p struct {
		Name string                     `json:"name"`
		URI  string                     `json:"uri"`
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	_ = json.Unmarshal(m.Params, &p)
	h, ok := http.Header{}, true
	set := func(k, v string) {
		if len(v) > maxHeader {
			ok = false
			return
		}
		h.Set(k, headerValue(v))
	}
	var v string
	if json.Unmarshal(p.Meta[metaVersion], &v) == nil && v != "" {
		set("MCP-Protocol-Version", v)
		set("Mcp-Method", m.Method)
		switch m.Method {
		case "tools/call", "prompts/get":
			set("Mcp-Name", p.Name)
		case "resources/read":
			set("Mcp-Name", p.URI)
		}
		return h, ok
	}
	r.mu.Lock()
	v = r.protocol
	r.mu.Unlock()
	if v != "" && m.Method != "initialize" {
		set("MCP-Protocol-Version", v)
	}
	return h, ok
}

// headerValue: what a header cannot hold goes as base64.
func headerValue(s string) string {
	plain := s == strings.TrimSpace(s) && !strings.HasPrefix(s, "=?")
	for i := 0; i < len(s) && plain; i++ {
		plain = s[i] >= 0x20 && s[i] < 0x7f
	}
	if plain {
		return s
	}
	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(s)) + "?="
}

func (r *relay) write(b []byte) {
	var out bytes.Buffer
	if json.Compact(&out, b) != nil {
		return
	}
	out.WriteByte('\n')
	r.wmu.Lock()
	defer r.wmu.Unlock()
	_, _ = r.w.Write(out.Bytes())
}

func (r *relay) fail(id json.RawMessage, code int, text, reason string) {
	type e struct {
		Code    int               `json:"code"`
		Message string            `json:"message"`
		Data    map[string]string `json:"data,omitempty"`
	}
	m := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id,omitempty"`
		Error   e               `json:"error"`
	}{JSONRPC: "2.0", ID: id, Error: e{Code: code, Message: text}}
	if reason != "" {
		m.Error.Data = map[string]string{"reason": reason}
	}
	if b, err := json.Marshal(m); err == nil {
		r.write(b)
	}
}
