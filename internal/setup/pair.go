package setup

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/api"
)

// PairLife: so long a code to confirm is good (GateControl decides, this is only when to stop asking).
const PairLife = 10 * time.Minute

// pairs is what the helper knows about confirming in GateControl (h.mu).
type pairs struct {
	n      int // counts the requests: an answer to an older one is for nobody
	cancel context.CancelFunc
	order  *Order // that waits
	used   bool   // this set-up is confirmed, not typed in
	none   bool   // this GateControl does not know it
	kept   *kept
}

// kept: confirmed, but something on this computer was in the way. The setup code is good for a while: nobody has to confirm twice.
type kept struct {
	order     Order // as it was asked for
	confirmed Order // as it was confirmed
	code      string
	until     time.Time
}

func (p *pairs) stop() {
	p.n++
	if p.cancel != nil {
		p.cancel()
	}
	p.cancel, p.order = nil, nil
}

// Pair asks GateControl for a code to show, and connects when it was confirmed there: with what was confirmed, nothing else. Asked
// again with the same choice it goes on with the code that waits.
func (h *Helper) Pair(ctx context.Context, o Order) error {
	return h.pair(ctx, o, func() bool { return true })
}

// pair: more says whether another code may be asked for.
func (h *Helper) pair(ctx context.Context, o Order, more func() bool) error {
	o.Code = ""
	a, wrong := h.checked(&o)
	if wrong != "" {
		return h.refuse(wrong)
	}
	h.mu.Lock()
	if h.busy || h.stage >= stageShare {
		h.mu.Unlock()
		return errors.New("busy")
	}
	if h.pairs.order != nil && *h.pairs.order == o {
		h.mu.Unlock()
		return nil
	}
	k := h.pairs.kept
	again := k != nil && k.order == o && time.Now().Before(k.until)
	if !again && !more() { // (the code that waits stays)
		h.mu.Unlock()
		return errors.New("too_many")
	}
	h.pairs.stop()
	h.pairs.used, h.pairs.none = true, false
	if again {
		h.begin(ctx, k.confirmed, k.code)
		h.mu.Unlock()
		return nil
	}
	h.pairs.kept = nil
	ctx, h.pairs.cancel = context.WithCancel(ctx)
	h.pairs.order = &o
	n := h.pairs.n
	h.details = []string{"gatecontrol-agent " + h.Machine.Version(), "GateControl: " + o.Server, h.t("Konto: ", "Account: ") + o.Account}
	h.state = State{Phase: PhaseWaiting}
	h.mu.Unlock()

	p, err := h.Machine.StartPairing(ctx, o, a)
	h.mu.Lock()
	defer h.mu.Unlock()
	if n != h.pairs.n {
		return nil // chosen anew in the meantime
	}
	if errors.Is(err, api.ErrNoPairing) {
		h.pairs.stop()
		h.pairs.used, h.pairs.none = false, true
		h.state = State{Phase: PhaseIdle}
		return nil
	}
	if err != nil {
		h.pairOver(err)
		return nil
	}
	h.state = State{Phase: PhaseWaiting, Pairing: &Pairing{Code: p.Code, Link: p.Link, QR: QR(p.Link), Server: o.Server, Name: o.Name, Account: o.Account, Tmux: o.Tmux, Desktop: o.Desktop}}
	h.wg.Add(1)
	go func() { defer h.wg.Done(); h.await(ctx, n, o, p) }()
	return nil
}

// pairOver: nothing came of it (h.mu is held).
func (h *Helper) pairOver(err error) {
	code := codeOf(err)
	h.Log.Warn("not confirmed", "code", code)
	h.pairs.stop()
	h.state = State{Phase: PhaseFailed, Problem: h.problem(code)}
	h.details = append(h.details, time.Now().Format(time.RFC3339)+" "+clip(err.Error(), 1000))
}

