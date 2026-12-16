// Package sshhelper is the bridge between the service (account gatecontrol, no root, no access to /home)
// and the root helper gatecontrol-agent apply-ssh (gatecontrol-agent-ssh.path → .service):
//
//	the service writes   /var/lib/gatecontrol-agent/ssh.want   {"v":1,"on":true,"account":"wartung","keys":[…],"from":"10.8.0.1","deviceId":7}
//	               and   /var/lib/gatecontrol-agent/ssh.apply  (the flag that starts the helper)
//	the helper reads it as JSON (never as shell code), checks everything again and writes the line(s)
//	with sshkeys for an account of the local list /etc/gatecontrol-agent/ssh-accounts (only root writes it),
//	then                 /var/lib/gatecontrol-agent/ssh.status {"v":1,"on":true,"account":"wartung","applied":["SHA256:…"],…}
//
// The wish only says which key, from where and for which account; options and comment come from sshkeys.
// root and the service account are never possible, an account outside the local list neither (the
// account of a local `share ssh` counts as listed). Anything invalid switches the line off.
package sshhelper

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/config"
	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/sshkeys"
)

// Version of the files ssh.want and ssh.status.
const Version = 1

// MaxWant is the largest wish the helper reads.
const MaxWant = 8 << 10

// MaxAccounts in the local list.
const MaxAccounts = 64

// Want is ssh.want.
type Want struct {
	V        int      `json:"v"`
	On       bool     `json:"on"`
	Account  string   `json:"account,omitempty"`
	Keys     []string `json:"keys,omitempty"`
	From     string   `json:"from,omitempty"`
	DeviceID int      `json:"deviceId,omitempty"`
	KeyMode  string   `json:"keyMode,omitempty"` // core | device (shown only)
}

// Status is ssh.status.
type Status struct {
	V       int       `json:"v"`
	At      time.Time `json:"at"`
	On      bool      `json:"on"`
	Account string    `json:"account,omitempty"`
	From    string    `json:"from,omitempty"`
	KeyMode string    `json:"keyMode,omitempty"`
	Applied []string  `json:"applied"`
	Error   string    `json:"error,omitempty"`
}

// Error codes of the helper (ssh.status error, reported in the heartbeat as ssh.error).
const (
	ErrWantInvalid    = "want_invalid"
	ErrKeyInvalid     = "key_invalid"
	ErrFromInvalid    = "from_invalid"
	ErrAccountInvalid = "account_invalid"
	ErrNotAllowed     = "account_not_allowed"
	ErrAccountMissing = "account_missing"
	ErrWriteFailed    = "authorized_keys_failed"
	ErrNotEnrolled    = "not_enrolled"
)

// ── the local list of accounts ──

// LoadAccounts reads the list (missing: empty). One account per line, # starts a comment.
func LoadAccounts(path string) ([]string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // #nosec G304 -- fixed path of the agent
	if errors.Is(err, os.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return []string{}, err
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return []string{}, errors.New("ssh-accounts is not a plain file")
	}
	out := []string{}
	sc := bufio.NewScanner(io.LimitReader(f, 64<<10))
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if i := strings.IndexByte(l, '#'); i >= 0 {
			l = strings.TrimSpace(l[:i])
		}
		if l == "" || !sshkeys.ValidName(l) || l == "root" || l == sshkeys.ServiceAccount || slices.Contains(out, l) {
			continue
		}
		out = append(out, l)
		if len(out) == MaxAccounts {
			break
		}
	}
	return out, sc.Err()
}

// SaveAccounts writes the list (root:<group> 0640; gid < 0 keeps root's group).
func SaveAccounts(path string, accounts []string, gid int) error {
	if len(accounts) > MaxAccounts {
		return fmt.Errorf("at most %d accounts", MaxAccounts)
	}
	var b strings.Builder
	b.WriteString("# GateControl agent: accounts GateControl's SSH line may go to (sudo gatecontrol-agent ssh allow|disallow).\n")
	b.WriteString("# The switch in Fernzugriff can only choose one of these. root is never possible.\n")
	for _, a := range accounts {
		if !sshkeys.ValidName(a) || a == "root" || a == sshkeys.ServiceAccount {
			return fmt.Errorf("invalid account %q", a)
		}
		b.WriteString(a + "\n")
	}
	if err := config.WriteFileAtomic(path, []byte(b.String()), 0o640); err != nil {
		return err
	}
	if gid >= 0 {
		return os.Chown(path, 0, gid)
	}
	return nil
}

