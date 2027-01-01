package claude

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/api"
)

const (
	tokenPath = "/api/v1/client/mcp/token" // #nosec G101 -- a path
	mcpPath   = "/mcp"
	// a key lasts 15 minutes; counted from here on, so the clock of this computer may be wrong
	keepKey = 13 * time.Minute
	// a „no“ is kept for a moment: the server counts the questions of the whole computer, and one account must not use up
	// those of the others. Switching the access on still works almost at once.
	keepNo  = 10 * time.Second
	maxWait = 5 * time.Minute
	// it doubles up to here while the server goes on saying no
	maxNo = time.Minute
)

// Hub is GateControl as seen from the VPN.
type Hub struct {
	api    *api.Client
	stream *http.Client
	server string

	mu   sync.Mutex
	keys map[string]*key
	// the server asked for a pause (429): it holds for every account that needs a new key
	busy      error
	busyUntil time.Time

	now func() time.Time
}

type key struct {
	mu      sync.Mutex // one at a time asks for it
	value   string
	until   time.Time
	no      error // what the server said last, until noUntil
	noUntil time.Time
	wait    time.Duration // how long the last no was kept
}

// NewHub: server is the address with the name of GateControl, hub its address in the VPN. The certificate has to be for the
// name; the names this computer resolves are neither used nor changed. own gives the address of this computer in the VPN as it is
// now (not valid: not known): GateControl knows the computer by it. Without it Linux would take the address of GateControl itself as
// the sender when both run on the same computer, and GateControl would take nobody there for the one it is.
func NewHub(server, hub, token, fingerprint string, own func() netip.Addr) (*Hub, error) {
	u, err := url.Parse(server)
	if err != nil || u.Hostname() == "" {
		return nil, errors.New("claude: the address of GateControl is not usable")
	}
	if net.ParseIP(hub) == nil {
		return nil, errors.New("claude: the address of GateControl in the VPN is not known")
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80"}[u.Scheme]
		if port == "" {
			port = "443"
		}
	}
	tr := &ownAddress{own: own, config: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: u.Hostname()}, to: net.JoinHostPort(hub, port)}
	c := api.New(server, token, fingerprint)
	stay := c.HTTP.CheckRedirect
	c.HTTP = &http.Client{Timeout: 20 * time.Second, Transport: tr, CheckRedirect: stay}
	return &Hub{api: c, server: c.Server, stream: &http.Client{Transport: tr, CheckRedirect: stay}, keys: map[string]*key{}, now: time.Now}, nil
}

// ownAddress connects from the address of this computer in the VPN. When that changes, the connections of before are not used again.
type ownAddress struct {
	own    func() netip.Addr
	config *tls.Config
	to     string

	mu   sync.Mutex
	from netip.Addr
	tr   *http.Transport
}

func (o *ownAddress) RoundTrip(r *http.Request) (*http.Response, error) {
	return o.transport().RoundTrip(r)
}

func (o *ownAddress) transport() *http.Transport {
	from := o.own()
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.tr != nil && o.from == from {
		return o.tr
	}
	if o.tr != nil {
		o.tr.CloseIdleConnections() // (what still runs ends by itself)
	}
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	if from.IsValid() {
		d.LocalAddr = net.TCPAddrFromAddrPort(netip.AddrPortFrom(from, 0))
	}
	o.from, o.tr = from, &http.Transport{
		Proxy: nil, // straight into the VPN, whatever the environment says
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return d.DialContext(ctx, network, o.to)
		},
		TLSClientConfig:     o.config.Clone(),
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   true,
		IdleConnTimeout:     90 * time.Second,
	}
	return o.tr
}

func (h *Hub) of(account string) *key {
	h.mu.Lock()
	defer h.mu.Unlock()
	k := h.keys[account]
	if k == nil {
		k = &key{}
		h.keys[account] = k
	}
	return k
}

// refuse: the server did not take this fresh key either.
func (h *Hub) refuse(account, value string, err error) {
	k := h.of(account)
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.value == value {
		k.value = ""
		h.say(k, err)
	}
}

// say no for a while: longer each time, until the server takes a key again (taken).
func (h *Hub) say(k *key, err error) {
	k.wait = min(max(2*k.wait, keepNo), maxNo)
	k.no, k.noUntil = err, h.now().Add(k.wait)
}

// taken: the server answered a request with a key of this account.
func (h *Hub) taken(account string) {
	k := h.of(account)
	k.mu.Lock()
	defer k.mu.Unlock()
	k.wait = 0
}

// remember what the server said to the question for a key, when it was an answer.
func (h *Hub) remember(k *key, err error) {
	var e *api.Error
	if !errors.As(err, &e) {
		return
	}
	switch {
	case e.Status == http.StatusTooManyRequests:
		wait := min(max(e.RetryAfter, keepNo), maxWait)
		h.mu.Lock()
		h.busy, h.busyUntil = err, h.now().Add(wait)
		h.mu.Unlock()
	case e.Status >= 400 && e.Status < 500:
		h.say(k, err)
	}
}

// key for an account; not `old`, which the server did not take.
func (h *Hub) key(ctx context.Context, account, old string) (string, error) {
	k := h.of(account)
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.value != "" && k.value != old && h.now().Before(k.until) {
		return k.value, nil
	}
	k.value = ""
	if h.now().Before(k.noUntil) {
		return "", k.no
	}
	h.mu.Lock()
	busy, until := h.busy, h.busyUntil
	h.mu.Unlock()
	if h.now().Before(until) {
		return "", busy
	}
	var r struct {
		Token string `json:"token"`
	}
	if err := h.api.Do(ctx, http.MethodPost, tokenPath, map[string]string{"account": account}, &r); err != nil {
		h.remember(k, err)
		return "", err
	}
	if r.Token == "" {
		return "", errors.New("claude: no key in the answer")
	}
	k.value, k.until = r.Token, h.now().Add(keepKey)
	return k.value, nil
}
