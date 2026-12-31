package prepare

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fake is a computer with the units of a distribution. On Debian and Ubuntu sshd.service is another name of ssh.service.
type fake struct {
	*System
	t        *testing.T
	programs map[string]bool
	units    map[string]string // the real units: enabled, disabled, masked; missing: there is none
	active   map[string]bool
	show     map[string]string // "unit property" → value
	sshdT    string            // instead of what the files say
	fails    map[string]string // start of a command → output
	calls    []string
	linked   bool // a removed package left its socket switched on
	cutAfter int  // the power fails after so many commands (0: never)
}

type powerFailure struct{}

func (f *fake) deb() bool { return f.programs["apt-get"] }

func (f *fake) real(u string) string {
	if f.deb() && u == "sshd.service" {
		return "ssh.service"
	}
	return u
}

// byPackage: locked by the package itself when it was removed
func (f *fake) byPackage(u string) bool {
	_, err := os.Lstat(f.path("/var/lib/systemd/deb-systemd-helper-masked/" + u))
	return err == nil && f.units[u] == "masked"
}

// bring the package openssh-server: it switches its service on, on Debian it starts it too
func (f *fake) bring() {
	f.programs["sshd"] = true
	for u := range f.units {
		if f.byPackage(u) {
			delete(f.units, u)
		}
	}
	name := map[bool]string{true: "ssh", false: "sshd"}[f.deb()]
	if f.units[name+".service"] != "masked" {
		f.units[name+".service"] = "enabled"
		if f.deb() {
			f.active[name+".service"] = true
		} else {
			f.units[name+".service"] = "disabled"
		}
	}
	if f.units[name+".socket"] == "" {
		f.units[name+".socket"] = map[bool]string{true: "enabled", false: "disabled"}[f.linked]
	}
	if _, err := os.Stat(f.path("/etc/ssh/sshd_config")); err != nil {
		f.file("/etc/ssh/sshd_config", "Include /etc/ssh/sshd_config.d/*.conf\nKbdInteractiveAuthentication no\nUsePAM yes\n")
	}
}

// settings: what sshd would say
func (f *fake) settings() string {
	if f.sshdT != "" {
		return f.sshdT
	}
	r := &reading{s: f.System, seen: map[string]bool{}, values: map[string]string{}}
	r.file("/etc/ssh/sshd_config")
	or := func(k, d string) string {
		if v := r.values[k]; v != "" {
			return v
		}
		return d
	}
	return "Port 22\nPasswordAuthentication " + or("passwordauthentication", "yes") + "\nKbdInteractiveAuthentication " + or("kbdinteractiveauthentication", "yes") + "\n"
}

