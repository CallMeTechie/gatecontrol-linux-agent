package claude

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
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
)

// Hub is GateControl as seen from the VPN.
type Hub struct {
	api    *api.Client
	stream *http.Client
	server string

	mu   sync.Mutex
	keys map[string]*key
}

type key struct {
	mu    sync.Mutex // one at a time asks for it
	value string
	until time.Time
}

// NewHub: server is the address with the name of GateControl, hub its address in the VPN. The certificate has to be for the
// name; the names this computer resolves are neither used nor changed.
func NewHub(server, hub, token, fingerprint string) (*Hub, error) {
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
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy: nil, // straight into the VPN, whatever the environment says
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return d.DialContext(ctx, network, net.JoinHostPort(hub, port))
		},
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12, ServerName: u.Hostname()},
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   true,
		IdleConnTimeout:     90 * time.Second,
	}
	c := api.New(server, token, fingerprint)
	stay := c.HTTP.CheckRedirect
	c.HTTP = &http.Client{Timeout: 20 * time.Second, Transport: tr, CheckRedirect: stay}
	return &Hub{api: c, server: c.Server, stream: &http.Client{Transport: tr, CheckRedirect: stay}, keys: map[string]*key{}}, nil
}

// key for an account; not `old`, which the server did not take.
func (h *Hub) key(ctx context.Context, account, old string) (string, error) {
	h.mu.Lock()
	k := h.keys[account]
	if k == nil {
		k = &key{}
		h.keys[account] = k
	}
	h.mu.Unlock()
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.value != "" && k.value != old && time.Now().Before(k.until) {
		return k.value, nil
	}
	k.value = ""
	var r struct {
		Token string `json:"token"`
	}
	if err := h.api.Do(ctx, http.MethodPost, tokenPath, map[string]string{"account": account}, &r); err != nil {
		return "", err
	}
	if r.Token == "" {
		return "", errors.New("claude: no key in the answer")
	}
	k.value, k.until = r.Token, time.Now().Add(keepKey)
	return k.value, nil
}
