package prepare

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type fake struct {
	*System
	t        *testing.T
	programs map[string]bool
	enabled  map[string]bool
	masked   map[string]bool
	active   bool
	show     map[string]string // "unit property" → value
	sshdT    string
	fails    map[string]string // start of a command → output
	calls    []string
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, programs: map[string]bool{"apt-get": true, "sshd": true, "nft": true, "tmux": true}, enabled: map[string]bool{}, masked: map[string]bool{}, fails: map[string]string{},
		sshdT: "Port 22\nPasswordAuthentication no\nKbdInteractiveAuthentication no\npubkeyauthentication yes\n",
		show: map[string]string{"ssh.service ExecStart": "{ path=/usr/sbin/sshd ; argv[]=/usr/sbin/sshd -D $SSHD_OPTS ; ignore_errors=no ; start_time=[n/a] }",
			"ssh.service EnvironmentFiles": "/etc/default/ssh (ignore_errors=yes)", "ssh.socket Accept": "no", "ssh.socket Triggers": "ssh.service"}}
	f.System = &System{Root: t.TempDir(), WireGuard: func() bool { return true },
		LookPath: func(p string) (string, error) {
			if f.programs[p] {
				return "/usr/bin/" + p, nil
			}
			return "", errors.New("missing")
		},
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			c := name + " " + strings.Join(args, " ")
			f.calls = append(f.calls, c)
			for k, out := range f.fails {
				if strings.HasPrefix(c, k) {
					return out, errors.New("exit 1")
				}
			}
			switch {
			case strings.HasPrefix(c, "systemctl is-active"):
				if !f.active {
					return "", errors.New("inactive")
				}
			case strings.HasPrefix(c, "systemctl is-enabled"):
				u := args[len(args)-1]
				if f.masked[u] {
					return "masked\n", errors.New("exit 1")
				}
				if !f.enabled[u] {
					return "disabled\n", errors.New("exit 1")
				}
				return "enabled\n", nil
			case strings.HasPrefix(c, "systemctl mask"), strings.HasPrefix(c, "systemctl unmask"):
				f.masked[args[len(args)-1]] = args[0] == "mask"
			case strings.HasPrefix(c, "systemctl disable"):
				f.enabled[args[len(args)-1]] = false
			case strings.HasPrefix(c, "systemctl enable"):
				if f.masked[args[len(args)-1]] {
					return "masked", errors.New("exit 1")
				}
				f.enabled[args[len(args)-1]] = true
			case strings.HasPrefix(c, "systemctl show"):
				return f.show[args[4]+" "+args[2]] + "\n", nil
			case c == "sshd -T":
				return f.sshdT, nil
			case strings.HasPrefix(c, "apt-get install"):
				f.enabled["ssh.service"] = true // as the package does
				for _, p := range args {
					f.programs[map[string]string{"openssh-server": "sshd", "nftables": "nft"}[p]] = true
				}
			}
			return "", nil
		}}
	f.file("/etc/os-release", "ID=debian\nVERSION_ID=\"13\"\n")
	f.file("/etc/ssh/sshd_config", "Include /etc/ssh/sshd_config.d/*.conf\nKbdInteractiveAuthentication no\nUsePAM yes\n")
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

func (f *fake) did(prefix string) bool {
	return slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, prefix) })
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

func TestPrepareFreshSSH(t *testing.T) {
	f := newFake(t)
	f.programs = map[string]bool{"apt-get": true}
	r, undo, err := f.Prepare(context.Background(), true)
	if err != nil || !r.FreshSSH {
		t.Fatalf("%+v %v", r, err)
	}
	b, err := os.ReadFile(f.path(dropin))
	if err != nil || !strings.Contains(string(b), "\nPasswordAuthentication no\nKbdInteractiveAuthentication no\n") {
		t.Fatalf("%q %v", b, err)
	}
	at := func(prefix string) int {
		return slices.IndexFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, prefix) })
	}
	mask, install, unmask, check, start := at("systemctl mask ssh.service"), at("apt-get install"), at("systemctl unmask"), at("sshd -T"), at("systemctl enable --now ssh.service")
	if mask < 0 || mask > install || install > unmask || unmask > check || check > start {
		t.Fatalf("wrong order: %v", f.calls)
	}
	if !f.enabled["ssh.service"] || f.masked["ssh.service"] || f.held() {
		t.Fatal("not on, or something is left")
	}
	if !strings.HasSuffix(f.calls[install], " nftables openssh-server tmux") {
		t.Fatal(f.calls[install])
	}
	undo()
	if _, err := os.Stat(f.path(dropin)); !errors.Is(err, os.ErrNotExist) || !f.did("systemctl disable --now ssh.service") {
		t.Fatal("not taken back")
	}
}