func (f *fake) systemctl(args []string) (string, error) {
	u := f.real(args[len(args)-1])
	alias := u != args[len(args)-1]
	switch args[0] {
	case "is-active":
		for _, x := range args[2:] {
			if f.active[f.real(x)] {
				return "", nil
			}
		}
		return "", errors.New("exit 3")
	case "is-enabled":
		switch st := f.units[u]; {
		case alias && st == "enabled":
			return "alias\n", nil
		case alias, st == "":
			return "not-found\n", errors.New("exit 4")
		case st != "enabled":
			return st + "\n", errors.New("exit 1")
		}
		return "enabled\n", nil
	case "daemon-reload":
		return "", nil
	case "show":
		if args[2] == "LoadState" {
			if f.units[u] == "" {
				return "not-found\n", nil
			}
			return map[bool]string{true: "masked\n", false: "loaded\n"}[f.units[u] == "masked"], nil
		}
		return f.show[args[4]+" "+args[2]] + "\n", nil
	case "stop":
		f.active[u] = false
		return "", nil
	}
	if f.units[u] == "" || f.units[u] == "masked" {
		return "Unit is masked or missing.", errors.New("exit 1")
	}
	switch args[0] {
	case "start":
		f.active[u] = true
	case "enable", "disable":
		f.units[u] = args[0] + "d"
		if args[1] == "--now" {
			f.active[u] = args[0] == "enable"
		}
	default:
		f.t.Fatalf("systemctl %v", args)
	}
	return "", nil
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, programs: map[string]bool{"apt-get": true, "sshd": true, "nft": true, "tmux": true}, units: map[string]string{"ssh.service": "disabled", "ssh.socket": "disabled"}, active: map[string]bool{}, fails: map[string]string{},
		show: map[string]string{"ssh.service ExecStart": "{ path=/usr/sbin/sshd ; argv[]=/usr/sbin/sshd -D $SSHD_OPTS ; ignore_errors=no ; start_time=[n/a] }",
			"sshd.service ExecStart":       "{ path=/usr/sbin/sshd ; argv[]=/usr/sbin/sshd -D $OPTIONS ; ignore_errors=no ; start_time=[n/a] }",
			"ssh.service EnvironmentFiles": "/etc/default/ssh (ignore_errors=yes)", "ssh.socket Accept": "no", "ssh.socket Triggers": "ssh.service"}}
	f.System = &System{Root: t.TempDir(), WireGuard: func() bool { return true },
		LookPath: func(p string) (string, error) {
			if f.programs[p] {
				return "/usr/bin/" + p, nil
			}
			return "", errors.New("missing")
		},
		Run: func(_ context.Context, name string, args ...string) (out string, err error) {
			c := name + " " + strings.Join(args, " ")
			f.calls = append(f.calls, c)
			defer func() {
				if f.cutAfter > 0 && len(f.calls) == f.cutAfter {
					panic(powerFailure{})
				}
			}()
			for k, out := range f.fails {
				if strings.HasPrefix(c, k) {
					return out, errors.New("exit 1")
				}
			}
			switch {
			case name == "systemctl":
				return f.systemctl(args)
			case c == "sshd -T":
				return f.settings(), nil
			case strings.HasPrefix(c, "apt-get install"), strings.HasPrefix(c, "dnf install"):
				for _, p := range args {
					if p == "openssh-server" {
						f.bring()
					}
					f.programs[map[string]string{"nftables": "nft"}[p]] = true
					f.programs[p] = true
				}
			}
			return "", nil
		}}
	f.file("/etc/os-release", "ID=debian\nVERSION_ID=\"13\"\n")
	f.file("/etc/ssh/sshd_config", "Include /etc/ssh/sshd_config.d/*.conf\nKbdInteractiveAuthentication no\nUsePAM yes\n")
	return f
}

// remove the package, as if it had never been there
func (f *fake) without() *fake {
	f.units = map[string]string{}
	f.programs = map[string]bool{"apt-get": f.deb(), "dnf": !f.deb()}
	_ = os.RemoveAll(f.path("/etc/ssh"))
	return f
}

func (f *fake) file(p, text string) {
	f.t.Helper()
	p = f.path(p)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fake) add(p, text string) {
	b, _ := os.ReadFile(f.path(p))
	f.file(p, string(b)+text)
}

func codeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

func TestCheck(t *testing.T) {
	for os, want := range map[string]string{"ID=debian\nVERSION_ID=\"11\"": TooOld, "ID=debian\nVERSION_ID=\"12\"": "", "ID=debian": "", "ID=ubuntu\nVERSION_ID=\"22.04\"": "", "ID=ubuntu\nVERSION_ID=\"20.04\"": TooOld,
		"ID=fedora\nVERSION_ID=40": TooOld, "ID=linuxmint\nVERSION_ID=\"22\"": "", "ID=arch": ""} {
		f := newFake(t)
		f.file("/etc/os-release", os+"\n")
		if got := codeOf(f.Check()); got != want {
			t.Errorf("%q → %q", os, got)
		}
		if len(f.calls) > 0 {
			t.Errorf("a check changes nothing: %v", f.calls)
		}
	}
	f := newFake(t)
	f.WireGuard = func() bool { return false }
	if codeOf(f.Check()) != NoWireGuard {
		t.Error("no WireGuard")
	}
	f = newFake(t)
	f.programs = map[string]bool{"nft": true, "sshd": true, "tmux": true}
	if f.Check() != nil {
		t.Error("nothing is missing: no package manager is needed")
	}
	delete(f.programs, "tmux")
	if codeOf(f.Check()) != NoPackages {
		t.Error("a missing program and no package manager")
	}
}

