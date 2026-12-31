// Package prepare checks a computer and brings what remote access needs: nftables, an SSH server and tmux.
//
// SSH that is in use stays as it is. Where nobody could sign in over SSH so far, the server goes on only when it refuses passwords for
// everybody, and off again when signing in at GateControl does not work (ssh.go).
package prepare

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vishvananda/netlink"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/detect"
)

// System is the computer seen through a root directory (tests fake it).
type System struct {
	Root     string
	LookPath func(string) (string, error)
	// Run starts a fixed program and returns its output, stdout and stderr together.
	Run func(ctx context.Context, name string, args ...string) (string, error)
	// WireGuard tells whether the kernel can make an interface.
	WireGuard func() bool
}

// Host is the real system.
func Host() *System {
	return &System{Root: "/", LookPath: exec.LookPath, WireGuard: wireGuardWorks, Run: func(ctx context.Context, name string, args ...string) (string, error) {
		if name == "systemctl" { // (a job of systemd can wait for another one for ever)
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, 90*time.Second)
			defer cancel()
		}
		cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- fixed programs, fixed or checked arguments
		cmd.Env = append(os.Environ(), "LC_ALL=C", "DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_SUSPEND=1")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}}
}

func (s *System) path(p string) string { return filepath.Join(s.Root, p) }

func (s *System) have(prog string) bool { _, err := s.LookPath(prog); return err == nil }

// Error is a problem with a code the page has a text for.
type Error struct {
	Code   string
	Detail string // a path, a setting or the end of an output
}

func (e *Error) Error() string { return strings.TrimSpace(e.Code + " " + e.Detail) }

// Codes of Error.
const (
	TooOld       = "system_too_old"
	NoPackages   = "no_package_manager"
	NoWireGuard  = "no_wireguard"
	InstallError = "install_failed"
	SSHPasswords = "ssh_passwords"
	SSHUnclear   = "ssh_unclear"
	SSHStart     = "ssh_start"
	SSHLocked    = "ssh_locked"
)

// families of packages
const (
	deb  = "deb"
	arch = "arch"
	rpm  = "rpm"
)

func (s *System) family() string {
	switch {
	case s.have("apt-get"):
		return deb
	case s.have("pacman"):
		return arch
	case s.have("dnf"):
		return rpm
	}
	return ""
}

// oldest supported versions; systems that are not named here are not judged (a derivative that took the package)
var oldest = map[string]string{"debian": "12", "raspbian": "12", "ubuntu": "22.04", "fedora": "41"}

// Check changes nothing.
func (s *System) Check() error {
	o := (&detect.System{Root: s.Root}).OSOf()
	if minimum, ok := oldest[o.ID]; ok && o.Version != "" && older(o.Version, minimum) {
		return &Error{TooOld, o.ID + " " + o.Version}
	}
	if s.family() == "" && len(s.missing(true, true)) > 0 {
		return &Error{NoPackages, o.ID}
	}
	if !s.WireGuard() {
		return &Error{NoWireGuard, ""}
	}
	return nil
}

// older compares versions of numbers and dots.
func older(a, b string) bool {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := range max(len(x), len(y)) {
		var m, n int
		if i < len(x) {
			m, _ = strconv.Atoi(x[i])
		}
		if i < len(y) {
			n, _ = strconv.Atoi(y[i])
		}
		if m != n {
			return m < n
		}
	}
	return false
}

func wireGuardWorks() bool {
	a := netlink.NewLinkAttrs()
	a.Name = "gc-wgtest"
	l := &netlink.GenericLink{LinkAttrs: a, LinkType: "wireguard"}
	_ = netlink.LinkDel(l)
	if err := netlink.LinkAdd(l); err != nil {
		return false
	}
	_ = netlink.LinkDel(l)
	return true
}

func (s *System) missing(ssh, tmux bool) []string {
	var out []string
	if !s.have("nft") {
		out = append(out, "nftables")
	}
	if ssh && !s.have("sshd") {
		if s.family() == arch {
			out = append(out, "openssh")
		} else {
			out = append(out, "openssh-server")
		}
	}
	if tmux && !s.have("tmux") {
		out = append(out, "tmux")
	}
	return out
}

// Result of Prepare.
type Result struct {
	FreshSSH bool // SSH was off and is on now, with keys only
	OldLists bool // the package lists could not be refreshed
	OtherSSH bool // SSH does not listen on port 22
}

// Prepare installs what is missing and brings SSH up. undo takes back what was done to SSH; it is never nil. The
// installation is not cut off in the middle when ctx ends.
func (s *System) Prepare(ctx context.Context, tmux bool) (r Result, undo func(), err error) {
	ctx = context.WithoutCancel(ctx)
	runs := s.sshRuns(ctx)
	install := func() error {
		var err error
		r.OldLists, err = s.installMissing(ctx, !runs, tmux) // (next to a running server of somebody's own no second one)
		return err
	}
	if !runs {
		undo, err = s.bringUpSSH(ctx, install)
		r.FreshSSH = err == nil
		return r, undo, err
	}
	if err := install(); err != nil {
		return r, nothing, err
	}
	if set, err := s.sshdSettings(ctx); err == nil && hasPrefixLine(set, "port ") && !hasLine(set, "port 22") {
		r.OtherSSH = true
	}
	return r, nothing, nil
}

func (s *System) installMissing(ctx context.Context, ssh, tmux bool) (oldLists bool, err error) {
	pkgs := s.missing(ssh, tmux)
	if len(pkgs) == 0 {
		return false, nil
	}
	if s.family() == deb {
		// (an installation that was cut off, ours or another one, blocks every new one)
		_, _ = s.Run(ctx, "dpkg", "--force-confold", "--configure", "-a")
		if _, err := s.Run(ctx, "apt-get", "update"); err != nil {
			oldLists = true
		}
	}
	if out, err := s.install(ctx, pkgs); err != nil {
		return oldLists, &Error{InstallError, strings.Join(pkgs, " ") + "\n" + tail(out, 25)}
	}
	return oldLists, nil
}

func (s *System) install(ctx context.Context, pkgs []string) (string, error) {
	switch s.family() {
	case deb:
		return s.Run(ctx, "apt-get", append([]string{"install", "-y", "--no-install-recommends", "-o", "DPkg::Lock::Timeout=300", "-o", "Dpkg::Options::=--force-confold"}, pkgs...)...)
	case arch:
		return s.Run(ctx, "pacman", append([]string{"-S", "--needed", "--noconfirm"}, pkgs...)...)
	case rpm:
		return s.Run(ctx, "dnf", append([]string{"install", "-y"}, pkgs...)...)
	}
	return "", errors.New("no package manager")
}

func tail(s string, n int) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n")
}