func TestPrepareRunningSSH(t *testing.T) {
	f := newFake(t)
	f.active = true
	f.sshdT = "port 2222\npasswordauthentication yes\n"
	r, undo, err := f.Prepare(context.Background(), false)
	if err != nil || r.FreshSSH || !r.OtherSSH {
		t.Fatalf("%+v %v", r, err)
	}
	undo()
	for _, p := range []string{"systemctl mask", "systemctl enable", "systemctl disable", "systemctl stop", "apt-get"} {
		if f.did(p) {
			t.Errorf("a running SSH stays as it is: %v", f.calls)
		}
	}
	if _, err := os.Stat(f.path(dropin)); err == nil {
		t.Error("its settings too")
	}
}

func TestPrepareTakesBack(t *testing.T) {
	f := newFake(t)
	f.programs = map[string]bool{"apt-get": true}
	f.enabled["ssh.service"] = true
	f.fails["apt-get"] = "E: Failed to fetch"
	r, undo, err := f.Prepare(context.Background(), true)
	if codeOf(err) != InstallError || !r.OldLists || !strings.Contains(err.Error(), "Failed to fetch") {
		t.Fatalf("%v", err)
	}
	undo()
	if f.held() || f.did("systemctl enable") || !f.did("systemctl unmask") || !f.did("systemctl stop ssh.service") || f.did("systemctl disable --now ssh.service") || !f.did("systemctl disable --now sshd.service") {
		t.Fatalf("%v", f.calls)
	}
	// settings of somebody else at the same place stay
	f = newFake(t)
	f.file(dropin, "# mine\n")
	_, undo, _ = f.Prepare(context.Background(), false)
	undo()
	if b, _ := os.ReadFile(f.path(dropin)); string(b) != "# mine\n" {
		t.Fatalf("%q", b)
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
		"socket":                    {func(f *fake) { f.enabled["ssh.socket"] = true }, ""},
		"socket, one sshd for each": {func(f *fake) { f.enabled["ssh.socket"] = true; f.show["ssh.socket Accept"] = "yes" }, SSHUnclear},
		"socket of something else":  {func(f *fake) { f.enabled["ssh.socket"] = true; f.show["ssh.socket Triggers"] = "x.service" }, SSHUnclear},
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
			if on := f.did("systemctl enable --now"); on != (c.want == "") {
				t.Fatalf("SSH on: %v", on)
			}
			undo()
		})
	}
}

func (f *fake) held() bool { _, err := os.Stat(f.path(heldFile)); return err == nil }

// The power fails between the installation and the check: SSH stays locked after the restart, whatever the package switched on, and
// the next run makes it as it was before.
func TestCutOffBeforeTheCheck(t *testing.T) {
	f := newFake(t)
	f.programs = map[string]bool{"apt-get": true}
	f.masked["sshd.socket"] = true // by an administrator
	run := f.Run
	f.Run = func(ctx context.Context, name string, args ...string) (string, error) {
		out, err := run(ctx, name, args...)
		if name == "apt-get" && args[0] == "install" {
			panic("power")
		}
		return out, err
	}
	func() {
		defer func() { _ = recover() }()
		_, _, _ = f.Prepare(context.Background(), false)
	}()
	if !f.masked["ssh.service"] || !f.did("systemctl mask ssh.service") || !f.held() {
		t.Fatalf("SSH would start: %v", f.calls)
	}
	f.Run = run
	f.Recover(context.Background())
	if f.masked["ssh.service"] || f.enabled["ssh.service"] || f.held() || !f.masked["sshd.socket"] {
		t.Fatalf("not as before: %v %v", f.masked, f.enabled)
	}
	if _, err := os.Stat(f.path(dropin)); err == nil {
		t.Fatal("the settings stayed")
	}
	n := len(f.calls)
	f.Recover(context.Background())
	if len(f.calls) != n {
		t.Fatal("nothing is left to take back")
	}
}