func TestPrepareNewSSH(t *testing.T) {
	f := newFake(t).without()
	r, undo, err := f.Prepare(context.Background(), true)
	if err != nil || !r.FreshSSH || f.units["ssh.service"] != "enabled" || !f.active["ssh.service"] {
		t.Fatalf("%+v %v %v", r, err, f.units)
	}
	if b, _ := os.ReadFile(f.path(dropin)); !strings.Contains(string(b), "\nPasswordAuthentication no\nKbdInteractiveAuthentication no\n") {
		t.Fatalf("%q", b)
	}
	if !slices.ContainsFunc(f.calls, func(c string) bool {
		return strings.HasPrefix(c, "apt-get install") && strings.HasSuffix(c, " nftables openssh-server tmux")
	}) {
		t.Fatal(f.calls)
	}
	undo()
	if _, err := os.Stat(f.path(dropin)); !errors.Is(err, os.ErrNotExist) || f.units["ssh.service"] != "disabled" || f.active["ssh.service"] {
		t.Fatal("not taken back")
	}
}

// A removed package left its socket switched on. On Debian and Ubuntu 22.04 it starts one sshd for each connection: the service is
// taken, as without the left-over; on Ubuntu 24.04 the socket is the way of the package.
func TestPrepareLeftOverSocket(t *testing.T) {
	for how, want := range map[string]string{"yes": "ssh.service", "yes, locked by the package": "ssh.service", "no": "ssh.socket"} {
		accept, _, locked := strings.Cut(how, ",")
		f := newFake(t).without()
		if locked { // Ubuntu 22.04
			for _, u := range []string{"ssh.service", "ssh.socket"} {
				f.units[u] = "masked"
				f.file("/var/lib/systemd/deb-systemd-helper-masked/"+u, "")
			}
		}
		f.active["ssh.socket"], f.show["ssh.socket Accept"], f.linked = true, accept, true
		_, undo, err := f.Prepare(context.Background(), true)
		if err != nil || !f.active[want] || f.units[want] != "enabled" || (accept == "yes" && (f.active["ssh.socket"] || f.units["ssh.socket"] == "enabled")) {
			t.Fatalf("%s: %v %v %v", how, err, f.units, f.active)
		}
		undo()
		if anyActive(f.active) || anyOn(f.units) {
			t.Fatalf("%s: not taken back: %v %v", how, f.units, f.active)
		}
	}
}

