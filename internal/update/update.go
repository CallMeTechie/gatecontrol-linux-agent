// Package update brings a newer release of the agent onto this computer. Everything here runs as root, in a unit of its own
// (gatecontrol-agent-update.service), so that it goes on when the connection of the person who started it breaks off: that often
// runs through the very tunnel the update restarts.
//
// Nobody can hand anything in: not the address, not a version, not a file, not a checksum. The release comes from one fixed
// repository, has to be newer than the installed one, and its signature has to say that the release workflow of that repository
// built this very file under this very name (package sign). GateControl and the service without rights can at most ask to look.
//
// The package of the version that is installed is fetched and checked first: when the new one does not start, or does not find its
// way back to GateControl although the old one was connected, the computer returns to it.
package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The one place releases come from.
const Releases = "https://github.com/CallMeTechie/gatecontrol-linux-agent/releases"

// List of the releases with the time they were published (only for the nightly update).
const List = "https://api.github.com/repos/CallMeTechie/gatecontrol-linux-agent/releases?per_page=50"

// Bundle is the file of a release with the signature of its packages.
const Bundle = "gatecontrol-agent.sigstore.json"

// Unit is the service that does the update, agentUnit the agent itself.
const (
	Unit      = "gatecontrol-agent-update.service"
	agentUnit = "gatecontrol-agent.service"
)

const (
	program   = "/usr/bin/gatecontrol-agent"
	needBytes = 100 << 20
	maxFile   = 80 << 20
	maxBundle = 4 << 20
)

// Error is a reason a person can be told (texts: cmd/gatecontrol-agent).
type Error struct {
	Code string
	Err  error
}

func (e *Error) Error() string {
	if e.Err == nil {
		return e.Code
	}
	return e.Code + ": " + e.Err.Error()
}
func (e *Error) Unwrap() error { return e.Err }

func because(code string, err error) error { return &Error{Code: code, Err: err} }

// CodeOf names the reason.
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ErrInternal
}

// Reasons.
const (
	ErrOffline     = "offline"      // github.com cannot be reached
	ErrRelease     = "release"      // the release is not as it should be (a file is missing)
	ErrSignature   = "signature"    // not signed by the release workflow
	ErrNoWayBack   = "no_way_back"  // the package of the installed version cannot be had
	ErrSpace       = "space"        // the disk is full
	ErrReadOnly    = "read_only"    // the file system cannot be written
	ErrNotPackaged = "not_packaged" // not installed by apt, pacman or dnf
	ErrNotRelease  = "not_release"  // a build of somebody's own
	ErrBusy        = "busy"         // the package manager is in use
	ErrInterrupted = "interrupted"  // dpkg was interrupted earlier
	ErrInstall     = "install"      // the package manager refused
	ErrStart       = "start"        // the new version does not start
	ErrLink        = "link"         // the new version does not reach GateControl, the old one did
	ErrBack        = "back"         // … and going back failed too
	ErrOff         = "off"          // switched off at this computer for GateControl
	ErrTooOften    = "too_often"    // the service asked again and again
	ErrStopped     = "stopped"      // the computer shuts down
	ErrInternal    = "internal"
)

var versionRE = regexp.MustCompile(`^(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})$`)

// ValidVersion: X.Y.Z, nothing else.
func ValidVersion(v string) bool { return versionRE.MatchString(v) }

// Newer says whether a is newer than b (both X.Y.Z).
func Newer(a, b string) bool {
	x, y := versionRE.FindStringSubmatch(a), versionRE.FindStringSubmatch(b)
	if x == nil || y == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		m, _ := strconv.Atoi(x[i])
		n, _ := strconv.Atoi(y[i])
		if m != n {
			return m > n
		}
	}
	return false
}

// Client fetches from github.com only: https, and redirects only to where GitHub keeps the files of releases.
func Client() *http.Client {
	return &http.Client{Timeout: 15 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 5 {
			return errors.New("too many redirects")
		}
		return allowed(r.URL)
	}}
}

