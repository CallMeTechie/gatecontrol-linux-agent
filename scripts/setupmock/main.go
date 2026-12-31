// Command setupmock shows the set-up page with a computer that only pretends (test/setup/page.js, screenshots). Example data
// only, nothing is changed, no root.
//
//	setupmock <de|en> [resume]
//	                      prints the address; the code decides what happens:
//	                      1111-… connects, 2222-… is refused, 3333-… connects but the VPN port is closed, 4444-… SSH allows
//	                      passwords. resume: cut off after signing in, everything else goes through at once
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/prepare"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/setup"
)

type pretend struct {
	code atomic.Value
	at   atomic.Int64
	fast bool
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
	p := &pretend{fast: len(os.Args) > 2 && os.Args[2] == "resume"}
	h := setup.NewHelper(p, log, lang, -1, time.Now().Add(setup.Lifetime))
	h.Patience = 4 * time.Second
	webIn, toWeb := io.Pipe()
	fromWeb, webOut := io.Pipe()
	if p.fast {
		h.Resume(ctx, &config.Pending{Server: "https://gate.example.com", Name: "debian-werkstatt", Account: "demo"})
		h.Wait()
	}
	go h.Serve(ctx, fromWeb, toWeb)
	end := make(chan struct{})
	go func() {
		if err := setup.ServeWeb(ctx, webIn, webOut, log); err != nil {
			log.Error("page", "err", err)
		}
		close(end)
	}()
	u, err := h.Link(ctx, os.Getuid(), lang)
	if err != nil {
		log.Error("no address", "err", err)
		return
	}
	fmt.Println(u)
	<-end
}
