package update

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestNewer(t *testing.T) {
	for _, x := range []struct {
		a, b string
		want bool
	}{{"1.5.1", "1.5.0", true}, {"1.10.0", "1.9.9", true}, {"2.0.0", "1.99.99", true}, {"1.5.0", "1.5.0", false}, {"1.4.9", "1.5.0", false},
		{"v1.6.0", "1.5.0", false}, {"1.6", "1.5.0", false}, {"1.6.0-rc1", "1.5.0", false}, {"01.6.0", "1.5.0", false}, {"", "1.5.0", false}, {"1.6.0", "0.0.0-dev", false}, {"1.6.0\n", "1.5.0", false}} {
		if got := Newer(x.a, x.b); got != x.want {
			t.Errorf("%q newer than %q: %v", x.a, x.b, got)
		}
	}
}

func TestRedirects(t *testing.T) {
	for u, ok := range map[string]bool{"https://github.com/x": true, "https://release-assets.githubusercontent.com/x": true, "https://github.com:443/x": true,
		"http://github.com/x": false, "https://github.com.example.org/x": false, "https://githubusercontent.com.example.org/": false, "https://evilgithubusercontent.com/": false,
		"https://gate.example.org/": false, "https://github.com:8443/x": false, "https://github.com@example.org/x": false} {
		p, err := url.Parse(u)
		if err != nil {
			t.Fatal(err)
		}
		if (allowed(p) == nil) != ok {
			t.Errorf("%s: %v", u, !ok)
		}
	}
}

// box is a computer with apt and the release page of a project.
type box struct {
	t       *testing.T
	srv     *httptest.Server
	dir     string
	latest  string
	list    string
	at      time.Time // when everything was signed
	files   map[string]string
	signed  map[string]map[string]string // version → what its signature names
	sigErr  error
	tool    string // dpkg-query | pacman | rpm
	arch    string
	mu      sync.Mutex
	has     string // the version that is installed
	runs    bool
	linked  bool
	since   time.Time
	answers string            // the version that runs, when the package does not restart the service ("": it does)
	broken  map[string]string // version → "start" | "link" | "flap"
	refuse  map[string]string // version → what the package manager says instead of installing it
	free    uint64
	readOnl bool
	ran     []string
	steps   []string
	onRun   func(string)
}

func newBox(t *testing.T) *box {
	b := &box{t: t, dir: t.TempDir(), latest: "1.8.0", at: time.Now().Add(-100 * time.Hour), files: map[string]string{}, signed: map[string]map[string]string{}, tool: "dpkg-query", arch: "amd64",
		has: "1.7.0", runs: true, linked: true, since: time.Now(), broken: map[string]string{}, refuse: map[string]string{}, free: 1 << 30}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/list" {
			_, _ = io.WriteString(w, b.list)
			return
		}
		if r.URL.Path == "/r/latest" {
			w.Header().Set("Location", b.srv.URL+"/r/tag/v"+b.latest)
			w.WriteHeader(http.StatusFound)
			return
		}
		c, ok := b.files[strings.TrimPrefix(r.URL.Path, "/r/download/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, c)
	}))
	t.Cleanup(b.srv.Close)
	for _, v := range []string{"1.6.0", "1.7.0", "1.8.0"} {
		b.release(v)
	}
	return b
}

func (b *box) release(v string) {
	b.signed[v] = map[string]string{}
	for _, m := range []manager{{"apt", "amd64"}, {"apt", "arm64"}, {"apt", "armhf"}, {"pacman", "x86_64"}, {"dnf", "x86_64"}} {
		c := "package " + m.file(v)
		b.files["v"+v+"/"+m.file(v)] = c
		b.signed[v][m.file(v)] = fmt.Sprintf("%x", sha256.Sum256([]byte(c)))
	}
	b.files["v"+v+"/"+Bundle] = v
}

func (b *box) run(_ context.Context, name string, args ...string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	line := strings.Join(append([]string{name}, args...), " ")
	b.ran = append(b.ran, line)
	if b.onRun != nil {
		b.onRun(line)
	}
	switch {
	case name == b.tool:
		if name == "pacman" && args[0] == "-U" {
			break
		}
		return "gatecontrol-agent: /usr/bin/gatecontrol-agent\n", nil
	case name == program:
		return "gatecontrol-agent " + b.has + "\n", nil
	case name == "systemctl" && args[0] == "is-active":
		if !b.runs {
			return "", errors.New("inactive")
		}
		return "", nil
	case name == "systemctl":
		if args[0] == "restart" {
			b.answers = b.has
		}
		return "", nil
	case name == "journalctl":
		return "panic: no\n", nil
	}
	if slices.Contains([]string{"apt-get", "pacman", "dnf"}, name) {
		file := args[len(args)-1]
		c, err := os.ReadFile(file)
		if err != nil {
			b.t.Error(err)
		}
		for v := range b.signed {
			if strings.Contains(string(c), "-"+v+"-1") || strings.Contains(string(c), "_"+v+"-1") {
				if s := b.refuse[v]; s != "" {
					return s, errors.New("exit status 100")
				}
				if Newer(b.has, v) && !strings.Contains(line, "--allow-downgrades") && !strings.Contains(line, "downgrade") && name != "pacman" {
					b.t.Error("a step back without saying so:", line)
				}
				b.has, b.since = v, time.Now()
				return "", nil
			}
		}
		b.t.Error("installs something unknown:", string(c))
	}
	return "", errors.New("not there")
}