// Something nobody knows has port 22: nothing is installed, started or stopped.
func TestPreparePortTaken(t *testing.T) {
	for _, c := range []struct {
		line string
		want string
	}{
		{"   0: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000", SSHStart},
		{"   0: 0100007F:0035 00000000:0000 0A 00000000:00000000 00:00000000", ""},
		{"   3: 0201A8C0:0016 0301A8C0:C350 01 00000000:00000000 00:00000000", ""}, // an open connection
	} {
		f := newFake(t).without()
		f.file("/proc/net/tcp", "  sl  local_address rem_address   st\n"+c.line+"\n")
		_, undo, err := f.Prepare(context.Background(), true)
		if codeOf(err) != c.want {
			t.Fatalf("%s: %v", c.line, err)
		}
		undo()
		if c.want != "" && (f.programs["sshd"] || slices.ContainsFunc(f.calls, func(c string) bool { return strings.Contains(c, " st") || strings.Contains(c, "install") })) {
			t.Fatalf("%v", f.calls)
		}
	}
	f := newFake(t).without() // the rest of a removed package has it
	f.active["ssh.socket"] = true
	f.file("/proc/net/tcp6", "   0: 00000000000000000000000000000000:0016 00000000000000000000000000000000:0000 0A 0\n")
	if _, _, err := f.Prepare(context.Background(), true); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareRunningSSH(t *testing.T) {
	// one from elsewhere: no second one next to it
	f := newFake(t).without()
	f.active["ssh.service"], f.units["ssh.service"] = true, "enabled"
	if r, _, err := f.Prepare(context.Background(), true); err != nil || r.FreshSSH || f.programs["sshd"] || !f.programs["nft"] {
		t.Fatalf("%+v %v %v", r, err, f.calls)
	}
	f = newFake(t)
	f.active["ssh.service"], f.units["ssh.service"] = true, "enabled"
	f.sshdT = "port 2222\npasswordauthentication yes\n"
	r, undo, err := f.Prepare(context.Background(), false)
	if err != nil || r.FreshSSH || !r.OtherSSH {
		t.Fatalf("%+v %v", r, err)
	}
	undo()
}

func TestInstallationFails(t *testing.T) {
	f := newFake(t).without()
	f.fails["apt-get"] = "E: Failed to fetch"
	r, undo, err := f.Prepare(context.Background(), true)
	if codeOf(err) != InstallError || !r.OldLists || !strings.Contains(err.Error(), "Failed to fetch") {
		t.Fatalf("%v", err)
	}
	undo()
	// settings of somebody else at the same place stay
	f = newFake(t)
	f.file(dropin, "# mine\n")
	_, undo, _ = f.Prepare(context.Background(), false)
	undo()
	if b, _ := os.ReadFile(f.path(dropin)); string(b) != "# mine\n" {
		t.Fatalf("%q", b)
	}
}

// ── the rule: whoever relies on SSH is never locked out, and nobody gets in who did not before ──

const passwords = "PasswordAuthentication yes\nUsePAM yes\n" // and no Include

var starts = map[string]func(f *fake, svc, sock string){
	"runs":                             func(f *fake, svc, _ string) { f.units[svc], f.active[svc] = "enabled", true },
	"runs, not switched on":            func(f *fake, svc, _ string) { f.active[svc] = true },
	"switched on, stopped":             func(f *fake, svc, _ string) { f.units[svc] = "enabled" },
	"switched off":                     func(*fake, string, string) {},
	"socket only, runs":                func(f *fake, _, sock string) { f.units[sock], f.active[sock] = "enabled", true },
	"socket only, stopped":             func(f *fake, _, sock string) { f.units[sock] = "enabled" },
	"locked":                           func(f *fake, svc, sock string) { f.units[svc], f.units[sock] = "masked", "masked" },
	"socket locked, service on":        func(f *fake, svc, sock string) { f.units[svc], f.units[sock] = "enabled", "masked" },
	"not installed":                    func(f *fake, _, _ string) { f.without() },
	"removed, its socket still active": func(f *fake, _, sock string) { f.without(); f.active[sock] = true },
	"removed, its socket still active, old settings with passwords": func(f *fake, svc, sock string) {
		f.without()
		f.active[sock] = true
		f.file("/etc/ssh/sshd_config", passwords)
	},
	"removed and locked by the package, its socket still active": func(f *fake, svc, sock string) {
		f.without()
		f.active[sock] = true
		for _, u := range []string{svc, sock} {
			f.units[u] = "masked"
			f.file("/var/lib/systemd/deb-systemd-helper-masked/"+u, "")
		}
	},
	"a server of its own from elsewhere, runs": func(f *fake, svc, sock string) {
		f.without()
		f.units[svc], f.active[svc] = "enabled", true
		f.active[sock] = true // (and the rest of a removed package)
	},
	"a server of its own from elsewhere, runs, not switched on": func(f *fake, svc, _ string) { f.without(); f.units[svc], f.active[svc] = "disabled", true },
	"a server that runs, its unit was deleted":                  func(f *fake, svc, _ string) { f.without(); f.active[svc] = true },
	"a server of its own from elsewhere, by socket":             func(f *fake, _, sock string) { f.without(); f.units[sock], f.active[sock] = "enabled", true },
	"a server of its own from elsewhere, stopped":               func(f *fake, svc, _ string) { f.without(); f.units[svc] = "enabled" },
	"not installed, old settings with passwords": func(f *fake, _, _ string) {
		f.without()
		f.file("/etc/ssh/sshd_config", passwords)
	},
	"not installed, old file before ours": func(f *fake, _, _ string) {
		f.without()
		f.file("/etc/ssh/sshd_config.d/00-a.conf", passwords)
	},
}

type before struct {
	units     map[string]string
	active    map[string]bool
	installed bool
	files     string
}

func (f *fake) files() string {
	var out []string
	_ = filepath.WalkDir(f.path("/etc/ssh"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(p)
			out = append(out, p+"="+string(b))
		}
		return nil
	})
	return strings.Join(out, "\n")
}

