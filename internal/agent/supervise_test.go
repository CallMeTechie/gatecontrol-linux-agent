package agent

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/api"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/fw"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/wg"
)

// kernel is a tunnel that behaves like the real one: DNS or the module may be missing, the interface may go, the server
// may be silent.
type kernel struct {
	mu      sync.Mutex
	err     error
	silent  bool
	there   bool
	hand    int64
	applied int
	now     func() time.Time
}

var errDNS = errors.Join(errors.New("wg: endpoint"), &net.DNSError{Err: "no such host", Name: "vpn.example.org", IsNotFound: true})

func (k *kernel) Apply(string, *config.WG) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.applied++
	if k.err != nil {
		return k.err
	}
	k.there, k.hand = true, 0
	if !k.silent {
		k.hand = k.now().Unix()
	}
	return nil
}
func (k *kernel) Read(string) wg.Status {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.there {
		return wg.Status{}
	}
	return wg.Status{Up: true, Address: "10.8.0.41", LastHandshake: k.hand}
}
func (k *kernel) Remove(string) error { return nil }
func (k *kernel) set(f func())        { k.mu.Lock(); defer k.mu.Unlock(); f() }

// nftFake can fail and lose its table.
type nftFake struct {
	mu     sync.Mutex
	broken bool
	table  bool
}

func (n *nftFake) Run(_ context.Context, s string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.broken || (strings.HasPrefix(s, "list table") && !n.table) {
		return errors.New("nft")
	}
	if strings.Contains(s, "chain input") {
		n.table = true
	}
	return nil
}

func superviseSetup(t *testing.T) (*Agent, *fakeAPI, *kernel, *nftFake, *time.Time) {
	a, f, _ := setup(t, config.ConfirmCode)
	clock := time.Unix(1_800_000_000, 0)
	a.Now = func() time.Time { return clock }
	k, n := &kernel{now: a.Now}, &nftFake{}
	a.Tunnel, a.FW = k, fw.New(n)
	return a, f, k, n, &clock
}

// The computer starts before DNS (or the network, or the module) is there: the reports arrive over the public address
// and say that the tunnel is missing; it stands as soon as the reason is gone.
func TestStartTooEarly(t *testing.T) {
	for want, cause := range map[string]error{VPNDNS: errDNS, VPNInterface: errors.New("wg: creating wg-gc: operation not supported")} {
		a, f, k, n, _ := superviseSetup(t)
		ctx := context.Background()
		k.err, n.broken = cause, true
		a.supervise(ctx)
		_ = a.register(ctx)
		_ = a.heartbeat(ctx)
		if s := a.Status(); s.VPN.Connected || s.VPN.Problem != want || s.Firewall {
			t.Fatalf("%s: %+v", want, s.VPN)
		}
		for _, c := range append(f.find("POST", "host/register"), f.find("POST", "host/state")...) {
			if v, _ := c.body["vpn"].(map[string]any); v["connected"] != false || v["problem"] != want {
				t.Fatalf("%s reports %v", c.path, c.body["vpn"])
			}
		}
		k.set(func() { k.err = nil })
		n.broken = false
		a.supervise(ctx)
		if s := a.Status(); !s.VPN.Connected || s.VPN.Problem != "" || !s.Firewall || a.net.fails != 0 {
			t.Fatalf("%s: %+v", want, s.VPN)
		}
		_ = a.heartbeat(ctx)
		hb := f.find("POST", "host/state")
		if v, _ := hb[len(hb)-1].body["vpn"].(map[string]any); v["connected"] != true || v["lastHandshake"] == nil {
			t.Fatalf("%v", v)
		}
		applied := k.applied
		a.supervise(ctx)
		if k.applied != applied {
			t.Fatal("a standing tunnel was touched")
		}
	}
}

func TestInterfaceAndTableDeleted(t *testing.T) {
	a, _, k, n, _ := superviseSetup(t)
	ctx := context.Background()
	a.supervise(ctx)
	k.set(func() { k.there = false })
	n.table = false
	if a.Status().VPN.Problem != VPNInterface {
		t.Fatal(a.Status().VPN)
	}
	a.supervise(ctx)
	if !a.Status().VPN.Connected || !n.table {
		t.Fatal("not repaired")
	}
}

func TestServerMovedOrSilent(t *testing.T) {
	a, _, k, _, clock := superviseSetup(t)
	ctx := context.Background()
	a.supervise(ctx)
	first := clock.Unix()
	k.set(func() { k.silent = true })
	*clock = clock.Add(100 * time.Second)
	if a.Status().VPN.Problem != "" {
		t.Fatal("a quiet minute is no trouble")
	}
	*clock = clock.Add(200 * time.Second)
	n := k.applied
	a.supervise(ctx) // resolves the name anew
	if s := a.Status(); k.applied != n+1 || s.VPN.Problem != VPNNoHandshake || s.VPN.LastHandshake.Unix() != first {
		t.Fatalf("applied %d, %+v", k.applied, s.VPN)
	}
	k.set(func() { k.silent = false })
	a.supervise(ctx)
	if !a.Status().VPN.Connected {
		t.Fatal("not back")
	}
}

func TestFirstHandshakeTakesAMoment(t *testing.T) {
	a, _, k, _, clock := superviseSetup(t)
	k.silent = true
	a.supervise(context.Background())
	if a.Status().VPN.Problem != VPNConnecting {
		t.Fatal(a.Status().VPN)
	}
	*clock = clock.Add(time.Minute)
	if a.Status().VPN.Problem != VPNNoHandshake {
		t.Fatal(a.Status().VPN)
	}
}

