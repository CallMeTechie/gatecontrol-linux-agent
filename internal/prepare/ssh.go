package prepare

import (
	"context"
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

// The rule for everything here: what was switched on stays switched on, whatever happens — a refused code, a stop, a power failure at any
// point. So SSH that runs is not touched, SSH that is switched on (and only stopped) keeps its settings and is at most started, and
// one an administrator locked stays locked. Only where SSH was off or not there at all is it switched on, with keys only and
// checked before.

// the units of the distributions; on Debian and Ubuntu sshd.service is another name of ssh.service ("alias") and is left alone
var sshUnits = []string{"ssh.socket", "ssh.service", "sshd.socket", "sshd.service"}

const dropin = "/etc/ssh/sshd_config.d/01-gatecontrol.conf"

const dropinText = "# GateControl (agent.sh): SSH was not running before. Keys only, no passwords.\nPasswordAuthentication no\nKbdInteractiveAuthentication no\n"

func (s *System) loadState(ctx context.Context, unit string) string {
	out, _ := s.Run(ctx, "systemctl", "show", "-p", "LoadState", "--value", unit)
	return strings.TrimSpace(out)
}

// leftOver: only the rest of a removed package? Its units say not-found, also while one is still active (Ubuntu: ssh.socket, until
// the next start of the computer, with nothing behind it). Ubuntu 22.04 locks them instead and notes that it was the package.
func (s *System) leftOver(ctx context.Context, unit string) bool {
	switch s.loadState(ctx, unit) {
	case "not-found":
		return true
	case "masked":
		_, err := os.Lstat(s.path("/var/lib/systemd/deb-systemd-helper-masked/" + unit))
		return err == nil && !s.have("sshd")
	}
	return false
}

// sshRuns: SSH that somebody may rely on, wherever its sshd and its unit come from. A service that runs always counts, also when its
// unit is gone: only a socket can be active with nothing behind it.
func (s *System) sshRuns(ctx context.Context) bool {
	_, _ = s.Run(ctx, "systemctl", "daemon-reload")
	for _, u := range sshUnits {
		if _, err := s.Run(ctx, "systemctl", "is-active", "--quiet", u); err == nil && (strings.HasSuffix(u, ".service") || s.loadState(ctx, u) == "loaded") {
			return true
		}
	}
	return false
}

func (s *System) anyActive(ctx context.Context, units []string) bool {
	return slices.ContainsFunc(units, func(u string) bool {
		_, err := s.Run(ctx, "systemctl", "is-active", "--quiet", u)
		return err == nil
	})
}

var port22 = regexp.MustCompile(`(?m)^ *\d+: [0-9A-F]+:0016 [0-9A-F]+:0000 0A `) // (0A: it listens)

func (s *System) portTaken() bool {
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		if b, err := os.ReadFile(s.path(f)); err == nil && port22.Match(b) { // #nosec G304 -- fixed paths
			return true
		}
	}
	return false
}

// units: what systemd says about each (enabled, disabled, masked, alias, …; "" there is none).
func (s *System) units(ctx context.Context) map[string]string {
	m := map[string]string{}
	for _, u := range sshUnits {
		out, _ := s.Run(ctx, "systemctl", "is-enabled", u) // (it fails for everything that is not on)
		m[u], _, _ = strings.Cut(strings.TrimSpace(out), "\n")
	}
	return m
}

func on(state string) bool {
	return state == "enabled" || state == "enabled-runtime" || state == "generated" || state == "static"
}

func firstOn(m map[string]string) string {
	for _, u := range sshUnits {
		if on(m[u]) {
			return u
		}
	}
	return ""
}

func (s *System) mainUnit() string {
	if s.family() == deb {
		return "ssh.service"
	}
	return "sshd.service"
}

func nothing() {}