// ── the service side ──

// Encode renders the wish (stable, compared byte for byte before writing).
func Encode(w Want) []byte {
	w.V = Version
	if !w.On {
		w = Want{V: Version}
	}
	b, _ := json.Marshal(w)
	return append(b, '\n')
}

// WriteWant writes the wish and the flag when the wish differs from the file → whether it wrote.
func WriteWant(p config.Paths, w Want) (bool, error) {
	b := Encode(w)
	if old, err := readLimited(p.SSHWant()); err == nil && string(old) == string(b) {
		return false, nil
	}
	if err := config.WriteFileAtomic(p.SSHWant(), b, 0o640); err != nil {
		return false, err
	}
	return true, config.WriteFileAtomic(p.SSHApply(), []byte("1\n"), 0o600)
}

// ReadStatus reads ssh.status (missing: nil, nil).
func ReadStatus(path string) (*Status, error) {
	b, err := readLimited(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var s Status
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	if s.Applied == nil {
		s.Applied = []string{}
	}
	return &s, nil
}

// readLimited reads a plain file (no symbolic link, no FIFO) of at most MaxWant bytes.
func readLimited(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // #nosec G304 -- fixed paths of the agent
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("not a plain file")
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxWant+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxWant {
		return nil, errors.New("too large")
	}
	return b, nil
}

// ── the root side ──

// checked is a wish that passed every check.
type checked struct {
	on       bool
	account  string
	keys     []string
	from     netip.Addr
	deviceID int
	keyMode  string
}

// check parses and checks the wish against the settings (agent.json, written by root) and the local list.
func check(raw []byte, cfg *config.Agent, allowed []string) (checked, string) {
	var w Want
	if err := json.Unmarshal(raw, &w); err != nil || w.V != Version {
		return checked{}, ErrWantInvalid
	}
	if !w.On {
		return checked{}, ""
	}
	if !sshkeys.ValidName(w.Account) {
		return checked{}, ErrAccountInvalid
	}
	if w.Account == "root" || w.Account == sshkeys.ServiceAccount {
		return checked{}, ErrNotAllowed
	}
	if !slices.Contains(allowed, w.Account) {
		return checked{}, ErrNotAllowed
	}
	if len(w.Keys) == 0 || len(w.Keys) > sshkeys.MaxKeys {
		return checked{}, ErrKeyInvalid
	}
	keys := make([]string, 0, len(w.Keys))
	for _, k := range w.Keys {
		key, _, err := sshkeys.CheckKey(k)
		if err != nil {
			return checked{}, ErrKeyInvalid
		}
		keys = append(keys, key)
	}
	from, err := netip.ParseAddr(w.From)
	if err != nil || !sshkeys.ValidFrom(from) || !fromAllowed(from, cfg) {
		return checked{}, ErrFromInvalid
	}
	if w.DeviceID <= 0 || w.DeviceID > 1<<30 {
		return checked{}, ErrWantInvalid
	}
	mode := w.KeyMode
	if mode != "core" && mode != "device" {
		mode = ""
	}
	return checked{on: true, account: w.Account, keys: keys, from: from, deviceID: w.DeviceID, keyMode: mode}, ""
}

// fromAllowed: the address lies in the VPN network of agent.json (else it must be the hub).
func fromAllowed(from netip.Addr, cfg *config.Agent) bool {
	if p, err := netip.ParsePrefix(cfg.Subnet); err == nil && p.Addr().Is4() {
		return p.Masked().Contains(from)
	}
	hub, err := netip.ParseAddr(cfg.Hub)
	return err == nil && hub == from
}

// Allowed is the local list plus the account of a local `share ssh` (agent.json, written by root).
func Allowed(p config.Paths, cfg *config.Agent) []string {
	list, _ := LoadAccounts(p.SSHAccounts())
	if cfg != nil && cfg.SSH.Enabled && cfg.SSH.User != "" && sshkeys.ValidName(cfg.SSH.User) && !slices.Contains(list, cfg.SSH.User) {
		list = append(list, cfg.SSH.User)
	}
	return list
}

// Lookup finds an account (tests replace it).
var Lookup = sshkeys.Lookup

// Apply is the root helper: it reads the wish, writes or removes the lines and writes ssh.status.
func Apply(p config.Paths, log *slog.Logger) (*Status, error) {
	unlock, err := lock(p.Etc)
	if err != nil {
		return nil, err
	}
	defer unlock()
	// first consume the flag: a new wish of the service sets it again
	_ = os.Remove(p.SSHApply())
	cfg, cerr := config.Store{P: p}.LoadAgent()
	prev, _ := ReadStatus(p.SSHStatus())
	st := &Status{V: Version, At: time.Now().UTC(), Applied: []string{}}
	var c checked
	switch {
	case cerr != nil:
		st.Error = ErrNotEnrolled
		cfg = nil
	default:
		raw, err := readLimited(p.SSHWant())
		switch {
		case errors.Is(err, os.ErrNotExist):
			// no wish yet: nothing on
		case err != nil:
			st.Error = ErrWantInvalid
		default:
			c, st.Error = check(raw, cfg, Allowed(p, cfg))
		}
	}
	var target *sshkeys.Account
	if c.on {
		acc, err := Lookup(c.account)
		if err != nil {
			st.Error = ErrAccountMissing
			c = checked{}
		} else {
			target = acc
		}
	}
	// the lines go from every other account they may be in
	others := Allowed(p, cfg)
	if cfg != nil && cfg.SSH.User != "" && !slices.Contains(others, cfg.SSH.User) {
		others = append(others, cfg.SSH.User)
	}
	if prev != nil && prev.Account != "" && !slices.Contains(others, prev.Account) {
		others = append(others, prev.Account)
	}
	for _, name := range others {
		if target != nil && name == target.Name {
			continue
		}
		acc, err := Lookup(name)
		if err != nil {
			continue
		}
		if err := sshkeys.Install(acc); err != nil {
			log.Warn("GateControl's SSH line not removed", "account", name, "err", err)
		}
	}
	if target != nil {
		lines, err := sshkeys.Lines(c.keys, c.from, c.deviceID)
		if err == nil {
			err = sshkeys.Install(target, lines...)
		}
		if err != nil {
			log.Error("GateControl's SSH line not written", "account", target.Name, "err", err)
			st.Error = ErrWriteFailed
		} else {
			st.On, st.Account, st.From, st.KeyMode = true, target.Name, c.from.String(), c.keyMode
		}
		if applied, err := sshkeys.Applied(target); err == nil {
			st.Applied = applied
		}
		if !st.On {
			st.Account = target.Name
		}
	}
	if err := config.WriteFileAtomic(p.SSHStatus(), append(mustJSON(st), '\n'), 0o644); err != nil {
		return st, err
	}
	if st.On {
		log.Info("GateControl's SSH line written", "account", st.Account, "from", st.From, "keys", strings.Join(st.Applied, ","))
	} else if st.Error != "" && st.Error != ErrNotEnrolled {
		log.Warn("SSH wish refused — GateControl's line is off", "error", st.Error)
	} else {
		log.Info("GateControl's SSH line is off")
	}
	return st, nil
}

// RemoveEverywhere removes the lines from every account they may be in (unenroll, disallow).
func RemoveEverywhere(p config.Paths, extra ...string) {
	unlock, err := lock(p.Etc)
	if err == nil {
		defer unlock()
	}
	cfg, _ := config.Store{P: p}.LoadAgent()
	names, _ := LoadAccounts(p.SSHAccounts())
	if cfg != nil && cfg.SSH.User != "" {
		names = append(names, cfg.SSH.User)
	}
	if prev, _ := ReadStatus(p.SSHStatus()); prev != nil && prev.Account != "" {
		names = append(names, prev.Account)
	}
	names = append(names, extra...)
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] {
			continue
		}
		seen[n] = true
		if acc, err := Lookup(n); err == nil {
			_ = sshkeys.Install(acc)
		}
	}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// lock serializes helper runs (the path unit and a sudo command at the same time) on the settings directory:
// only root can replace it, and flock needs no write access.
func lock(dir string) (func(), error) {
	f, err := os.Open(dir) // #nosec G304 -- the agent's settings directory
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
