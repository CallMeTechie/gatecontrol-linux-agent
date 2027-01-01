package claude

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// senders of the requests, in order.
func (g *gate) senders() (out []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, r := range g.seen {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		out = append(out, host)
	}
	return out
}

// GateControl on this very computer: without saying so Linux takes the address of GateControl as the sender, and GateControl
// refuses (not_vpn). The address of this computer has to be the sender, also after it changed, and on a connection of its own.
func TestComesFromItsOwnAddress(t *testing.T) {
	g := newGate(t)
	h := g.hub("example.com")
	ask := func() error {
		h.keys = map[string]*key{}
		_, err := h.key(context.Background(), "kim", "")
		return err
	}
	for _, from := range []string{"127.0.0.7", "127.0.0.7", "127.0.0.9"} {
		g.from.Store(netip.MustParseAddr(from))
		if err := ask(); err != nil {
			t.Fatal(err)
		}
	}
	// the stream goes the same way
	r, _ := http.NewRequest(http.MethodPost, h.server+mcpPath, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	res, err := h.stream.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if got := strings.Join(g.senders(), " "); got != "127.0.0.7 127.0.0.7 127.0.0.9 127.0.0.9" {
		t.Errorf("came from %s", got)
	}
	// an address this computer does not have (the tunnel is down): no way around it
	g.from.Store(netip.MustParseAddr("192.0.2.9"))
	if err := ask(); err == nil {
		t.Error("connects from another address")
	}
}

// The same with the addresses as they are there: both in one kernel, in a network namespace of its own (needs root).
func TestOnTheComputerOfGateControl(t *testing.T) {
	if os.Getenv("GC_TEST_NETNS") == "" {
		if os.Getuid() != 0 {
			t.Skip("needs root")
		}
		if out, err := exec.Command("unshare", "-n", "true").CombinedOutput(); err != nil {
			t.Skipf("no network namespace: %s", out)
		}
		c := exec.Command("unshare", "-n", os.Args[0], "-test.run=^TestOnTheComputerOfGateControl$", "-test.v")
		c.Env = append(os.Environ(), "GC_TEST_NETNS=1")
		out, err := c.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS") {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	// (on "lo", because not every kernel has dummy devices: for an address of its own the device does not matter to Linux)
	for _, c := range []string{"link set lo up", "addr add 10.8.0.1/24 dev lo", "addr add 10.8.0.7/32 dev lo"} {
		if out, err := exec.Command("ip", strings.Fields(c)...).CombinedOutput(); err != nil {
			t.Fatalf("ip %s: %s", c, out)
		}
	}
	l, err := net.Listen("tcp4", "10.8.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	from := func(own netip.Addr) string {
		o := &ownAddress{own: func() netip.Addr { return own }, config: &tls.Config{MinVersion: tls.VersionTLS12}, to: l.Addr().String()}
		c, err := o.transport().DialContext(context.Background(), "tcp", "")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		s, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		return s.RemoteAddr().(*net.TCPAddr).IP.String()
	}
	if got := from(netip.Addr{}); got != "10.8.0.1" {
		t.Errorf("without an address of its own it comes from %s: this test proves nothing", got)
	}
	if got := from(netip.MustParseAddr("10.8.0.7")); got != "10.8.0.7" {
		t.Errorf("it comes from %s", got)
	}
}