func (b *box) updater() *Updater {
	return &Updater{Installed: b.has, GOARCH: b.arch, Releases: b.srv.URL + "/r", List: b.srv.URL + "/list", HTTP: &http.Client{}, Dir: b.dir, Run: b.run,
		Verify: func(_ context.Context, x []byte) (*Signed, error) {
			if b.sigErr != nil {
				return nil, b.sigErr
			}
			return &Signed{Files: b.signed[string(x)], At: b.at}, nil
		},
		LookPath: func(s string) (string, error) {
			if s == b.tool || s == "apt-get" || s == "dnf" {
				return s, nil
			}
			return "", errors.New("no")
		},
		Status: func(context.Context) (*Service, error) {
			b.mu.Lock()
			defer b.mu.Unlock()
			how := b.broken[b.has]
			if !b.runs || how == "start" {
				return nil, errors.New("no answer")
			}
			since := b.since
			if how == "flap" {
				since = time.Now()
			}
			v := b.has
			if b.answers != "" {
				v = b.answers
			}
			return &Service{Version: v, Since: since, Registered: b.linked && how != "link", LastContact: time.Now()}, nil
		},
		Free:   func(string) (uint64, bool, error) { return b.free, b.readOnl, nil },
		Report: func(p Progress) { b.steps = append(b.steps, p.Step+":"+p.State) },
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)), Tick: time.Millisecond, StartWait: 60 * time.Millisecond, LinkWait: 120 * time.Millisecond, LockWait: 30 * time.Millisecond,
		PacmanLock: filepath.Join(b.dir, "db.lck"),
	}
}

func (b *box) installed() (n int) {
	for _, l := range b.ran {
		if strings.HasPrefix(l, "apt-get") || strings.HasPrefix(l, "dnf") || strings.HasPrefix(l, "pacman -U") {
			n++
		}
	}
	return n
}

func (b *box) want(state, code, has string) Progress {
	b.t.Helper()
	p := b.updater().Update(context.Background())
	if p.State != state || p.Code != code || b.has != has {
		b.t.Errorf("%s %s, %s is installed; wanted %s %s %s", p.State, p.Code, b.has, state, code, has)
	}
	left, _ := filepath.Glob(filepath.Join(b.dir, "*gatecontrol*"))
	if len(left) > 0 {
		b.t.Error("left behind:", left)
	}
	return p
}

func TestUpdate(t *testing.T) {
	b := newBox(t)
	p := b.want(Done, "", "1.8.0")
	if p.From != "1.7.0" || p.To != "1.8.0" || p.Back {
		t.Error(p)
	}
	if got := strings.Join(b.steps, " "); got != "look:run load:run install:run start:run start:done" {
		t.Error(got)
	}
	for _, x := range [][3]string{{"pacman", "amd64", "gatecontrol-agent-1.8.0-1-x86_64.pkg.tar.zst"}, {"rpm", "amd64", "gatecontrol-agent-1.8.0-1.x86_64.rpm"}, {"dpkg-query", "arm", "gatecontrol-agent_1.8.0-1_armhf.deb"}, {"dpkg-query", "arm64", "gatecontrol-agent_1.8.0-1_arm64.deb"}} {
		b := newBox(t)
		b.tool, b.arch = x[0], x[1]
		b.want(Done, "", "1.8.0")
		if !strings.Contains(strings.Join(b.ran, "\n"), "/"+x[2]) {
			t.Error(x, b.ran)
		}
	}
	b = newBox(t) // not set up yet: nothing to wait for
	b.runs = false
	b.want(Done, "", "1.8.0")
}

// A package that leaves the old version running (Arch, up to 1.5.1): restarted here.
func TestPackageDoesNotRestart(t *testing.T) {
	b := newBox(t)
	b.answers = "1.7.0"
	b.want(Done, "", "1.8.0")
	if b.answers != "1.8.0" {
		t.Error("the old version still runs")
	}
}