func (f *fake) snap() before {
	units := maps.Clone(f.units)
	for u := range units {
		if f.byPackage(u) {
			units[u] = ""
		}
	}
	return before{units, f.running(), f.programs["sshd"], f.files()}
}

// running: what lets somebody in. (A unit that is not there any more is only the rest of a removed package.)
func (f *fake) running() map[string]bool {
	m := map[string]bool{}
	for u, a := range f.active {
		m[u] = a && (strings.HasSuffix(u, ".service") || (f.units[u] != "" && !f.byPackage(u)))
	}
	return m
}

func anyActive(m map[string]bool) bool { return slices.Contains(slices.Collect(maps.Values(m)), true) }
func anyOn(m map[string]string) bool {
	return slices.Contains(slices.Collect(maps.Values(m)), "enabled")
}

// kept checks the rule. off: nothing came of it (refused), so everything has to be as before.
func (f *fake) kept(what string, b before, off bool) {
	f.t.Helper()
	for u, st := range b.units {
		if (st == "enabled" || st == "masked") && f.units[u] != st {
			f.t.Errorf("%s: %s was %s and is %s\n%s", what, u, st, f.units[u], strings.Join(f.calls, "\n"))
		}
	}
	for u, st := range f.units {
		if st == "masked" && b.units[u] != "masked" && !f.byPackage(u) {
			f.t.Errorf("%s: %s is locked", what, u)
		}
	}
	for u := range b.active {
		if b.active[u] && !f.active[u] {
			f.t.Errorf("%s: %s ran and does not any more", what, u)
		}
	}
	if (anyActive(b.active) || anyOn(b.units)) && b.files != f.files() {
		f.t.Errorf("%s: SSH in use has other settings", what)
	}
	if (anyActive(f.running()) || anyOn(f.units)) && !anyActive(b.active) && !anyOn(b.units) && strings.Contains(f.settings(), "yes") {
		f.t.Errorf("%s: SSH is on and takes passwords", what)
	}
	if !off {
		return
	}
	if anyActive(f.running()) != anyActive(b.active) || anyOn(f.units) != anyOn(b.units) {
		f.t.Errorf("%s: SSH is not as before: %v %v", what, f.units, f.active)
	}
	if b.installed && b.files != f.files() {
		f.t.Errorf("%s: other settings than before", what)
	}
}

