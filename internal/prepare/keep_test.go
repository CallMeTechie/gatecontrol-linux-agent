package prepare

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// lists is a package manager with openssh-server in its list.
type lists struct {
	*System
	present, auto bool
	fails         string
	dnf4          bool
	calls         []string
}

func newLists(t *testing.T, programs ...string) *lists {
	l := &lists{present: true, auto: true}
	l.System = &System{Root: t.TempDir(),
		LookPath: func(p string) (string, error) {
			if slices.Contains(programs, p) {
				return p, nil
			}
			return "", errors.New("missing")
		},
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			c := name + " " + strings.Join(args, " ")
			l.calls = append(l.calls, c)
			if l.fails != "" && strings.HasPrefix(c, l.fails) {
				return "E: read-only file system", errors.New("exit 1")
			}
			switch {
			case strings.HasPrefix(c, "dpkg-query"), c == "rpm -q openssh-server":
				if !l.present {
					return "no such package", errors.New("exit 1")
				}
				return "installed", nil
			case c == "apt-mark showauto openssh-server":
				if l.auto {
					return "openssh-server\n", nil
				}
				return "", nil
			case strings.HasPrefix(c, "dnf -q repoquery --installed"):
				if l.auto {
					return "reason=Weak Dependency\n", nil
				}
				return "reason=User\n", nil
			case c == "dnf --version":
				if l.dnf4 {
					return "4.14.0\n", nil
				}
				return "dnf5 version 5.2.18.0\n", nil
			case c == "apt-mark manual openssh-server", c == "dnf -y mark user openssh-server" && !l.dnf4, c == "dnf -y mark install openssh-server" && l.dnf4:
				l.auto = false
				return "", nil
			}
			t.Errorf("not allowed: %s", c)
			return "", errors.New("exit 1")
		}}
	return l
}

func TestKeepSSH(t *testing.T) {
	ctx := context.Background()
	for name, tools := range map[string][]string{"deb": {"dpkg-query", "apt-mark"}, "rpm": {"rpm", "dnf"}, "rpm, dnf 4": {"rpm", "dnf"}, "both": {"dpkg-query", "apt-mark", "rpm", "dnf"}} {
		l := newLists(t, tools...)
		l.dnf4 = strings.Contains(name, "4")
		if done, err := l.KeepSSH(ctx); done || err != nil || l.auto {
			t.Fatalf("%s: %v %v %v", name, done, err, l.calls)
		}
		// an installation that was running wrote its list over it: noted again, done only when it is still there
		l.auto = true
		if done, err := l.KeepSSH(ctx); done || err != nil {
			t.Fatalf("%s: %v %v", name, done, err)
		}
		if done, err := l.KeepSSH(ctx); !done || err != nil {
			t.Fatalf("%s: %v %v", name, done, err)
		}
		// nothing there: nothing happens
		l = newLists(t, tools...)
		l.present = false
		if done, err := l.KeepSSH(ctx); !done || err != nil || slices.ContainsFunc(l.calls, func(c string) bool { return strings.Contains(c, "mark") }) {
			t.Fatalf("%s: %v %v %v", name, done, err, l.calls)
		}
	}
	for fails, tools := range map[string][]string{"apt-mark manual": {"dpkg-query", "apt-mark"}, "apt-mark showauto": {"dpkg-query", "apt-mark"}, "dnf -q": {"rpm", "dnf"}, "dnf -y": {"rpm", "dnf"}} {
		l := newLists(t, tools...)
		l.fails = fails
		if done, err := l.KeepSSH(ctx); done || err == nil || !strings.Contains(err.Error(), "read-only") {
			t.Fatalf("%s: %v %v", fails, done, err)
		}
	}
	if done, err := newLists(t).KeepSSH(ctx); !done || err != nil { // Arch
		t.Fatal(done, err)
	}
}

// Somebody else holds the lock of the package manager (a process of its own: a lock does not count against oneself).
func TestKeepSSHWaits(t *testing.T) {
	if f := os.Getenv("GC_TEST_LOCK"); f != "" {
		if _, err := (&System{Root: "/"}).lock(f); err != nil {
			t.Fatal(err)
		}
		_, _ = os.Stdout.WriteString("locked\n")
		_, _ = os.Stdin.Read(make([]byte, 1))
		return
	}
	for f, tools := range map[string][]string{"/var/lib/dpkg/lock-frontend": {"dpkg-query", "apt-mark"}, "/usr/lib/sysimage/rpm/.rpm.lock": {"rpm", "dnf"}} {
		l := newLists(t, tools...)
		(&fake{t: t, System: l.System}).file(f, "")
		other := exec.Command(os.Args[0], "-test.run=TestKeepSSHWaits$") //nolint:gosec // this test itself
		other.Env = append(os.Environ(), "GC_TEST_LOCK="+l.path(f))
		in, _ := other.StdinPipe()
		out, _ := other.StdoutPipe()
		if err := other.Start(); err != nil {
			t.Fatal(err)
		}
		_, _ = out.Read(make([]byte, 7))
		if done, err := l.KeepSSH(context.Background()); done || !errors.Is(err, ErrPackagesBusy) || len(l.calls) > 0 {
			t.Fatalf("%s: %v %v %v", f, done, err, l.calls)
		}
		_ = in.Close()
		_ = other.Wait()
		if _, err := l.KeepSSH(context.Background()); err != nil || l.auto {
			t.Fatalf("%s: %v", f, err)
		}
	}
}