func allowed(u *url.URL) error {
	h := u.Hostname()
	if u.Scheme != "https" || (u.Port() != "" && u.Port() != "443") || (h != "github.com" && !strings.HasSuffix(h, ".githubusercontent.com")) {
		return fmt.Errorf("redirected to %s", u.Redacted())
	}
	return nil
}

// Latest is the version of the newest release: /releases/latest redirects to its tag.
func Latest(ctx context.Context, c *http.Client, releases string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, releases+"/latest", nil)
	if err != nil {
		return "", because(ErrInternal, err)
	}
	once := *c
	once.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := once.Do(req)
	if err != nil {
		return "", because(ErrOffline, err)
	}
	_ = res.Body.Close()
	if res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests {
		return "", because(ErrOffline, errors.New(res.Status))
	}
	v, ok := strings.CutPrefix(res.Header.Get("Location"), releases+"/tag/v")
	if !ok || !ValidVersion(v) {
		return "", because(ErrRelease, fmt.Errorf("no newest release (%s)", res.Status))
	}
	return v, nil
}

// Signed is what a signature says: the SHA-256 by file name, and when it was made.
type Signed struct {
	Files map[string]string
	At    time.Time
}

// Service is what the agent says about itself (the part of its status that counts here).
type Service struct {
	Version     string    `json:"version"`
	Since       time.Time `json:"since"`
	Registered  bool      `json:"registered"`
	LastContact time.Time `json:"lastContact"`
}

// Updater does one update.
type Updater struct {
	Installed string // the version that is installed
	GOARCH    string
	Releases  string
	List      string
	Auto      bool // the nightly one: only what is out for a while
	HTTP      *http.Client
	// Verify checks a bundle and says what it signs. It fails when it was not made by the release workflow.
	Verify func(ctx context.Context, bundle []byte) (*Signed, error)
	Dir    string // only root can look into it
	// Run runs a program of the system and returns what it printed.
	Run      func(ctx context.Context, name string, args ...string) (string, error)
	LookPath func(string) (string, error)
	Status   func(context.Context) (*Service, error)
	Free     func(dir string) (free uint64, readOnly bool, err error)
	Report   func(Progress)
	Log      *slog.Logger
	// how long things may take (tests shorten it)
	Tick, StartWait, LinkWait, LockWait time.Duration
	PacmanLock                          string

	p Progress
}

func (u *Updater) step(s string) {
	u.p.Step = s
	u.report()
}

func (u *Updater) report() {
	u.p.At = time.Now().UTC()
	u.Report(u.p)
}

// Update does it all and reports the end → the last report.
func (u *Updater) Update(ctx context.Context) Progress {
	u.p = Progress{V: ProgressVersion, State: Running, From: u.Installed}
	u.step(StepLook)
	err := u.update(ctx)
	switch {
	case err == nil && u.p.To == "":
		u.p.State = Nothing
	case err == nil:
		u.p.State = Done
	default:
		if ctx.Err() != nil && !u.p.Changed {
			err = because(ErrStopped, err)
		}
		u.p.State, u.p.Code = Failed, CodeOf(err)
		u.Log.Error("the agent was not updated", "err", err, "from", u.p.From, "to", u.p.To, "back", u.p.Back)
	}
	u.report()
	return u.p
}

