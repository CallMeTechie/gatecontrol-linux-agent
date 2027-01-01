package agent

import (
	"context"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/update"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/version"
)

// UpdateInfo is the part „update“ of every report: what the button in Fernzugriff needs.
type UpdateInfo struct {
	// Can: the root part is there and takes orders.
	Can    bool   `json:"can"`
	Off    bool   `json:"off,omitempty"`    // switched off at this computer (sudo gatecontrol-agent update --remote off)
	Latest string `json:"latest,omitempty"` // the newest release, as this computer sees it
	Looked string `json:"looked,omitempty"` // when (RFC 3339)
	// Ask, Look: the last order of each kind that arrived here.
	Ask  string           `json:"ask,omitempty"`
	Look string           `json:"look,omitempty"`
	Run  *update.Progress `json:"run,omitempty"` // the last update since the computer was started
}

// UpdateAnswer is what the plugin wants. It never says what to install: only to look, to do it, or to do it at night.
type UpdateAnswer struct {
	Ask  string `json:"ask"`
	Look string `json:"look"`
	Auto bool   `json:"auto"`
	Busy bool   `json:"busy"` // somebody is connected: not now
}

// updateState of the agent (a.mu).
type updateState struct {
	latest   string
	looked   time.Time
	lookNow  bool
	nextLook time.Time
	auto     bool
	busy     bool
	run      *update.Progress
}

const (
	lookEvery = 12 * time.Hour
	lookAgain = time.Hour // after a failure
	// an update that says nothing for that long is not coming back
	updateLost = 45 * time.Minute
	nightFrom  = 3 // o'clock, the time of this computer
	nightTo    = 5
)

var orderRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func (a *Agent) canUpdate() bool {
	_, err := os.Stat(filepath.Join(a.Sys.Root, "/usr/lib/systemd/system/gatecontrol-agent-update.path"))
	return err == nil && update.ValidVersion(version.Version) && !a.updatesOff()
}

// updatesOff: the person at the computer does not want orders from GateControl (the root part looks for itself).
func (a *Agent) updatesOff() bool {
	_, err := os.Lstat(a.Store.P.UpdateOff())
	return err == nil
}

func (a *Agent) updateInfoLocked() *UpdateInfo {
	i := &UpdateInfo{Can: a.canUpdate(), Off: a.updatesOff(), Latest: a.upd.latest, Ask: a.st.UpdateAsk, Look: a.st.UpdateLook}
	if !a.upd.looked.IsZero() {
		i.Looked = a.upd.looked.UTC().Format(time.RFC3339)
	}
	if p := a.upd.run; p != nil {
		c := *p
		if c.State == update.Running && a.now().Sub(c.At) > updateLost {
			c.State, c.Code = update.Failed, update.ErrInternal
		}
		i.Run = &c
	}
	return i
}

// noteUpdate takes in what the plugin wants.
func (a *Agent) noteUpdate(u *UpdateAnswer) {
	if u == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.upd.auto, a.upd.busy = u.Auto, u.Busy
	if u.Look != "" && u.Look != a.st.UpdateLook && orderRE.MatchString(u.Look) {
		a.st.UpdateLook, a.upd.lookNow = u.Look, true
		_ = a.Store.SaveState(a.st)
	}
	if u.Ask == "" || u.Ask == a.st.UpdateAsk || !orderRE.MatchString(u.Ask) || !a.canUpdate() {
		return
	}
	// noted first: an order is carried out once, also when the service is started again in between
	a.st.UpdateAsk = u.Ask
	if err := a.Store.SaveState(a.st); err != nil {
		a.Log.Error("order for an update not noted", "err", err)
		return
	}
	a.Log.Info("an update is wanted in Fernzugriff")
	a.orderLocked(false)
	a.tellNow()
}

func (a *Agent) orderLocked(auto bool) {
	if r := a.upd.run; r != nil && r.State == update.Running && a.now().Sub(r.At) < updateLost {
		return // it is at it
	}
	if err := update.Ask(a.Store.P.UpdateApply(), auto); err != nil {
		a.Log.Error("the root part cannot be asked for an update", "err", err)
	}
}

// tellNow: the next report goes at once.
func (a *Agent) tellNow() {
	select {
	case a.beat <- struct{}{}:
	default:
	}
}

// updateLoop passes on how far an update is, looks for a new version twice a day and gives the order at night.
func (a *Agent) updateLoop(ctx context.Context) {
	if a.Timing.Update <= 0 {
		return
	}
	a.mu.Lock()
	a.upd.nextLook = a.now().Add(time.Minute + rand.N(10*time.Minute)) // #nosec G404 -- spreads the questions
	a.mu.Unlock()
	for sleep(ctx, a.Timing.Update) {
		a.updateStep(ctx)
	}
}

func (a *Agent) updateStep(ctx context.Context) {
	p, err := a.Progress()
	now := a.now()
	a.mu.Lock()
	if err == nil && p != nil && (a.upd.run == nil || *p != *a.upd.run) {
		a.upd.run = p
		a.tellNow()
	}
	look := a.upd.lookNow || !now.Before(a.upd.nextLook)
	a.upd.lookNow = false
	a.mu.Unlock()
	if look {
		v, err := a.Latest(ctx)
		a.mu.Lock()
		a.upd.nextLook = now.Add(lookEvery)
		if err != nil {
			a.upd.nextLook = now.Add(lookAgain)
			a.Log.Info("no look at the newest version", "err", err)
		} else {
			a.upd.latest, a.upd.looked = v, now
		}
		a.mu.Unlock()
		a.tellNow()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.nightLocked(now) {
		a.st.UpdateNight = now.Format(time.DateOnly)
		if err := a.Store.SaveState(a.st); err != nil {
			return
		}
		a.Log.Info("looking for an update, as every night")
		a.orderLocked(true)
	}
}

// nightLocked: switched on, the hour (every computer at its own minute), nobody here, something new, and not yet tonight.
func (a *Agent) nightLocked(now time.Time) bool {
	h := now.Hour()
	if !a.upd.auto || a.upd.busy || h < nightFrom || h >= nightTo || a.st.UpdateNight == now.Format(time.DateOnly) {
		return false
	}
	if (h-nightFrom)*60+now.Minute() < a.st.DeviceID*37%((nightTo-nightFrom)*60-10) {
		return false
	}
	return len(a.FW.Keys()) == 0 && len(a.waiting) == 0 && update.Newer(a.upd.latest, version.Version) && a.canUpdate()
}
