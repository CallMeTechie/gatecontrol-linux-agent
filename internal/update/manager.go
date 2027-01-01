package update

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"
)

// manager is the package manager that installed the agent: the update goes the same way, so that the system keeps its books.
type manager struct {
	name string
	arch string
}

// The names of the packages: scripts/release-assets.sh, nfpm.
func (m *manager) file(v string) string {
	switch m.name {
	case "apt":
		return "gatecontrol-agent_" + v + "-1_" + m.arch + ".deb"
	case "pacman":
		return "gatecontrol-agent-" + v + "-1-" + m.arch + ".pkg.tar.zst"
	default:
		return "gatecontrol-agent-" + v + "-1." + m.arch + ".rpm"
	}
}

func (u *Updater) manager(ctx context.Context) (*manager, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	rpmArch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[u.GOARCH]
	for _, m := range []struct {
		manager
		ask  []string
		tool string
	}{
		// (the architecture of this very program: on a Raspberry Pi the kernel may be 64 bit and the system 32)
		{manager{"apt", map[string]string{"amd64": "amd64", "arm64": "arm64", "arm": "armhf"}[u.GOARCH]}, []string{"dpkg-query", "-S", program}, "apt-get"},
		{manager{"pacman", rpmArch}, []string{"pacman", "-Qo", program}, "pacman"},
		{manager{"dnf", rpmArch}, []string{"rpm", "-qf", program}, "dnf"},
	} {
		if _, err := u.LookPath(m.ask[0]); err != nil {
			continue
		}
		out, err := u.Run(ctx, m.ask[0], m.ask[1:]...)
		if err != nil || !strings.Contains(out, "gatecontrol-agent") {
			continue
		}
		if _, err := u.LookPath(m.tool); err != nil || m.arch == "" {
			break
		}
		return &m.manager, nil
	}
	return nil, because(ErrNotPackaged, nil)
}

// install the package at path; older: also when that is a step back.
func (m *manager) install(ctx context.Context, u *Updater, path string, older bool) error {
	ctx, cancel := context.WithTimeout(ctx, u.LockWait+20*time.Minute)
	defer cancel()
	var args []string
	switch m.name {
	case "apt":
		args = []string{"apt-get", "install", "-y", "--no-install-recommends", "--no-remove", "-o", "DPkg::Lock::Timeout=" + seconds(u.LockWait), "-o", "Dpkg::Options::=--force-confold"}
		if older {
			args = append(args, "--allow-downgrades", "--reinstall")
		}
	case "pacman":
		if err := u.pacmanFree(ctx); err != nil {
			return err
		}
		args = []string{"pacman", "-U", "--noconfirm"}
	default: // (dnf waits for others by itself)
		args = []string{"dnf", "-y", "install"}
		if older {
			args[2] = "downgrade"
		}
	}
	out, err := u.Run(ctx, args[0], append(args[1:], path)...)
	if err == nil {
		return nil
	}
	u.Log.Error("the package manager said", "program", m.name, "said", tail(out, 2000), "err", err)
	switch {
	case strings.Contains(out, "dpkg was interrupted"):
		return because(ErrInterrupted, err)
	case strings.Contains(out, "Could not get lock"), strings.Contains(out, "Unable to acquire the dpkg frontend lock"), strings.Contains(out, "unable to lock database"):
		return because(ErrBusy, err)
	case strings.Contains(out, "No space left on device"):
		return because(ErrSpace, err)
	}
	return because(ErrInstall, err)
}

// pacmanFree waits until no other pacman is at work.
func (u *Updater) pacmanFree(ctx context.Context) error {
	end := time.Now().Add(u.LockWait)
	for {
		if _, err := os.Lstat(u.PacmanLock); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if time.Now().After(end) || ctx.Err() != nil {
			return because(ErrBusy, errors.New(u.PacmanLock))
		}
		time.Sleep(u.Tick)
	}
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return "… " + s[len(s)-n:]
	}
	return s
}

// Packages are the names of all packages of a release (scripts/checksig).
func Packages(v string) (names []string) {
	for _, m := range []manager{{"apt", "amd64"}, {"apt", "arm64"}, {"apt", "armhf"}, {"pacman", "x86_64"}, {"pacman", "aarch64"}, {"dnf", "x86_64"}, {"dnf", "aarch64"}} {
		names = append(names, m.file(v))
	}
	return names
}