func (u *Updater) update(ctx context.Context) error {
	if !ValidVersion(u.Installed) {
		return because(ErrNotRelease, nil)
	}
	pm, err := u.manager(ctx)
	if err != nil {
		return err
	}
	var to string
	if u.Auto {
		to, err = u.ripe(ctx)
	} else {
		to, err = Latest(ctx, u.HTTP, u.Releases)
	}
	if err != nil {
		return err
	}
	if !Newer(to, u.Installed) {
		u.Log.Info("nothing newer", "installed", u.Installed, "newest", to)
		return nil
	}
	u.p.To = to
	u.Log.Info("updating the agent", "from", u.Installed, "to", to)
	if err := u.space(); err != nil {
		return err
	}

	u.step(StepLoad)
	defer u.clean()
	u.clean()
	next, err := u.fetch(ctx, pm, to)
	if err != nil {
		return err
	}
	last, err := u.fetch(ctx, pm, u.Installed)
	if err != nil {
		return because(ErrNoWayBack, err)
	}

	before := u.look(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// From here on it is brought to an end, whoever wants the unit to stop.
	ctx = context.WithoutCancel(ctx)
	u.step(StepInstall)
	if err := pm.install(ctx, u, next, false); err != nil {
		if code := CodeOf(err); code == ErrBusy || code == ErrInterrupted {
			return err // it did not even begin
		}
		if u.version(ctx) == u.Installed && u.healthy(ctx, u.Installed, before) == nil {
			return err
		}
		return u.back(ctx, pm, last, before, err)
	}
	u.p.Changed = true
	u.step(StepStart)
	if err := u.healthy(ctx, to, before); err != nil {
		u.reason(ctx)
		return u.back(ctx, pm, last, before, err)
	}
	u.Log.Info("the agent is updated", "from", u.Installed, "to", to)
	return nil
}

// back returns to the version that was there → why, always an error.
func (u *Updater) back(ctx context.Context, pm *manager, last string, before seen, why error) error {
	u.Log.Warn("going back", "to", u.Installed, "why", why)
	m := u.recall()
	m.Failed = u.p.To
	u.keep(m)
	u.step(StepBack)
	if err := pm.install(ctx, u, last, true); err != nil {
		return because(ErrBack, errors.Join(why, err))
	}
	// (when GateControl itself is away it cannot be asked for now either)
	before.linked = false
	if err := u.healthy(ctx, u.Installed, before); err != nil {
		u.reason(ctx)
		return because(ErrBack, errors.Join(why, err))
	}
	u.p.Back, u.p.Changed = true, false
	return why
}

// reason puts the last words of the service into the log of the update: that is where the person is sent.
func (u *Updater) reason(ctx context.Context) {
	out, err := u.Run(ctx, "journalctl", "--no-pager", "-o", "cat", "-n", "25", "-u", agentUnit)
	if err != nil {
		return
	}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		u.Log.Warn("gatecontrol-agent said: " + l)
	}
}

// ── where it comes from ──

func (u *Updater) space() error {
	for _, dir := range []string{u.Dir, filepath.Dir(program)} {
		free, ro, err := u.Free(dir)
		if err != nil {
			return because(ErrInternal, err)
		}
		if ro {
			u.p.Path = dir
			return because(ErrReadOnly, errors.New(dir))
		}
		if free < needBytes {
			u.p.Path, u.p.FreeMB, u.p.NeedMB = dir, int(free>>20), needBytes>>20 // #nosec G115 -- below needBytes
			return because(ErrSpace, fmt.Errorf("%s: %d MB", dir, free>>20))
		}
	}
	return nil
}

func (u *Updater) clean() {
	for _, pattern := range []string{"gatecontrol-agent*", ".gatecontrol-agent*"} {
		files, _ := filepath.Glob(filepath.Join(u.Dir, pattern))
		for _, f := range files {
			_ = os.Remove(f)
		}
	}
}

// fetch gets the package of a version and checks it → its path.
func (u *Updater) fetch(ctx context.Context, pm *manager, v string) (string, error) {
	name := pm.file(v)
	base := u.Releases + "/download/v" + v + "/"
	var sig bytes.Buffer
	if _, err := u.get(ctx, base+Bundle, &sig, maxBundle); err != nil {
		return "", err
	}
	signed, err := u.Verify(ctx, sig.Bytes())
	if err != nil {
		return "", because(ErrSignature, err)
	}
	if u.Auto && v != u.Installed && time.Since(signed.At) < Ripe {
		return "", because(ErrRelease, fmt.Errorf("%s is said to be old, but was signed at %s", v, signed.At))
	}
	// The name carries the version and is signed with the content: an old package under a new name does not get through.
	want := signed.Files[name]
	if len(want) != 2*sha256.Size {
		return "", because(ErrSignature, fmt.Errorf("the signature of %s does not name %s", v, name))
	}
	path := filepath.Join(u.Dir, name)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600) // #nosec G304 -- a fixed name in a directory of root
	if err != nil {
		return "", because(ErrInternal, err)
	}
	sum, err := u.get(ctx, base+name, f, maxFile)
	if cerr := f.Close(); err == nil && cerr != nil {
		err = disk(cerr)
	}
	if err != nil {
		return "", err
	}
	if sum != want {
		return "", because(ErrSignature, fmt.Errorf("%s is not the file that was signed", name))
	}
	u.Log.Info("the signature is right", "file", name, "sha256", sum, "signed", signed.At)
	return path, nil
}