func TestNeverBack(t *testing.T) {
	for _, v := range []string{"1.7.0", "1.6.0", "1.8", "1.8.0/../../evil", "99"} {
		b := newBox(t)
		b.latest = v
		p := b.updater().Update(context.Background())
		if p.To != "" || b.installed() > 0 {
			t.Error(v, p)
		}
	}
}

func TestNothingIsTouched(t *testing.T) {
	for name, x := range map[string]struct {
		code   string
		change func(*box)
	}{
		"no connection":     {ErrOffline, func(b *box) { b.srv.Close() }},
		"signature wrong":   {ErrSignature, func(b *box) { b.sigErr = errors.New("no") }},
		"package exchanged": {ErrSignature, func(b *box) { b.files["v1.8.0/gatecontrol-agent_1.8.0-1_amd64.deb"] = "evil" }},
		"old package under a new name": {ErrSignature, func(b *box) {
			b.files["v1.8.0/"+Bundle], b.files["v1.8.0/gatecontrol-agent_1.8.0-1_amd64.deb"] = "1.6.0", b.files["v1.6.0/gatecontrol-agent_1.6.0-1_amd64.deb"]
		}},
		"not signed":                {ErrRelease, func(b *box) { delete(b.files, "v1.8.0/"+Bundle) }},
		"package missing":           {ErrRelease, func(b *box) { delete(b.files, "v1.8.0/gatecontrol-agent_1.8.0-1_amd64.deb") }},
		"no way back":               {ErrNoWayBack, func(b *box) { delete(b.files, "v1.7.0/"+Bundle) }},
		"disk full":                 {ErrSpace, func(b *box) { b.free = 12 << 20 }},
		"read only":                 {ErrReadOnly, func(b *box) { b.readOnl = true }},
		"a build of somebody's own": {ErrNotRelease, func(b *box) { b.has = "0.0.0-dev" }},
		"copied by hand":            {ErrNotPackaged, func(b *box) { b.tool = "nothing" }},
		"no package for it":         {ErrNotPackaged, func(b *box) { b.arch = "riscv64" }},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBox(t)
			x.change(b)
			b.want(Failed, x.code, b.has)
			if b.installed() > 0 {
				t.Error("it installed something")
			}
		})
	}
	b := newBox(t)
	b.free = 12 << 20
	if p := b.want(Failed, ErrSpace, "1.7.0"); p.FreeMB != 12 || p.NeedMB != 100 || p.Path == "" {
		t.Error(p)
	}
}

func TestPackageManagerRefuses(t *testing.T) {
	for says, code := range map[string]string{
		"E: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 7 (apt)":             ErrBusy,
		"E: dpkg was interrupted, you must manually run 'dpkg --configure -a' to correct the problem.": ErrInterrupted,
		"cannot copy extracted data: No space left on device":                                          ErrSpace,
		"something else": ErrInstall,
	} {
		b := newBox(t)
		b.refuse["1.8.0"] = says
		if p := b.want(Failed, code, "1.7.0"); p.Back || p.Changed {
			t.Error(p)
		}
	}
	b := newBox(t)
	b.tool = "pacman"
	if err := os.WriteFile(filepath.Join(b.dir, "db.lck"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	b.want(Failed, ErrBusy, "1.7.0")
}

func TestReturns(t *testing.T) {
	for how, code := range map[string]string{"start": ErrStart, "flap": ErrStart, "link": ErrLink} {
		b := newBox(t)
		b.broken["1.8.0"] = how
		if p := b.want(Failed, code, "1.7.0"); !p.Back || p.Changed {
			t.Error(how, p)
		}
	}
	b := newBox(t) // GateControl was away before as well: no reason to return
	b.broken["1.8.0"], b.linked = "link", false
	b.want(Done, "", "1.8.0")
	b = newBox(t)
	b.broken["1.8.0"], b.refuse["1.7.0"] = "start", "no"
	if p := b.want(Failed, ErrBack, "1.8.0"); p.Back || !p.Changed {
		t.Error(p)
	}
}

// Whoever stops the unit during the installation waits for its end; before that it stops at once.
func TestStopped(t *testing.T) {
	b := newBox(t)
	ctx, stop := context.WithCancel(context.Background())
	b.onRun = func(l string) {
		if strings.HasPrefix(l, "apt-get") {
			stop()
		}
	}
	if p := b.updater().Update(ctx); p.State != Done || b.has != "1.8.0" {
		t.Error(p)
	}
	b = newBox(t)
	ctx, stop = context.WithCancel(context.Background())
	b.onRun = func(l string) {
		if strings.HasPrefix(l, "dpkg-query") {
			stop()
		}
	}
	if p := b.updater().Update(ctx); p.State != Failed || p.Code != ErrStopped || b.installed() > 0 {
		t.Error(p)
	}
}

func TestProgressFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "p.json")
	if p, err := ReadProgress(f); p != nil || err != nil {
		t.Error(p, err)
	}
	if err := (Progress{V: 1, Run: "a", State: Done}).Write(f); err != nil {
		t.Fatal(err)
	}
	if p, err := ReadProgress(f); err != nil || !p.Ended() || p.Run != "a" {
		t.Error(p, err)
	}
	b, _ := json.Marshal(Progress{V: 9})
	_ = os.WriteFile(f, b, 0o600)
	if p, _ := ReadProgress(f); p != nil {
		t.Error("another version is read")
	}
}

