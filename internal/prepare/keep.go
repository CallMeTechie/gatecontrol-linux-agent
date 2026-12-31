package prepare

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"
)

// Up to 1.2.0 the package recommended openssh-server, so many computers have it as "came along with gatecontrol-agent". The
// recommendation is gone, and apt or dnf autoremove would take the server away from somebody who signs in with it. KeepSSH notes
// it once as wanted. It never installs, starts or changes anything else.

// ErrPackagesBusy: somebody installs or removes packages right now.
var ErrPackagesBusy = errors.New("the package manager is busy")

const sshPackage = "openssh-server"

// KeepSSH makes one step. done: there is nothing (more) to do. Not done and no error: it was noted just now; look again later,
// because an installation that was running at that moment may write its own list over it.
func (s *System) KeepSSH(ctx context.Context) (done bool, err error) {
	done = true
	for _, one := range []func(context.Context) (bool, error){s.keepDeb, s.keepRPM} { // (a system can have the tools of the other family)
		ok, err := one(ctx)
		if err != nil {
			return false, err
		}
		done = done && ok
	}
	return done, nil
}

func (s *System) keepDeb(ctx context.Context) (done bool, err error) {
	if !s.have("dpkg-query") || !s.have("apt-mark") {
		return true, nil
	}
	free, err := s.lock("/var/lib/dpkg/lock-frontend")
	if err != nil {
		return false, err
	}
	free() // (only looked at: an apt that starts now must not find it taken. What it overwrites, the next look notes again)
	out, err := s.Run(ctx, "dpkg-query", "-W", "-f", "${db:Status-Status}", sshPackage)
	if err != nil || slices.Contains([]string{"", "not-installed", "config-files"}, strings.TrimSpace(out)) {
		return true, nil //nolint:nilerr // (it fails for a package that was never there)
	}
	out, err = s.Run(ctx, "apt-mark", "showauto", sshPackage)
	if err != nil {
		return false, said("apt-mark showauto", out, err)
	}
	if !slices.Contains(strings.Fields(out), sshPackage) {
		return true, nil
	}
	if out, err := s.Run(ctx, "apt-mark", "manual", sshPackage); err != nil {
		return false, said("apt-mark manual", out, err)
	}
	return false, nil
}

func (s *System) keepRPM(ctx context.Context) (done bool, err error) {
	if !s.have("rpm") || !s.have("dnf") {
		return true, nil
	}
	for _, f := range []string{"/usr/lib/sysimage/rpm/.rpm.lock", "/var/lib/rpm/.rpm.lock"} {
		free, err := s.lock(f)
		if err != nil {
			return false, err
		}
		free() // (dnf takes it itself)
	}
	if _, err := s.Run(ctx, "rpm", "-q", sshPackage); err != nil {
		return true, nil //nolint:nilerr // (it is not installed)
	}
	// "User", or why it came along: "Dependency", "Weak Dependency" (dnf 4: weak-dependency)
	out, err := s.Run(ctx, "dnf", "-q", "repoquery", "--installed", "--qf", "reason=%{reason}\n", sshPackage)
	if err != nil || !strings.Contains(out, "reason=") {
		return false, said("dnf repoquery", out, err)
	}
	if !strings.Contains(strings.ToLower(out), "dependency") {
		return true, nil
	}
	word := "install" // dnf 4
	if v, err := s.Run(ctx, "dnf", "--version"); err == nil && strings.Contains(v, "dnf5") {
		word = "user"
	}
	if out, err := s.Run(ctx, "dnf", "-y", "mark", word, sshPackage); err != nil {
		return false, said("dnf mark "+word, out, err)
	}
	return false, nil
}

func said(what, out string, err error) error {
	if err == nil {
		err = errors.New("unexpected answer")
	}
	return fmt.Errorf("%s: %w: %s", what, err, tail(out, 3))
}

// lock takes the lock of a package manager for a moment, or says that somebody has it. A file that is not there locks nothing.
func (s *System) lock(path string) (free func(), err error) {
	f, err := os.OpenFile(s.path(path), os.O_RDWR, 0) // #nosec G304 -- fixed paths
	if errors.Is(err, fs.ErrNotExist) {
		return nothing, nil
	}
	if err != nil {
		return nil, err
	}
	l := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: io.SeekStart}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &l); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EACCES) {
			return nil, ErrPackagesBusy
		}
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}