// bringUpSSH, where it does not run. install brings the missing packages. undo is never nil.
func (s *System) bringUpSSH(ctx context.Context, install func() error) (undo func(), err error) {
	installed := s.have("sshd")
	before := s.units(ctx)
	var left []string // what a removed package left behind: whether that is switched on counts for nothing
	for _, u := range sshUnits {
		if s.leftOver(ctx, u) {
			left, before[u] = append(left, u), ""
		}
	}
	// a server under a name nobody knows, or something else: two do not fit, and the try alone would hurt it (/run/sshd goes with
	// the service that fails)
	if !s.anyActive(ctx, left) && s.portTaken() {
		return nothing, &Error{SSHStart, "Port 22: used by another program"}
	}
	if unit := firstOn(before); unit != "" {
		if !installed { // a server of somebody's own that is stopped right now
			return nothing, &Error{SSHUnclear, unit}
		}
		// it starts with the computer anyway, with the settings it has (one that never ran has no keys of its own yet, and sshd
		// says nothing about its settings then)
		_, _ = s.Run(ctx, "ssh-keygen", "-A")
		if err := s.keysOnly(ctx, unit); err != nil {
			return nothing, err
		}
		if err := install(); err != nil {
			return nothing, err
		}
		undo := func() { s.stop(ctx) }
		if out, err := s.Run(ctx, "systemctl", "start", unit); err != nil {
			return undo, &Error{SSHStart, tail(out, 5)}
		}
		return undo, nil
	}
	if strings.HasPrefix(before[s.mainUnit()], "masked") {
		return nothing, &Error{SSHLocked, s.mainUnit()}
	}

	made, err := s.makeDropin()
	forget := func() {
		if made {
			_ = os.Remove(s.path(dropin))
		}
	}
	undo = func() {
		for u, state := range s.units(ctx) {
			if on(state) && !on(before[u]) {
				_, _ = s.Run(ctx, "systemctl", "disable", u)
			}
		}
		s.stop(ctx)
		forget()
	}
	if err != nil {
		return forget, err
	}
	if !installed {
		// the package may start the service by itself: what an earlier installation left behind is checked before
		if err := s.leftovers(); err != nil {
			return forget, err // (nothing was started or stopped: a server of somebody's own goes on)
		}
	}
	for _, u := range left { // a socket that was left over would let the new server answer at once
		_, _ = s.Run(ctx, "systemctl", "stop", u)
	}
	if err := install(); err != nil {
		return undo, err
	}
	_, _ = s.Run(ctx, "ssh-keygen", "-A")
	now := s.units(ctx)
	unit := s.mainUnit()
	if on(now["ssh.socket"]) {
		accept, _ := s.Run(ctx, "systemctl", "show", "-p", "Accept", "--value", "ssh.socket")
		if slices.Contains(left, "ssh.socket") && strings.TrimSpace(accept) == "yes" {
			// Debian, Ubuntu 22.04 (one sshd for each connection): the package itself never switches it on, a removed one left it so
			_, _ = s.Run(ctx, "systemctl", "disable", "--now", "ssh.socket")
		} else {
			unit = "ssh.socket"
		}
	}
	if strings.HasPrefix(now[unit], "masked") {
		return undo, &Error{SSHLocked, unit}
	}
	if err := s.keysOnly(ctx, unit); err != nil {
		return undo, err
	}
	if out, err := s.Run(ctx, "systemctl", "enable", "--now", unit); err != nil {
		return undo, &Error{SSHStart, tail(out, 5)}
	}
	return undo, nil
}

// stop SSH that did not run before. (Sessions that are open stay.)
func (s *System) stop(ctx context.Context) {
	for _, u := range sshUnits {
		_, _ = s.Run(ctx, "systemctl", "stop", u)
	}
}

// makeDropin: keys only, before sshd reads anything else. → whether the file is ours (also one of a run that was cut off).
func (s *System) makeDropin() (bool, error) {
	f := s.path(dropin)
	b, err := os.ReadFile(f) // #nosec G304 -- a fixed path
	if err == nil {
		return string(b) == dropinText, nil
	}
	if _, err := os.Lstat(f); !errors.Is(err, fs.ErrNotExist) {
		return false, nil // something of somebody else; the check says whether it will do
	}
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil { //nolint:gosec // like the package of the distribution
		return false, &Error{SSHStart, err.Error()}
	}
	if err := config.WriteFileAtomic(f, []byte(dropinText), 0o644); err != nil {
		return false, &Error{SSHStart, err.Error()}
	}
	return true, nil
}

