package agent

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/wg"
)

// The tunnel and the firewall table are not set up once and then trusted: when the computer starts, DNS may come after
// the service (network-online.target says nothing about it), somebody may delete the interface or flush nftables, the
// server may move to another address. superviseLoop looks every Timing.Check and repairs what is missing; what does not
// work is tried again with growing pauses.

// Why the tunnel does not stand (Status.VPN.Problem, Register.VPN.Problem).
const (
	VPNDNS         = "dns"          // the name of the endpoint does not resolve
	VPNInterface   = "interface"    // no interface (or not up)
	VPNConnecting  = "connecting"   // just set up, no handshake yet
	VPNNoHandshake = "no_handshake" // the server does not answer (any more)
)

// WireGuard renews the handshake every two minutes while keepalives flow and gives a session up after three.
const (
	handshakeStale = 200 * time.Second
	handshakeFirst = 45 * time.Second
)

// netState is what superviseLoop knows (guarded by Agent.mu).
type netState struct {
	applied   bool // the settings on disk are in the kernel (an interface of an earlier run may hold older ones)
	applyErr  error
	appliedAt time.Time
	fwOK      bool
	fails     int
	problem   string // as last logged
	told      string // what the plugin heard last (reported: whether it heard anything)
	reported  bool
	looked    bool

	lastHandshake int64 // setting the peer up anew forgets it in the kernel
}

// vpnProblemLocked → "" when the tunnel stands.
func (a *Agent) vpnProblemLocked(t wg.Status) string {
	if t.Up && t.Address != "" && t.LastHandshake > 0 && a.now().Sub(time.Unix(t.LastHandshake, 0)) < handshakeStale {
		return ""
	}
	var dns *net.DNSError
	if errors.As(a.net.applyErr, &dns) {
		return VPNDNS
	}
	if a.net.applyErr != nil || !t.Up || t.Address == "" {
		return VPNInterface
	}
	if a.now().Sub(a.net.appliedAt) < handshakeFirst {
		return VPNConnecting
	}
	return VPNNoHandshake
}

func (a *Agent) vpnInfoLocked() *VPNInfo {
	t := a.Tunnel.Read(a.cfg.Interface)
	v := &VPNInfo{Problem: a.vpnProblemLocked(t)}
	v.Connected = v.Problem == ""
	if h := max(t.LastHandshake, a.net.lastHandshake); h > 0 {
		v.LastHandshake = time.Unix(h, 0).UTC().Format(time.RFC3339)
	}
	return v
}

func (a *Agent) vpnProblem() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.vpnProblemLocked(a.Tunnel.Read(a.cfg.Interface))
}

// supervise looks once and repairs what is missing.
func (a *Agent) supervise(ctx context.Context) {
	a.mu.Lock()
	iface, quick, fwOK, registered := a.cfg.Interface, a.cfg.WGMode != config.WGNetlink, a.net.fwOK, a.registered
	applied := a.net.applied || quick
	a.mu.Unlock()
	// the firewall first: resolving a name may take a while
	if !fwOK || !a.FW.Present(ctx) {
		err := a.firewallSetup(ctx)
		if fwOK = err == nil; !fwOK {
			a.Log.Error("firewall not set up — trying again", "err", err)
		} else if registered {
			a.restoreRules(ctx) // else the registration does it
		}
	}
	if p := a.vpnProblem(); !applied || (p != "" && p != VPNConnecting && !quick) {
		// also without a handshake: Apply resolves the name of the server anew (it may have moved)
		if err := a.tunnelUp(); err != nil {
			a.Log.Error("WireGuard not up — trying again", "interface", iface, "err", err)
		} else {
			a.Log.Info("WireGuard set up", "interface", iface, "because", p)
			if p == VPNNoHandshake {
				// still the same trouble, not a fresh start
				a.mu.Lock()
				a.net.appliedAt = time.Time{}
				a.mu.Unlock()
			}
		}
	}
	p := a.vpnProblem()
	a.mu.Lock()
	defer a.mu.Unlock()
	if h := a.Tunnel.Read(iface).LastHandshake; h > 0 {
		a.net.lastHandshake = h
	}
	a.net.fwOK = fwOK
	if p == "" && fwOK && (a.net.applied || quick) {
		a.net.fails = 0
	} else {
		a.net.fails++
	}
	a.noteLocked(p)
}

// noteLocked: the state of the tunnel as it is now — into the log when it changed, to the plugin when that knows another one.
func (a *Agent) noteLocked(p string) {
	if p != a.net.problem || !a.net.looked {
		a.net.problem, a.net.looked = p, true
		if p == "" {
			a.Log.Info("VPN connected", "interface", a.cfg.Interface)
		} else {
			a.Log.Warn("VPN not connected", "problem", p)
		}
	}
	a.tellLocked(p)
}

// watchLoop compares what is with what the plugin was told last. The repair (superviseLoop) looks too seldom for that: the
// handshake comes a moment after it, and a report may fail.
func (a *Agent) watchLoop(ctx context.Context) {
	for sleep(ctx, a.Timing.Look) {
		p := a.vpnProblem()
		a.mu.Lock()
		if a.net.looked {
			a.noteLocked(p)
		}
		a.mu.Unlock()
	}
}

// tellLocked asks for a heartbeat now when the plugin knows something else than p.
func (a *Agent) tellLocked(p string) {
	if !a.net.reported || a.net.told == p {
		return
	}
	select {
	case a.beat <- struct{}{}:
	default:
	}
}

// told notes what a report that arrived said about the tunnel — it may have changed while the report was on its way.
func (a *Agent) told(r Register) {
	p := a.vpnProblem()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.net.told, a.net.reported = r.VPN.Problem, true
	a.tellLocked(p)
}

// superviseLoop: every Check while all is well, else after 1, 2, 4 … seconds, at most every Check.
func (a *Agent) superviseLoop(ctx context.Context) {
	for {
		a.supervise(ctx)
		a.mu.Lock()
		wait := a.Timing.Check
		if n := a.net.fails; n > 0 && n < 20 {
			wait = min(a.Timing.RetryMin<<(n-1), wait)
		}
		a.mu.Unlock()
		if !sleep(ctx, wait) {
			return
		}
	}
}

// waitBeat: until the next heartbeat is due or the plugin has to hear of the tunnel (then after a pause of at least quiet) →
// false when ctx ended.
func (a *Agent) waitBeat(ctx context.Context, quiet time.Duration) bool {
	t := time.NewTimer(a.Timing.Heartbeat)
	defer t.Stop()
	if !sleep(ctx, quiet) {
		return false
	}
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
	case <-a.beat:
	}
	return true
}
