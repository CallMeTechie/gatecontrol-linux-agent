package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/ctl"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/logx"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/prepare"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/setup"
)

// The helper of one set-up: does the work, whoever asks for it — the page on this computer, the console, the page in the home
// network. It ends when nobody is there any more, when the computer is connected, or when the time is up.

// consoleGone: so long the console may be silent (it asks every second).
const consoleGone = 15 * time.Second

type runner struct {
	a    *app
	h    *setup.Helper
	log  *slog.Logger
	self string
	work context.Context // of what is done to the computer

	mu      sync.Mutex
	web     *webPart
	server  string    // from the console; the only one a page in the network knows
	console time.Time // when it asked last
	pinned  bool      // the page in the network closed because of wrong numbers
	until   time.Time
	stop    bool
	begun   time.Time // zero: a page was open once
	opening bool
}

// webPart is one open page.
type webPart struct {
	close func() // the port is gone afterwards
	gone  chan struct{}
	lan   *setup.LAN
	url   string
}

// lanState of the page in the network, for the console.
type lanState struct {
	URL      string `json:"url"`
	PIN      string `json:"pin"`
	Until    string `json:"until"`
	Firewall bool   `json:"firewall"`
}

type consoleState struct {
	State  setup.State `json:"state"`
	LAN    *lanState   `json:"lan,omitempty"`
	Pinned bool        `json:"pinned,omitempty"`
}

type consoleArgs struct {
	linkArgs
	Order setup.Order `json:"order"`
}

func (a *app) setupHelper(ctx context.Context, args []string) error {
	if err := a.needRoot(); err != nil {
		return err
	}
	fs := flag.NewFlagSet("setup-helper", flag.ContinueOnError)
	lang := fs.String("lang", "en", "de | en")
	if err := fs.Parse(args); err != nil {
		return fail(exitUsage, "")
	}
	log := logx.New(a.errw, levelOf(os.Getenv("GATECONTROL_AGENT_LOG")), os.Getenv("JOURNAL_STREAM") != "")
	self, err := os.Executable()
	if err != nil {
		return err
	}
	// the work at the computer ends at a good place (Settled), not in the middle
	work, stopWork := context.WithCancel(ctx)
	defer stopWork()
	until := time.Now().Add(setup.Lifetime)
	r := &runner{a: a, log: log, self: self, work: work, until: until, begun: time.Now(),
		h: setup.NewHelper(&machine{app: *a, sys: prepare.Host()}, log, *lang, -1, until)}
	if a.store.Enrolled() && a.unfinished(ctx) {
		if p, err := a.store.LoadPending(); err == nil && p != nil {
			log.Info("going on with a set-up that was cut off", "shared", p.Shared)
			r.h.Resume(work, p)
		}
	}
	ctlCtx, stopCtl := context.WithCancel(ctx)
	defer stopCtl()
	failed := make(chan struct{})
	go func() {
		if err := ctl.Serve(ctlCtx, setupSocket(), r.answer); err != nil {
			log.Error("set-up socket", "err", err)
			close(failed)
		}
	}()
	r.wait(ctx, failed)
	stopCtl()
	r.closeWeb()
	for !r.h.Settled() && ctx.Err() == nil {
		time.Sleep(200 * time.Millisecond)
	}
	stopWork()
	r.h.Wait()
	log.Info("set-up closed", "connected", r.h.Done())
	return nil
}

// wait until this set-up is over.
func (r *runner) wait(ctx context.Context, failed <-chan struct{}) {
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	var done time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-failed:
			return
		case <-t.C:
		}
		r.mu.Lock()
		w, now := r.web, time.Now()
		console := now.Sub(r.console) < consoleGone
		over := r.stop || now.After(r.until)
		r.mu.Unlock()
		if w != nil {
			select {
			case <-w.gone:
				r.closeWeb()
				w = nil
			default:
			}
		}
		if w != nil && w.lan != nil {
			select {
			case <-w.lan.Shut():
				r.log.Warn("set-up page in the network closed: the PIN was wrong too often")
				r.closeWeb()
				r.mu.Lock()
				r.pinned = true
				r.mu.Unlock()
				w = nil
			default:
			}
		}
		if over && r.h.Settled() {
			return
		}
		if r.h.Done() {
			// the page or the console fetches the end; a closed browser does not
			select {
			case <-r.h.Seen():
				if w != nil {
					r.closeWeb()
				}
				if !console {
					return
				}
			default:
			}
			if done.IsZero() {
				done = now
			} else if now.Sub(done) > time.Minute {
				return
			}
		}
		if w == nil && !console && r.abandoned(now) {
			return
		}
	}
}

// abandoned: nobody is there any more. (At the beginning nobody has asked yet.)
func (r *runner) abandoned(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.opening && (r.begun.IsZero() || now.Sub(r.begun) > 20*time.Second)
}