// leftovers of an earlier installation: would the sshd that comes now let somebody in with a password? Before it is there only
// the files can be read (keysOnly asks sshd itself afterwards).
func (s *System) leftovers() error {
	for _, u := range sshUnits {
		for _, f := range []string{"/etc/systemd/system/" + u, "/etc/systemd/system/" + u + ".d"} {
			// (a link of the removed package points to nothing; one to /dev/null is a lock)
			if fi, err := os.Stat(s.path(f)); err == nil && (fi.IsDir() || fi.Mode().IsRegular()) {
				return &Error{SSHUnclear, f}
			}
		}
	}
	if s.optionsElsewhere() {
		return &Error{SSHUnclear, "SSHD_OPTS / OPTIONS"}
	}
	main := "/etc/ssh/sshd_config"
	r := &reading{s: s, seen: map[string]bool{}, values: map[string]string{}}
	if _, err := os.Lstat(s.path(main)); errors.Is(err, fs.ErrNotExist) {
		r.include("/etc/ssh/sshd_config.d/*.conf", main) // the package brings one that begins like this
	} else {
		r.file(main)
	}
	if r.why != "" {
		return &Error{SSHUnclear, r.why}
	}
	for _, k := range []string{"passwordauthentication", "kbdinteractiveauthentication"} {
		if r.values[k] != "no" {
			return &Error{SSHPasswords, k + " " + r.values[k] + ", " + main}
		}
	}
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
	setting      = regexp.MustCompile(`(?m)^[ \t\r\f\v]*([A-Za-z0-9]+)[ \t\r\f\v=]+(.*)$`)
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
	if s.optionsElsewhere() {
		return unclear(service + ", SSHD_OPTS / OPTIONS")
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

// optionsElsewhere: the files the service takes its command line from name options.
func (s *System) optionsElsewhere() bool {
	for _, f := range []string{"/etc/default/ssh", "/etc/sysconfig/sshd"} {
		b, err := os.ReadFile(s.path(f)) // #nosec G304 -- fixed paths
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || optionsSet.Match(b) {
			return true
		}
	}
	return false
}

// plainSettings follows sshd_config and its includes → "" or what cannot be judged.
func (s *System) plainSettings() string {
	r := &reading{s: s, seen: map[string]bool{}, values: map[string]string{}}
	r.file("/etc/ssh/sshd_config")
	if r.why == "" && len(r.seen) == 0 {
		return "/etc/ssh/sshd_config"
	}
	return r.why
}

// reading sshd_config the way sshd does: in order, an Include in its place, the first value counts.
type reading struct {
	s      *System
	seen   map[string]bool
	values map[string]string
	why    string // what cannot be judged
}

// other names of the same setting
var sameSetting = map[string]string{"challengeresponseauthentication": "kbdinteractiveauthentication", "skeyauthentication": "kbdinteractiveauthentication"}

func (r *reading) file(f string) {
	if r.why != "" || r.seen[f] {
		return
	}
	if strings.ContainsAny(f, " \t\r\n\f\v") {
		r.why = f
		return
	}
	if fi, err := os.Stat(r.s.path(f)); err != nil || !fi.Mode().IsRegular() {
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			r.why = f
		}
		return // a pattern that matches nothing
	}
	r.seen[f] = true
	b, err := readSmall(r.s.path(f))
	switch {
	case len(r.seen) > 200, err != nil, quoted.Match(b):
		r.why = f
		return
	case matchRule.Match(b):
		r.why = "Match, " + f
		return
	}
	for _, m := range setting.FindAllStringSubmatch(string(b), -1) {
		key := strings.ToLower(m[1])
		if key == "include" {
			for _, w := range strings.Fields(m[2]) {
				r.include(w, f)
			}
			continue
		}
		if k := sameSetting[key]; k != "" {
			key = k
		}
		if v := strings.Fields(strings.ToLower(m[2])); len(v) > 0 && r.values[key] == "" {
			r.values[key] = v[0]
		}
	}
}

func (r *reading) include(w, in string) {
	if r.why != "" {
		return
	}
	// only names and * are read the same way here and there; sshd knows more ([!a], [[:alpha:]], ? for a byte)
	if !plainPattern.MatchString(w) {
		r.why = "Include " + w + ", " + in
		return
	}
	if !strings.HasPrefix(w, "/") {
		w = "/etc/ssh/" + w
	}
	found, err := filepath.Glob(r.s.path(w))
	if err != nil {
		r.why = in
		return
	}
	for _, x := range found { // in the order of their names
		r.file("/" + strings.TrimPrefix(strings.TrimPrefix(x, strings.TrimSuffix(r.s.Root, "/")), "/"))
	}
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