func TestAtNight(t *testing.T) {
	days := func(n int) string {
		return time.Now().Add(-time.Duration(n) * 24 * time.Hour).UTC().Format(time.RFC3339)
	}
	night := func(b *box) Progress {
		u := b.updater()
		u.Auto = true
		return u.Update(context.Background())
	}
	b := newBox(t)
	b.release("1.7.5")
	b.list = `[{"tag_name":"v1.8.0","published_at":"` + days(1) + `"},{"tag_name":"v1.7.5","published_at":"` + days(4) + `"},{"tag_name":"v1.7.4","published_at":"` + days(9) + `"},{"tag_name":"v1.9.0","draft":true,"published_at":"` + days(9) + `"},{"tag_name":"v1.9.1","prerelease":true,"published_at":"` + days(9) + `"},{"tag_name":"evil","published_at":"` + days(9) + `"}]`
	if p := night(b); p.State != Done || b.has != "1.7.5" {
		t.Error("the newest that is out for three days:", p, b.has)
	}
	// too young by its signature, whatever the list says
	b = newBox(t)
	b.list, b.at = `[{"tag_name":"v1.8.0","published_at":"`+days(9)+`"}]`, time.Now().Add(-time.Hour)
	if p := night(b); p.State != Failed || p.Code != ErrRelease || b.installed() > 0 {
		t.Error(p)
	}
	// what did not run here is not tried every night; by hand it is
	b = newBox(t)
	b.list, b.broken["1.8.0"] = `[{"tag_name":"v1.8.0","published_at":"`+days(9)+`"}]`, "start"
	if p := night(b); p.Code != ErrStart || !p.Back {
		t.Error(p)
	}
	n := b.installed()
	if p := night(b); p.State != Nothing || b.installed() != n {
		t.Error(p)
	}
	delete(b.broken, "1.8.0")
	b.want(Done, "", "1.8.0")
}

func TestOrders(t *testing.T) {
	f := filepath.Join(t.TempDir(), "update.apply")
	if asked, _, err := TakeOrder(f); asked || err != nil {
		t.Error("nobody asked")
	}
	secret := filepath.Join(t.TempDir(), "secret")
	_ = os.WriteFile(secret, []byte("auto\n"), 0o600)
	for name, x := range map[string]struct {
		make func() error
		auto bool
	}{
		"now":       {func() error { return Ask(f, false) }, false},
		"night":     {func() error { return Ask(f, true) }, true},
		"something": {func() error { return os.WriteFile(f, []byte("auto\nhttps://example.org/evil.deb"), 0o600) }, false},
		"a link":    {func() error { return os.Symlink(secret, f) }, false},
		"a pipe that somebody holds open": {func() error {
			if err := syscall.Mkfifo(f, 0o600); err != nil {
				return err
			}
			w, err := os.OpenFile(f, os.O_RDWR, 0)
			if err == nil {
				t.Cleanup(func() { _ = w.Close() })
			}
			return err
		}, false},
		"a folder": {func() error { return os.MkdirAll(filepath.Join(f, "x"), 0o700) }, false},
	} {
		if err := x.make(); err != nil {
			t.Fatal(err)
		}
		if asked, auto, err := TakeOrder(f); !asked || auto != x.auto || err != nil {
			t.Error(name, asked, auto, err)
		}
		if _, err := os.Lstat(f); err == nil {
			t.Error(name, "is still there")
		}
	}
	if _, err := os.Stat(secret); err != nil {
		t.Error("the target of the link went")
	}
	run := filepath.Join(t.TempDir(), "run")
	if TakeRoot(run) {
		t.Error("root did not ask")
	}
	if err := AskRoot(run); err != nil || !TakeRoot(run) || TakeRoot(run) {
		t.Error("root asked once", err)
	}
	u := newBox(t).updater()
	for i := 0; i < mostAsked; i++ {
		if u.TooOften() {
			t.Error("already after", i)
		}
	}
	if !u.TooOften() {
		t.Error("as often as it likes")
	}
}