// writing tells a full disk from a broken line.
type writing struct {
	w   io.Writer
	err error
}

func (w *writing) Write(b []byte) (int, error) {
	n, err := w.w.Write(b)
	if err != nil {
		w.err = err
	}
	return n, err
}

func disk(err error) error {
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return because(ErrSpace, err)
	}
	return because(ErrInternal, err)
}

func (u *Updater) get(ctx context.Context, from string, to io.Writer, most int64) (sum string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, from, nil)
	if err != nil {
		return "", because(ErrInternal, err)
	}
	res, err := u.HTTP.Do(req)
	if err != nil {
		return "", because(ErrOffline, err)
	}
	defer func() { _ = res.Body.Close() }()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return "", because(ErrRelease, fmt.Errorf("%s is missing", from))
	default:
		return "", because(ErrOffline, fmt.Errorf("%s: %s", from, res.Status))
	}
	h := sha256.New()
	w := &writing{w: to}
	n, err := io.Copy(io.MultiWriter(h, w), io.LimitReader(res.Body, most+1))
	if w.err != nil {
		return "", disk(w.err)
	}
	if err != nil {
		return "", because(ErrOffline, err)
	}
	if n > most {
		return "", because(ErrRelease, fmt.Errorf("%s is too large", from))
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// ── how it is afterwards ──

// seen is what the service was like before.
type seen struct {
	active bool // it ran
	linked bool // and was signed in at GateControl
}

func (u *Updater) look(ctx context.Context) seen {
	_, err := u.Run(ctx, "systemctl", "is-active", "--quiet", agentUnit)
	s := seen{active: err == nil}
	if st, err := u.Status(ctx); s.active && err == nil {
		s.linked = st.Registered && time.Since(st.LastContact) < 3*time.Minute
	}
	return s
}

// version asks the program that is installed now.
func (u *Updater) version(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := u.Run(ctx, program, "version")
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(out), "gatecontrol-agent ")
}

// healthy waits until the version v works as the one before did: the program runs at all; where the service ran it answers, and
// still does a moment later without having been started again; where it was signed in at GateControl it is again.
func (u *Updater) healthy(ctx context.Context, v string, before seen) error {
	if got := u.version(ctx); got != v {
		return because(ErrStart, fmt.Errorf("the installed program says it is %q, not %s", got, v))
	}
	if !before.active {
		return nil
	}
	// The package restarts a service that runs. One that gave up in between it leaves alone; and should the old version still answer,
	// the package did not restart it.
	do := "start"
	if st, err := u.Status(ctx); err == nil && st.Version != v {
		do = "restart"
	}
	for _, args := range [][]string{{"daemon-reload"}, {"reset-failed", agentUnit}, {do, "--no-block", agentUnit}} {
		_, _ = u.Run(ctx, "systemctl", args...)
	}
	var since time.Time
	steady := 0
	begin := time.Now()
	for {
		st, err := u.Status(ctx)
		switch {
		case err != nil || st.Version != v:
			steady = 0
		case steady == 0 || !st.Since.Equal(since):
			since, steady = st.Since, 1
		default:
			steady++
		}
		if steady > 3 && (st.Registered || !before.linked) {
			return nil
		}
		waited := time.Since(begin)
		if steady <= 3 && waited > u.StartWait {
			if err == nil {
				err = errors.New("it does not stay up")
			}
			return because(ErrStart, err)
		}
		if waited > u.LinkWait {
			return because(ErrLink, errors.New("GateControl does not answer the new version"))
		}
		time.Sleep(u.Tick)
	}
}