// await the confirmation.
func (h *Helper) await(ctx context.Context, n int, o Order, p *api.Pairing) {
	end := time.Now().Add(PairLife)
	wait := h.pairPause(p.Interval)
	for {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		a, err := h.Machine.PollPairing(ctx, o.Server, p)
		over := err
		var c *Coded
		switch {
		case ctx.Err() != nil:
			return
		case err == nil && a.Status == "approved":
			if _, ok := NormalizeCode(a.Code); !ok || a.Order.Account != o.Account || a.Order.Tmux != o.Tmux || a.Order.Desktop != o.Desktop {
				over = &Coded{"pair_changed", ""}
				break
			}
			h.confirmed(ctx, n, o, a)
			return
		case err == nil && a.Status == "declined":
			over = &Coded{"pair_declined", ""}
		case time.Now().After(end):
			over = &Coded{"pair_expired", ""}
		case err == nil:
			if a.Interval > 0 {
				wait = h.pairPause(a.Interval)
			}
			continue
		case errors.As(err, &c) && c.Code != "slow_down" && c.Code != "pair_busy" && c.Code != "unreachable" && c.Code != "dns" && c.Code != "pair_failed":
			// GateControl has decided
		default: // it did not answer: asked again
			continue
		}
		h.mu.Lock()
		if n == h.pairs.n {
			h.pairOver(over)
		}
		h.mu.Unlock()
		return
	}
}

func (h *Helper) pairPause(seconds int) time.Duration {
	return api.Pause(seconds) * h.Tick / time.Second // (tests are faster)
}

func (h *Helper) confirmed(ctx context.Context, n int, o Order, a *api.PairAnswer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if n != h.pairs.n || h.busy {
		return
	}
	asked := o
	if ValidName(a.Order.Name) {
		o.Name = a.Order.Name // as it was shown there
	}
	// (the context of the question ends with it, the work goes on)
	h.pairs.n++
	h.pairs.order, h.pairs.cancel = nil, nil
	h.pairs.kept = &kept{order: asked, confirmed: o, code: a.Code, until: time.Now().Add(9 * time.Minute)}
	h.Log.Info("confirmed in GateControl")
	h.begin(ctx, o, a.Code)
}

// forget the confirmed code: it is used ("") or worth nothing any more.
func (h *Helper) forget(code string) {
	if code == "" || problems[code][4] == "code" {
		h.mu.Lock()
		h.pairs.kept = nil
		h.mu.Unlock()
	}
}

func (h *Helper) wasPaired() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.pairs.used }

// ── the page in the home network ──

// PINTries: after so many wrong ones the page closes.
const PINTries = 5

// LANCodes: so many codes one page in the network may ask for. (GateControl gives an address only a few in a quarter of an hour, and
// somebody who read the PIN along could use them up.)
const LANCodes = 6

// LAN is a page that is open in the network of this computer.
type LAN struct {
	Server string // fixed
	PIN    string
	Until  time.Time

	mu     sync.Mutex
	wrong  int
	codes  int
	opened bool
	shut   chan struct{}
}

// NewLAN with a PIN of its own.
func NewLAN(server string, until time.Time) *LAN {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		panic(fmt.Sprintf("no random numbers: %v", err))
	}
	return &LAN{Server: server, PIN: fmt.Sprintf("%06d", n), Until: until, shut: make(chan struct{})}
}

// Shut is closed when the PIN was wrong too often.
func (l *LAN) Shut() <-chan struct{} { return l.shut }

func (l *LAN) isOpen() bool { l.mu.Lock(); defer l.mu.Unlock(); return l.opened }

func (l *LAN) another() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.codes++
	return l.codes <= LANCodes
}

type pinAnswer struct {
	OK    bool `json:"ok"`
	Taken bool `json:"taken,omitempty"` // somebody else is in already
	Left  int  `json:"left"`
}

func (l *LAN) try(pin string) (pinAnswer, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.opened { // whether it was right is not said
		return pinAnswer{Taken: true}, nil
	}
	if l.wrong >= PINTries {
		return pinAnswer{}, nil
	}
	if subtle.ConstantTimeCompare([]byte(pin), []byte(l.PIN)) == 1 {
		l.opened = true
		return pinAnswer{OK: true}, nil
	}
	l.wrong++
	if l.wrong == PINTries {
		// (the last answer still goes out)
		time.AfterFunc(500*time.Millisecond, func() { close(l.shut) })
	}
	return pinAnswer{Left: PINTries - l.wrong}, nil
}
