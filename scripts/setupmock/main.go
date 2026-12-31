// Command setupmock shows the set-up page with a computer that only pretends (test/setup/page.js, screenshots). Example data
// only, nothing is changed, no root.
//
//	setupmock <de|en> [resume|declined|old|lan]
//	                      prints the address; the code decides what happens:
//	                      1111-… connects, 2222-… is refused, 3333-… connects but the VPN port is closed, 4444-… SSH allows
//	                      passwords. resume: cut off after signing in, everything else goes through at once.
//	                      A code to confirm waits for ever; declined: refused; old: a GateControl that knows only setup codes;
//	                      lan: open "in the network" of 127.0.5.1 with the PIN 482913, confirmed after some seconds
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/api"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/prepare"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/setup"
)

type pretend struct {
	code  atomic.Value
	at    atomic.Int64
	fast  bool
	mode  string
	n     atomic.Int64
	polls atomic.Int64
}

func (p *pretend) StartPairing(context.Context, setup.Order, setup.Account) (*api.Pairing, error) {
	if p.mode == "old" {
		return nil, api.ErrNoPairing
	}
	p.n.Add(1)
	return &api.Pairing{Code: []string{"K7QM-4RXD", "T3NW-8HPE"}[(p.n.Load()-1)%2], Interval: 2, Link: "https://gate.example.com/login?returnTo=%2Frechner-verbinden"}, nil
}

func (p *pretend) PollPairing(context.Context, string, *api.Pairing) (*api.PairAnswer, error) {
	a := &api.PairAnswer{Status: "pending"}
	switch p.mode {
	case "lan":
		if p.polls.Add(1) < 5 {
			break
		}
		a.Status, a.Code = "approved", "1111-1111-1111-1111"
		a.Order.Name, a.Order.Account, a.Order.Tmux = "debian-werkstatt", "demo", true
	case "declined":
		a.Status = "declined"
	}
	return a, nil
}

func (*pretend) Enrolled() bool   { return false }
func (*pretend) Server() string   { return "https://gate.example.com" }
func (*pretend) Hostname() string { return "debian-werkstatt" }
func (*pretend) Accounts(int) []setup.Account {
	return []setup.Account{{Name: "demo", Kind: "own", Admin: true}, {Name: setup.NewAccount, Kind: "new"}}
}
func (*pretend) Desktop() string { return "krdp" }
func (*pretend) Check() error    { return nil }
func (*pretend) Prepare(context.Context, bool) (prepare.Result, func(), error) {
	time.Sleep(1500 * time.Millisecond)
	return prepare.Result{FreshSSH: true}, func() {}, nil
}
func (*pretend) Probe(_ context.Context, server string) error {
	if !strings.HasSuffix(server, "gate.example.com") {
		return &setup.Coded{Code: "dns", Detail: "no such host"}
	}
	return nil
}
func (p *pretend) Enroll(_ context.Context, _, code, _ string) error {
	p.code.Store(code[:1])
	if code[:1] == "2" {
		return &setup.Coded{Code: "invalid_or_expired"}
	}
	if code[:1] == "4" {
		return &prepare.Error{Code: prepare.SSHPasswords, Detail: "passwordauthentication yes"}
	}
	return nil
}
func (*pretend) SavePending(*config.Pending) error           { return nil }
func (*pretend) ClearPending()                               {}
func (*pretend) StartService(context.Context)                {}
func (*pretend) CreateAccount(context.Context, string) error { return nil }
func (p *pretend) ShareSSH(context.Context, string, bool) error {
	if p.fast {
		return nil
	}
	time.Sleep(400 * time.Millisecond)
	p.at.Store(time.Now().UnixMilli())
	return nil
}
func (*pretend) ShareDesktop(context.Context) error { return nil }
func (*pretend) Firewall() bool                     { return false }
func (*pretend) Version() string                    { return "0.0.0" }
func (p *pretend) Progress(context.Context) (setup.Progress, error) {
	if p.code.Load() == "3" {
		return setup.Progress{VPNProblem: "no_handshake"}, nil
	}
	since := time.Since(time.UnixMilli(p.at.Load()))
	return setup.Progress{Connected: since > 2500*time.Millisecond, Registered: since > 4*time.Second, Open: true, Address: "10.8.0.41"}, nil
}

func main() {
	lang := "de"
	if len(os.Args) > 1 {
		lang = os.Args[1]
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	p := &pretend{}
	if len(os.Args) > 2 {
		p.mode = os.Args[2]
	}
	p.fast = p.mode == "resume"
	var lan *setup.LAN
	var listen *setup.Listen
	if p.mode == "lan" {
		lan = setup.NewLAN("https://gate.example.com", time.Now().Add(setup.Lifetime))
		lan.PIN = "482913"
		listen = &setup.Listen{Addr: netip.MustParseAddrPort("127.0.5.1:8765"), Net: netip.MustParsePrefix("127.0.0.0/8"), Until: "15:02", Lang: lang, Loopback: true}
	}
	h := setup.NewHelper(p, log, lang, -1, time.Now().Add(setup.Lifetime))
	h.Patience = 4 * time.Second
	webIn, toWeb := io.Pipe()
	fromWeb, webOut := io.Pipe()
	if p.fast {
		h.Resume(ctx, &config.Pending{Server: "https://gate.example.com", Name: "debian-werkstatt", Account: "demo"})
		h.Wait()
	}
	go h.Serve(ctx, fromWeb, toWeb, lan)
	end := make(chan struct{})
	go func() {
		if err := setup.ServeWeb(ctx, webIn, webOut, log, listen); err != nil {
			log.Error("page", "err", err)
		}
		close(end)
	}()
	if lan != nil {
		if _, err := h.Ready(ctx); err == nil {
			fmt.Println("http://" + listen.Addr.String())
		}
		select {
		case <-end:
		case <-lan.Shut():
		}
		return
	}
	u, err := h.Link(ctx, os.Getuid(), lang)
	if err != nil {
		log.Error("no address", "err", err)
		return
	}
	fmt.Println(u)
	<-end
}