func TestNobodyIsLockedOut(t *testing.T) {
	for _, family := range []string{"apt-get", "dnf"} {
		for name, start := range starts {
			for _, set := range []string{"", passwords} {
				make := func(t *testing.T) (*fake, before) {
					f := newFake(t)
					svc, sock := "ssh.service", "ssh.socket"
					if family == "dnf" {
						delete(f.programs, "apt-get")
						f.programs["dnf"] = true
						svc, sock = "sshd.service", "sshd.socket"
						f.units = map[string]string{svc: "disabled", sock: "disabled"}
					}
					if set != "" {
						f.file("/etc/ssh/sshd_config", set)
					}
					start(f, svc, sock)
					return f, f.snap()
				}
				t.Run(family+", "+name+map[bool]string{true: ", passwords", false: ""}[set != ""], func(t *testing.T) {
					ctx := context.Background()
					// the code is taken, or refused
					f, b := make(t)
					_, _, err := f.Prepare(ctx, true)
					f.kept("done", b, false)
					if err == nil && !anyActive(f.active) {
						t.Errorf("no SSH after a good end: %v", f.calls)
					}
					if err != nil && !slices.Contains([]string{SSHPasswords, SSHUnclear, SSHLocked}, codeOf(err)) {
						t.Error(err)
					}
					f, b = make(t)
					_, undo, _ := f.Prepare(ctx, true)
					undo()
					f.kept("refused", b, true)
					steps := len(f.calls)

					// the power fails after every single command; the computer starts again, a person tries once more or does it by hand
					for n := 1; n <= steps; n++ {
						f, b := make(t)
						f.cutAfter = n
						func() {
							defer func() {
								if r := recover(); r != nil && r != (powerFailure{}) {
									panic(r)
								}
							}()
							_, undo, _ := f.Prepare(ctx, true)
							undo()
						}()
						f.cutAfter = 0
						cut := fmt.Sprintf("power failure after %q", f.calls[min(n, len(f.calls))-1])
						f.active = map[string]bool{}
						for u, st := range f.units {
							f.active[u] = st == "enabled"
						}
						b.active = map[string]bool{} // after a restart what is switched on runs
						for u, st := range b.units {
							b.active[u] = st == "enabled"
						}
						f.kept(cut, b, false)
						now := f.snap()
						_, undo, _ := f.Prepare(ctx, true)
						undo()
						f.kept(cut+", then refused", now, false)
						f.kept(cut+", then refused", b, false)
						// switched on by hand after the failure: whatever comes then leaves it alone
						if f.programs["sshd"] {
							svc := f.mainUnit()
							if f.units[svc] != "masked" {
								f.units[svc], f.active[svc] = "enabled", true
								now = f.snap()
								_, undo, _ = f.Prepare(ctx, true)
								undo()
								f.kept(cut+", then by hand", now, true)
							}
						}
					}
				})
			}
		}
	}
}

