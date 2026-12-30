package prepare

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
)

var sshUnits = []string{"ssh.socket", "ssh.service", "sshd.socket", "sshd.service"}

const dropin = "/etc/ssh/sshd_config.d/01-gatecontrol.conf"

func (s *System) sshRuns(ctx context.Context) bool {
	_, err := s.Run(ctx, "systemctl", append([]string{"is-active", "--quiet"}, sshUnits...)...)
	return err == nil
}

func (s *System) enabled(ctx context.Context, unit string) bool {
	_, err := s.Run(ctx, "systemctl", "is-enabled", "--quiet", unit)
	return err == nil
}

// held is what was done to SSH, also kept in heldFile until the settings were checked: after a power failure Recover takes it back.
type held struct {
	Before     []string `json:"before"` // units that were enabled
	Masked     []string `json:"masked"` // locked by us (one an administrator locked stays as it is)
	MadeDropin bool     `json:"madeDropin"`
}

const heldFile = "/etc/gatecontrol-agent/ssh-held.json"

func (s *System) saveHeld(h held) error {
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path(heldFile)), 0o750); err != nil {
		return err
	}
	return config.WriteFileAtomic(s.path(heldFile), b, 0o600)
}

// Recover: an earlier run was cut off before it knew whether SSH may go on. SSH is off and locked since then; it becomes as it
// was before.
func (s *System) Recover(ctx context.Context) {
	b, err := os.ReadFile(s.path(heldFile))
	if err != nil {
		return
	}
	var h held
	if json.Unmarshal(b, &h) == nil {
		s.undo(context.WithoutCancel(ctx), h)
	}
	_ = os.Remove(s.path(heldFile))
}

// hold: nobody could sign in over SSH so far. Until the settings were checked the service must not start either (the package
// starts it), not even after a restart of the computer in the middle.
func (s *System) hold(ctx context.Context) (held, error) {
	var h held
	for _, u := range sshUnits {
		out, err := s.Run(ctx, "systemctl", "is-enabled", u)
		state := strings.TrimSpace(out)
		if err == nil && state == "enabled" {
			h.Before = append(h.Before, u)
		}
		if !strings.HasPrefix(state, "masked") {
			h.Masked = append(h.Masked, u)
		}
	}
	f := s.path(dropin)
	_, err := os.Lstat(f)
	h.MadeDropin = errors.Is(err, fs.ErrNotExist)
	if err := s.saveHeld(h); err != nil {
		return held{}, &Error{SSHStart, err.Error()}
	}
	for _, u := range h.Masked {
		_, _ = s.Run(ctx, "systemctl", "mask", u)              // fails for a unit of its own in /etc
		_, _ = s.Run(ctx, "systemctl", "mask", "--runtime", u) // and for one that is there already in /run
	}
	if !h.MadeDropin {
		return h, nil
	}
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil { //nolint:gosec // like the package of the distribution
		return h, &Error{SSHStart, err.Error()}
	}
	text := "# GateControl (agent.sh): SSH was not running before. Keys only, no passwords.\nPasswordAuthentication no\nKbdInteractiveAuthentication no\n"
	if err := config.WriteFileAtomic(f, []byte(text), 0o644); err != nil {
		return h, &Error{SSHStart, err.Error()}
	}
	return h, nil
}

func (s *System) release(ctx context.Context, h held) {
	for _, u := range h.Masked {
		_, _ = s.Run(ctx, "systemctl", "unmask", u)
		_, _ = s.Run(ctx, "systemctl", "unmask", "--runtime", u)
	}
}

func (s *System) undo(ctx context.Context, h held) {
	s.release(ctx, h)
	for _, u := range sshUnits {
		if slices.Contains(h.Before, u) {
			_, _ = s.Run(ctx, "systemctl", "stop", u)
		} else {
			_, _ = s.Run(ctx, "systemctl", "disable", "--now", u)
		}
	}
	if h.MadeDropin {
		_ = os.Remove(s.path(dropin))
	}
	_ = os.Remove(s.path(heldFile))
}

func (s *System) startSSH(ctx context.Context, h held) error {
	_, _ = s.Run(ctx, "ssh-keygen", "-A")
	// a locked service shows no settings. What the package switched on goes off again until the check is through
	s.release(ctx, h)
	unit := "sshd.service"
	if s.enabled(ctx, "ssh.socket") {
		unit = "ssh.socket"
	} else if s.family() == deb {
		unit = "ssh.service"
	}
	for _, u := range sshUnits {
		if !slices.Contains(h.Before, u) {
			_, _ = s.Run(ctx, "systemctl", "disable", u)
		}
	}
	if err := s.keysOnly(ctx, unit); err != nil {
		return err
	}
	if out, err := s.Run(ctx, "systemctl", "enable", "--now", unit); err != nil {
		return &Error{SSHStart, tail(out, 5)}
	}
	_ = os.Remove(s.path(heldFile))
	return nil
}

// sshdSettings: what sshd itself reads, in lower case (OpenSSH 10 writes "Port 22").
func (s *System) sshdSettings(ctx context.Context) (string, error) {
	// (Ubuntu starts sshd on the first connection: its run directory may not exist yet)
	_ = os.MkdirAll(s.path("/run/sshd"), 0o755) //nolint:gosec // as the package makes it
	out, err := s.Run(ctx, "sshd", "-T")
	if err != nil {
		return out, err
	}
	return strings.ToLower(out), nil
}

func hasLine(text, line string) bool {
	return slices.Contains(strings.Split(text, "\n"), line)
}

func hasPrefixLine(text, prefix string) bool {
	return strings.HasPrefix(text, prefix) || strings.Contains(text, "\n"+prefix)
}