// The loop itself: DNS comes later, the tunnel stands soon after and the plugin hears of it at once.
func TestSuperviseLoopTriesAgain(t *testing.T) {
	a, f, k, _, _ := superviseSetup(t)
	a.Timing = Timing{Heartbeat: time.Hour, RetryMin: time.Millisecond, RetryMax: time.Millisecond, Check: 5 * time.Millisecond}
	k.err = errDNS
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go a.superviseLoop(ctx)
	go a.registerLoop(ctx)
	time.Sleep(30 * time.Millisecond)
	k.set(func() { k.err = nil })
	for ctx.Err() == nil {
		if hb := f.find("POST", "host/state"); len(hb) > 0 {
			if v, _ := hb[len(hb)-1].body["vpn"].(map[string]any); v["connected"] == true {
				return
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("never connected or never told")
}

// An interface of an earlier run may hold an older key: the settings on disk go in once in any case.
func TestSettingsGoInOnce(t *testing.T) {
	a, _, k, _, _ := superviseSetup(t)
	k.there, k.hand = true, a.now().Unix()
	k.err = errDNS
	a.supervise(context.Background())
	k.set(func() { k.err = nil })
	a.supervise(context.Background())
	a.supervise(context.Background())
	if k.applied != 2 {
		t.Fatalf("applied %d times", k.applied)
	}
}

// What counts is what the plugin was told, not what the service saw before: a handshake that is there at the first look
// already makes no change for the service, but the registration may have said "interface" a moment earlier.
func TestPluginHearsOfTheFirstTunnel(t *testing.T) {
	last := func(f *fakeAPI) any {
		all := append(f.find("POST", "host/register"), f.find("POST", "host/state")...)
		v, _ := all[len(all)-1].body["vpn"].(map[string]any)
		return v["connected"]
	}
	loop := func(a *Agent, start func(context.Context)) {
		a.Timing = Timing{Heartbeat: time.Hour, RetryMin: time.Millisecond, RetryMax: time.Millisecond, Check: time.Hour}
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		start(ctx)
		<-ctx.Done()
	}
	// registered first, then the tunnel
	a, f, _, _, _ := superviseSetup(t)
	loop(a, func(ctx context.Context) {
		go a.registerLoop(ctx)
		time.Sleep(50 * time.Millisecond)
		go a.superviseLoop(ctx)
	})
	if last(f) != true {
		t.Error("registered before the tunnel: the plugin still thinks it is missing")
	}
	// the tunnel comes up while the registration is on its way
	a, f, _, _, _ = superviseSetup(t)
	f.during = func() { a.supervise(context.Background()) }
	loop(a, func(ctx context.Context) { go a.registerLoop(ctx) })
	if last(f) != true {
		t.Error("tunnel during the registration: the plugin still thinks it is missing")
	}
	// told once, no more
	if n := len(f.find("POST", "host/state")); n != 1 {
		t.Errorf("%d reports", n)
	}
}

// The state changes between two looks of the repair (up to Check apart), and a report may fail: what the plugin was told is
// compared with what is, all the time, and told again until it arrives — without hammering a server that does not answer.
func TestStateAlwaysArrives(t *testing.T) {
	a, f, k, _, clock := superviseSetup(t)
	a.Timing = Timing{Heartbeat: time.Hour, RetryMin: 5 * time.Millisecond, RetryMax: 5 * time.Millisecond, Check: time.Hour, Look: 2 * time.Millisecond}
	k.silent = true
	a.net.fails = 20 // the pauses of the repair have grown long, as after a while without an answer
	a.supervise(context.Background())
	*clock = clock.Add(time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.superviseLoop(ctx)
	go a.registerLoop(ctx)
	go a.watchLoop(ctx)
	said := func(want any) bool {
		end := time.Now().Add(3 * time.Second)
		for time.Now().Before(end) {
			f.mu.Lock()
			var got any
			for _, c := range f.calls {
				if v, ok := c.body["vpn"].(map[string]any); ok && f.errs[c.method+" "+c.path] == nil {
					got = v["connected"]
				}
			}
			f.mu.Unlock()
			if got == want {
				return true
			}
			time.Sleep(time.Millisecond)
		}
		return false
	}
	if !said(false) {
		t.Fatal("a silent server is not told")
	}
	// the handshake comes by itself, long before the next repair
	k.set(func() { k.hand = clock.Unix() })
	if !said(true) {
		t.Fatal("connected between two looks: not told")
	}
	// the report about the next change does not get through for a while
	f.mu.Lock()
	f.errs["POST host/state"] = &api.Error{Status: 503, Code: "bad_gateway"}
	before := len(f.calls)
	f.mu.Unlock()
	k.set(func() { k.there = false })
	time.Sleep(200 * time.Millisecond)
	f.mu.Lock()
	tried := len(f.calls) - before
	f.errs["POST host/state"] = nil
	delete(f.errs, "POST host/state")
	f.calls = nil
	f.mu.Unlock()
	if tried < 2 || tried > 12 {
		t.Fatalf("%d tries in 200 ms", tried)
	}
	if !said(false) {
		t.Fatal("a failed report is not made up for")
	}
}
