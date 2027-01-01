package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
)

// The service without rights can ask for an update: it writes the flag, gatecontrol-agent-update.path starts the unit. All the flag
// can say is "look now" or "look, it is the nightly one". Whoever takes over the service or GateControl gets nothing more with it than
// the newest release signed by this project, a little earlier.

// Auto is the content of the flag for the nightly update. Everything else means now.
const Auto = "auto"

const (
	// Ripe is how long a release has to be out before it is installed at night.
	Ripe = 72 * time.Hour
	// mostAsked within askedSpan: a service gone wild does not keep this computer busy.
	mostAsked = 6
	askedSpan = time.Hour
)

// Ask writes the flag.
func Ask(path string, auto bool) error {
	what := "now"
	if auto {
		what = Auto
	}
	return config.WriteFileAtomic(path, []byte(what+"\n"), 0o600)
}

// AskRoot says that root asked on the command line: that goes before everything the service wants. dir: RunDir.
func AskRoot(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- everybody may read the progress
		return err
	}
	return os.WriteFile(filepath.Join(dir, "root"), nil, 0o600)
}

// TakeRoot: did root ask? Once.
func TakeRoot(dir string) bool { return os.Remove(filepath.Join(dir, "root")) == nil }

// TakeOrder removes the flag and says what it was: asked false when there was none (the command line started the unit).
func TakeOrder(path string) (asked, auto bool, err error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // #nosec G304 -- a fixed path
	if errors.Is(err, os.ErrNotExist) {
		return false, false, nil
	}
	var b []byte
	if err == nil {
		// (only a plain file: reading a pipe somebody holds open would never end)
		if fi, serr := f.Stat(); serr == nil && fi.Mode().IsRegular() {
			b, _ = io.ReadAll(io.LimitReader(f, 16))
		}
		_ = f.Close()
	}
	// (whatever it is: it has to go, or systemd starts the unit again and again)
	if err := os.RemoveAll(path); err != nil {
		return true, false, err
	}
	return true, string(b) == Auto+"\n", nil
}

// memory is what the root part keeps in its own directory.
type memory struct {
	Asked  []time.Time `json:"asked,omitempty"`
	Failed string      `json:"failed,omitempty"` // a version that did not run here: not once more at night
}

func (u *Updater) memory() string { return filepath.Join(u.Dir, "memory.json") }

func (u *Updater) recall() (m memory) {
	b, err := os.ReadFile(u.memory())
	if err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func (u *Updater) keep(m memory) {
	b, err := json.Marshal(m)
	if err == nil {
		err = config.WriteFileAtomic(u.memory(), b, 0o600)
	}
	if err != nil {
		u.Log.Warn("cannot remember", "err", err)
	}
}

// TooOften counts an order of the service.
func (u *Updater) TooOften() bool {
	m, now := u.recall(), time.Now()
	var recent []time.Time
	for _, t := range m.Asked {
		if d := now.Sub(t); d >= 0 && d < askedSpan {
			recent = append(recent, t)
		}
	}
	if len(recent) >= mostAsked {
		return true
	}
	m.Asked = append(recent, now)
	u.keep(m)
	return false
}

// Refuse ends an order before it began.
func (u *Updater) Refuse(code string) Progress {
	u.p = Progress{V: ProgressVersion, State: Failed, Step: StepLook, From: u.Installed, Code: code}
	u.report()
	return u.p
}

// ripe is the newest release that is out long enough ("": none). When it was published GitHub says; the signature, which nobody can
// date back, has to be as old (update).
func (u *Updater) ripe(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.List, nil)
	if err != nil {
		return "", because(ErrInternal, err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	res, err := u.HTTP.Do(req)
	if err != nil {
		return "", because(ErrOffline, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return "", because(ErrOffline, fmt.Errorf("the list of releases: %s", res.Status))
	}
	var list []struct {
		Tag        string    `json:"tag_name"`
		Published  time.Time `json:"published_at"`
		Draft      bool      `json:"draft"`
		Prerelease bool      `json:"prerelease"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&list); err != nil {
		return "", because(ErrOffline, err)
	}
	best, failed := "", u.recall().Failed
	for _, r := range list {
		v := ""
		if len(r.Tag) > 1 && r.Tag[0] == 'v' {
			v = r.Tag[1:]
		}
		if r.Draft || r.Prerelease || time.Since(r.Published) < Ripe || v == failed || !Newer(v, u.Installed) {
			continue
		}
		if best == "" || Newer(v, best) {
			best = v
		}
	}
	return best, nil
}