var (
	quoted       = regexp.MustCompile(`(?m)^[^#\n]*["'\\]`)
	matchRule    = regexp.MustCompile(`(?mi)^[ \t\r\f\v]*match([ \t\r\f\v=]|$)`)
	includeRule  = regexp.MustCompile(`(?mi)^[ \t\r\f\v]*include[ \t\r\f\v=]+(.*)$`)
	plainPattern = regexp.MustCompile(`^[A-Za-z0-9_./*+,:@%=-]+$`)
	optionsSet   = regexp.MustCompile(`(?m)^[ \t\r\f\v]*(SSHD_OPTS|OPTIONS)=["']*[^"'\s]`)
	argvOf       = regexp.MustCompile(`argv\[\]=([^;]*[^; ]) *;`)
	passwordsOn  = regexp.MustCompile(`(?m)^(password|kbdinteractive|challengeresponse|keyboardinteractive|skey)authentication yes$`)
)

// keysOnly: does sshd refuse passwords for everybody? nil: yes. SSHPasswords: no. SSHUnclear: it cannot be said, Detail names
// the reason. Only plain settings are judged: a rule for certain people (Match), quotes, names with spaces or a service started
// in another way than the packages of the distributions do count as "cannot be said". Include is followed wherever it points
// (Fedora: /etc/crypto-policies).
func (s *System) keysOnly(ctx context.Context, service string) error {
	unclear := func(why string) error { return &Error{SSHUnclear, why} }
	if why := s.plainSettings(); why != "" {
		return unclear(why)
	}

	// the service as systemd will start it: sshd -D, the options from the usual files, and none in there
	show := func(unit, property string) string {
		out, err := s.Run(ctx, "systemctl", "show", "-p", property, "--value", unit)
		if err != nil {
			return "?"
		}
		return strings.TrimSpace(out)
	}
	if service == "ssh.socket" {
		if show("ssh.socket", "Accept") != "no" || show("ssh.socket", "Triggers") != "ssh.service" {
			return unclear("ssh.socket")
		}
		service = "ssh.service"
	}
	starts := argvOf.FindAllStringSubmatch(show(service, "ExecStart"), -1)
	start := ""
	if len(starts) == 1 {
		start = starts[0][1]
	}
	switch start {
	case "/usr/sbin/sshd -D", "/usr/bin/sshd -D", "/usr/sbin/sshd -D $SSHD_OPTS", "/usr/sbin/sshd -D $OPTIONS":
	default:
		return unclear(service + ", ExecStart=" + start)
	}
	for _, w := range strings.Fields(show(service, "Environment")) {
		if strings.Contains(w, "OPT") && !strings.HasSuffix(w, "=") { // Fedora sets "OPTIONS="
			return unclear(service + ", SSHD_OPTS / OPTIONS")
		}
	}
	for _, w := range strings.Fields(show(service, "EnvironmentFiles")) {
		if w != "/etc/default/ssh" && w != "/etc/sysconfig/sshd" && !strings.HasPrefix(w, "(ignore_errors=") {
			return unclear(service + ", SSHD_OPTS / OPTIONS")
		}
	}
	for _, f := range []string{"/etc/default/ssh", "/etc/sysconfig/sshd"} {
		b, err := os.ReadFile(s.path(f)) // #nosec G304 -- fixed paths
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || optionsSet.Match(b) {
			return unclear(service + ", SSHD_OPTS / OPTIONS")
		}
	}

	got, err := s.sshdSettings(ctx)
	if err != nil {
		first, _, _ := strings.Cut(strings.TrimSpace(got), "\n")
		return unclear(first)
	}
	if l := passwordsOn.FindString(got); l != "" {
		return &Error{SSHPasswords, l}
	}
	if !hasLine(got, "passwordauthentication no") {
		return unclear("sshd -T")
	}
	return nil
}

// plainSettings follows sshd_config and its includes → "" or what cannot be judged.
func (s *System) plainSettings() string {
	todo, seen := []string{"/etc/ssh/sshd_config"}, map[string]bool{}
	for len(todo) > 0 {
		f := todo[0]
		todo = todo[1:]
		if strings.ContainsAny(f, " \t\r\n\f\v") {
			return f
		}
		if seen[f] {
			continue
		}
		if fi, err := os.Stat(s.path(f)); err != nil || !fi.Mode().IsRegular() {
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return f
			}
			continue // a pattern that matches nothing
		}
		seen[f] = true
		if len(seen) > 200 {
			return f
		}
		b, err := readSmall(s.path(f))
		switch {
		case err != nil, quoted.Match(b):
			return f
		case matchRule.Match(b):
			return "Match, " + f
		}
		for _, m := range includeRule.FindAllStringSubmatch(string(b), -1) {
			for _, w := range strings.Fields(m[1]) {
				// only names and * are read the same way here and there; sshd knows more ([!a], [[:alpha:]], ? for a byte)
				if !plainPattern.MatchString(w) {
					return "Include " + w + ", " + f
				}
				if !strings.HasPrefix(w, "/") {
					w = "/etc/ssh/" + w
				}
				found, err := filepath.Glob(s.path(w))
				if err != nil {
					return f
				}
				for _, x := range found {
					todo = append(todo, "/"+strings.TrimPrefix(strings.TrimPrefix(x, strings.TrimSuffix(s.Root, "/")), "/"))
				}
			}
		}
	}
	if len(seen) == 0 {
		return "/etc/ssh/sshd_config"
	}
	return ""
}

func readSmall(path string) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- sshd's settings and what they include
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err == nil && len(b) > 1<<20 {
		err = errors.New("too large")
	}
	return b, err
}