// The cases of tests/agent-script/ssh.sh of GateControl: SSH goes on only when nobody gets in with a password for certain.
func TestKeysOnly(t *testing.T) {
	const main = "/etc/ssh/sshd_config"
	for name, c := range map[string]struct {
		change func(f *fake)
		want   string
	}{
		"plain":                     {func(*fake) {}, ""},
		"no settings at all":        {func(f *fake) { _ = os.Remove(f.path(main)) }, SSHUnclear},
		"sshd says yes":             {func(f *fake) { f.sshdT = "PasswordAuthentication yes\n" }, SSHPasswords},
		"keyboard-interactive":      {func(f *fake) { f.sshdT = "passwordauthentication no\nkbdinteractiveauthentication yes\n" }, SSHPasswords},
		"sshd says nothing":         {func(f *fake) { f.sshdT = "port 22\n" }, SSHUnclear},
		"sshd refuses the settings": {func(f *fake) { f.fails["sshd -T"] = "Unsinn: bad option" }, SSHUnclear},
		"Match User":                {func(f *fake) { f.add(main, "Match User kim\n  PasswordAuthentication yes\n") }, SSHUnclear},
		"match, tab and equals":     {func(f *fake) { f.add(main, "\t match=User kim\n") }, SSHUnclear},
		"Match in a comment":        {func(f *fake) { f.add(main, "# Match User kim\n#it's\n") }, ""},
		"quotes":                    {func(f *fake) { f.add(main, "\"Match\" User kim\n") }, SSHUnclear},
		"single quotes":             {func(f *fake) { f.add(main, "'Match' User kim\n") }, SSHUnclear},
		"backslash":                 {func(f *fake) { f.add(main, "Banner a\\b\n") }, SSHUnclear},
		"Match in the directory":    {func(f *fake) { f.file("/etc/ssh/sshd_config.d/90-b.conf", "Match Group kim\n") }, SSHUnclear},
		"a file name with a space":  {func(f *fake) { f.file("/etc/ssh/sshd_config.d/90 lokal.conf", "Port 22\n") }, SSHUnclear},
		"Include from elsewhere":    {func(f *fake) { f.file("/etc/fremd.conf", "Match all\n"); f.add(main, "Include /etc/fremd.conf\n") }, SSHUnclear},
		"Include in an Include": {func(f *fake) {
			f.file("/etc/ssh/b/x.conf", "match all\n")
			f.file("/etc/a.conf", "include=b/*.conf\n")
			f.add(main, "INCLUDE nichts.conf /etc/a.conf\n")
		}, SSHUnclear},
		"an Include of itself": {func(f *fake) { f.add(main, "Include /etc/ssh/sshd_config\n") }, ""},
		"a unit of its own": {func(f *fake) {
			f.show["ssh.service ExecStart"] = "{ path=/usr/sbin/sshd ; argv[]=/usr/sbin/sshd -D -o PasswordAuthentication=yes ; ignore_errors=no }"
		}, SSHUnclear},
		"two starts":                {func(f *fake) { f.show["ssh.service ExecStart"] += "\n" + f.show["ssh.service ExecStart"] }, SSHUnclear},
		"options in the unit":       {func(f *fake) { f.show["ssh.service Environment"] = "SSHD_OPTS=-oPasswordAuthentication=yes" }, SSHUnclear},
		"an empty option (Fedora)":  {func(f *fake) { f.show["ssh.service Environment"] = "OPTIONS=" }, ""},
		"options from another file": {func(f *fake) { f.show["ssh.service EnvironmentFiles"] = "/etc/anders (ignore_errors=yes)" }, SSHUnclear},
		"options in the usual file": {func(f *fake) { f.file("/etc/default/ssh", "SSHD_OPTS=\"-o PasswordAuthentication=yes\"\n") }, SSHUnclear},
		"no options in it":          {func(f *fake) { f.file("/etc/default/ssh", "# x\nSSHD_OPTS=\nSSHD_OPTS=\"\"\n") }, ""},
		"options in the one of rpm": {func(f *fake) { f.file("/etc/sysconfig/sshd", "  OPTIONS=-oPasswordAuthentication=yes\n") }, SSHUnclear},
		"socket":                    {func(f *fake) { f.units["ssh.socket"] = "enabled"; f.sshdT = "passwordauthentication no\n" }, ""},
		"socket, one sshd for each": {func(f *fake) { f.units["ssh.socket"] = "enabled"; f.show["ssh.socket Accept"] = "yes" }, SSHUnclear},
		"socket of something else":  {func(f *fake) { f.units["ssh.socket"] = "enabled"; f.show["ssh.socket Triggers"] = "x.service" }, SSHUnclear},
		"systemd does not say it":   {func(f *fake) { f.fails["systemctl show"] = "" }, SSHUnclear},
		"sshd knows more: [!z]": {func(f *fake) {
			f.file("/etc/ssh/x/a.conf", "Match User kim\n")
			f.add(main, "Include /etc/ssh/x/[!z]*.conf\n")
		}, SSHUnclear},
		"a class":           {func(f *fake) { f.add(main, "Include /etc/ssh/x/[[:alpha:]].conf\n") }, SSHUnclear},
		"a range":           {func(f *fake) { f.add(main, "Include /etc/ssh/x/[a-c].conf\n") }, SSHUnclear},
		"? is a byte there": {func(f *fake) { f.add(main, "Include /etc/ssh/x/??.conf\n") }, SSHUnclear},
		"braces":            {func(f *fake) { f.add(main, "Include /etc/ssh/{a,b}.conf\n") }, SSHUnclear},
		"the one of Fedora": {func(f *fake) {
			f.file("/etc/crypto-policies/back-ends/opensshserver.config", "Ciphers x@openssh.com\n")
			f.add(main, "Include /etc/crypto-policies/back-ends/opensshserver.config\n")
		}, ""},
		"a file that is too large": {func(f *fake) { f.file("/etc/ssh/sshd_config.d/z.conf", strings.Repeat("#\n", 1<<20)) }, SSHUnclear},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			c.change(f)
			_, undo, err := f.Prepare(context.Background(), false)
			if got := codeOf(err); got != c.want {
				t.Fatalf("%q, want %q (%v)", got, c.want, err)
			}
			if anyActive(f.active) != (c.want == "") {
				t.Fatalf("SSH on: %v", f.active)
			}
			undo()
		})
	}
}