// answer the commands of root.
func (r *runner) answer(ctx context.Context, req ctl.Request, root bool) (any, error) {
	var c consoleArgs
	if !root || (len(req.Args) > 0 && json.Unmarshal(req.Args, &c) != nil) {
		return nil, errors.New("invalid")
	}
	if req.Op != "link" {
		r.mu.Lock()
		r.console = time.Now()
		if c.Order.Server != "" {
			r.server = c.Order.Server
		}
		r.mu.Unlock()
	}
	switch req.Op {
	case "link":
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		return r.link(ctx, c.linkArgs)
	case "pair":
		r.h.Person(c.UID, c.Lang)
		if err := r.h.Pair(r.work, c.Order); err != nil {
			return nil, err
		}
	case "connect":
		r.h.Person(c.UID, c.Lang)
		if err := r.h.Connect(r.work, c.Order); err != nil {
			return nil, err
		}
	case "again":
		r.h.Again()
	case "lan":
		if err := r.openLAN(ctx); err != nil {
			return nil, err
		}
	case "stop":
		r.mu.Lock()
		r.stop = true
		r.mu.Unlock()
	case "seen":
		r.h.MarkSeen()
		r.mu.Lock()
		r.console = time.Time{}
		r.mu.Unlock()
	case "state":
	default:
		return nil, errors.New("unknown")
	}
	return r.state(), nil
}

func (r *runner) state() consoleState {
	s := consoleState{State: r.h.State()}
	r.mu.Lock()
	defer r.mu.Unlock()
	s.Pinned = r.pinned
	if r.web != nil && r.web.lan != nil {
		s.LAN = &lanState{URL: r.web.url, PIN: r.web.lan.PIN, Until: r.web.lan.Until.Format("15:04"), Firewall: r.h.Machine.Firewall()}
	}
	return s
}

// link opens the page on this computer, or gives a page that is open a new key.
func (r *runner) link(ctx context.Context, l linkArgs) (any, error) {
	r.mu.Lock()
	open := r.web != nil && r.web.lan == nil
	r.mu.Unlock()
	if !open {
		if err := r.openWeb(nil, nil); err != nil {
			return nil, err
		}
	}
	u, err := r.h.Link(ctx, l.UID, l.Lang)
	return setupAnswer{URL: u, Until: r.h.Until.Format("15:04"), Any: l.UID < 0}, err
}

func (r *runner) openLAN(ctx context.Context) error {
	r.mu.Lock()
	server := r.server
	r.mu.Unlock()
	if server == "" || r.a.store.Enrolled() {
		return errors.New("not_now")
	}
	list, err := interfaces()
	if err != nil {
		return err
	}
	from, err := setup.LANAddress(list, "/")
	if err != nil {
		return err
	}
	addr := netip.AddrPortFrom(from.Addr(), setup.LANPort)
	r.closeWeb()
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", addr.String())
	if err != nil {
		return setup.ErrPort
	}
	_ = l.Close()
	until := time.Now().Add(setup.Lifetime)
	lan := setup.NewLAN(server, until)
	if err := r.openWeb(lan, &setup.Listen{Addr: addr, Net: from, Until: until.Format("15:04"), Lang: r.h.Language()}); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := r.h.Ready(ctx); err != nil {
		r.closeWeb()
		return err
	}
	r.mu.Lock()
	r.until, r.pinned = until, false
	r.mu.Unlock()
	return nil
}

// openWeb starts a web part; another one ends.
func (r *runner) openWeb(lan *setup.LAN, listen *setup.Listen) error {
	r.mu.Lock()
	r.opening = true
	r.mu.Unlock()
	defer func() { r.mu.Lock(); r.opening = false; r.mu.Unlock() }()
	r.closeWeb()
	webCtx, stop := context.WithCancel(r.work)
	cmd := exec.CommandContext(webCtx, "systemd-run", webUnit(r.self, listen)...) // #nosec G204 -- fixed program, checked arguments
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	in, err := cmd.StdinPipe()
	if err != nil {
		stop()
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		stop()
		return err
	}
	cmd.Stderr = r.a.errw
	if err := cmd.Start(); err != nil {
		stop()
		return err
	}
	w := &webPart{gone: make(chan struct{}), lan: lan}
	ended := make(chan struct{})
	go func() {
		r.h.Serve(r.work, out, in, lan)
		close(w.gone)
		_ = in.Close()
		_ = cmd.Wait()
		stop()
		close(ended)
	}()
	w.close = func() {
		_ = in.Close() // it ends with its input, and with it the port
		select {
		case <-ended:
		case <-time.After(8 * time.Second):
			stop()
			<-ended
		}
	}
	where := "this computer"
	if lan != nil {
		where = "the home network"
		w.url = "http://" + listen.Addr.String()
	}
	r.mu.Lock()
	r.web, r.begun = w, time.Time{}
	r.mu.Unlock()
	r.log.Info("set-up page open", "for", where, "until", time.Now().Add(setup.Lifetime).Format(time.RFC3339))
	return nil
}

func (r *runner) closeWeb() {
	r.mu.Lock()
	w := r.web
	r.web = nil
	r.mu.Unlock()
	if w != nil {
		w.close()
		r.log.Info("set-up page closed")
	}
}

// interfaces of this computer.
func interfaces() ([]setup.Interface, error) {
	way, err := defaultInterface("/")
	if err != nil {
		return nil, err
	}
	list, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []setup.Interface
	for _, i := range list {
		if i.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", i.Name, err)
		}
		x := setup.Interface{Name: i.Name, Default: i.Name == way}
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil {
				x.Prefix = append(x.Prefix, p)
			}
		}
		out = append(out, x)
	}
	return out, nil
}
