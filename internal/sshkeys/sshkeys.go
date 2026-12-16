// Package sshkeys writes GateControl's authorized_keys line(s) for a shared account:
//
//	from="10.8.0.1",no-agent-forwarding,no-X11-forwarding,no-port-forwarding,no-user-rc ssh-ed25519 AAAA… gatecontrol-agent:<deviceId>
//
// Only GateControl's server (the hub address) may use the key. While GateControl changes its key there
// are two such lines (old and new key, same comment). Other lines stay untouched, old lines of the agent
// are replaced. Runs as root (the helper gatecontrol-agent apply-ssh or sudo gatecontrol-agent …): every
// file operation stays below the account's home (os.Root), it never follows a symbolic link in ~/.ssh,
// refuses files of other accounts and hands the files to the account.
package sshkeys

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"os/user"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/detect"
)

// Marker starts the comment of the agent's lines.
const Marker = "gatecontrol-agent"

// Options of every line of the agent (as on the gateway: no forwarding, no ~/.ssh/rc).
const Options = "no-agent-forwarding,no-X11-forwarding,no-port-forwarding,no-user-rc"

// MaxKeys: GateControl hands at most two keys (old and new while its key changes).
const MaxKeys = 2

// ServiceAccount runs the service; it is never shared (its home is the state directory).
const ServiceAccount = "gatecontrol"

// ed25519 public key blob: string "ssh-ed25519" + string(32 bytes)
const ed25519BlobLen = 4 + 11 + 4 + 32

// CheckKey checks "ssh-ed25519 <base64> [comment]" strictly and returns "ssh-ed25519 <base64>"
// and the fingerprint (SHA256:…, as ssh-keygen -l prints it). The comment is dropped.
func CheckKey(publicKey string) (key, fingerprint string, err error) {
	if len(publicKey) > 1024 || strings.ContainsFunc(publicKey, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", "", errors.New("sshkeys: invalid key")
	}
	f := strings.Fields(publicKey)
	if len(f) < 2 || f[0] != "ssh-ed25519" {
		return "", "", errors.New("sshkeys: GateControl's key must be ssh-ed25519")
	}
	raw, err := base64.StdEncoding.DecodeString(f[1])
	if err != nil || len(raw) != ed25519BlobLen {
		return "", "", errors.New("sshkeys: invalid ssh-ed25519 key")
	}
	k, err := detect.ParsePublicKey(f[0] + " " + f[1])
	if err != nil {
		return "", "", fmt.Errorf("sshkeys: %w", err)
	}
	return f[0] + " " + f[1], "SHA256:" + k.SHA256, nil
}

// ValidFrom: a unicast IPv4 address (no 0.x, loopback, multicast or broadcast).
func ValidFrom(ip netip.Addr) bool {
	return ip.IsValid() && ip.Is4() && !ip.IsLoopback() && !ip.IsMulticast() && !ip.IsUnspecified() &&
		ip.As4()[0] != 0 && ip.As4()[0] < 224
}

// Lines renders the restricted lines (one per key, at most two, duplicates once).
func Lines(keys []string, from netip.Addr, deviceID int) ([]string, error) {
	if len(keys) == 0 || len(keys) > MaxKeys {
		return nil, errors.New("sshkeys: one or two keys")
	}
	if !ValidFrom(from) {
		return nil, errors.New("sshkeys: invalid hub address")
	}
	if deviceID <= 0 {
		return nil, errors.New("sshkeys: invalid device")
	}
	var out []string
	seen := map[string]bool{}
	for _, k := range keys {
		key, _, err := CheckKey(k)
		if err != nil {
			return nil, err
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, fmt.Sprintf(`from="%s",%s %s %s:%d`, from, Options, key, Marker, deviceID))
	}
	return out, nil
}

// Line renders one line (kept for callers with one key).
func Line(publicKey string, from netip.Addr, deviceID int) (string, error) {
	l, err := Lines([]string{publicKey}, from, deviceID)
	if err != nil {
		return "", err
	}
	return l[0], nil
}

// Merge returns the content with the agent's lines replaced (lines empty: removed).
func Merge(old string, lines ...string) string {
	var out []string
	sc := bufio.NewScanner(strings.NewReader(old))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		l := sc.Text()
		if IsOurs(l) {
			continue
		}
		out = append(out, l)
	}
	for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
		out = out[:len(out)-1]
	}
	for _, l := range lines {
		if l != "" {
			out = append(out, l)
		}
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\n") + "\n"
}

// IsOurs: the last field (the comment) is gatecontrol-agent:<…>.
func IsOurs(l string) bool {
	f := strings.Fields(l)
	return len(f) > 0 && strings.HasPrefix(f[len(f)-1], Marker+":")
}

// Fingerprints of the agent's lines in the content (in order, without duplicates).
func Fingerprints(content string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, l := range strings.Split(content, "\n") {
		if !IsOurs(l) {
			continue
		}
		f := strings.Fields(l)
		for i := 0; i+1 < len(f); i++ {
			if f[i] != "ssh-ed25519" {
				continue
			}
			if _, fp, err := CheckKey(f[i] + " " + f[i+1]); err == nil && !seen[fp] {
				seen[fp] = true
				out = append(out, fp)
			}
			break
		}
	}
	return out
}

// Account is a local account that may be shared.
type Account struct {
	Name string
	UID  int
	GID  int
	Home string
}

var nameRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// ValidName: what useradd accepts on all supported distributions (lower case, ≤ 32).
func ValidName(name string) bool { return nameRE.MatchString(name) }

// Lookup finds the account; root, the service account and accounts without a home are refused.
func Lookup(name string) (*Account, error) {
	if !ValidName(name) {
		return nil, fmt.Errorf("sshkeys: invalid account name %q", name)
	}
	if name == "root" {
		return nil, errors.New("sshkeys: root cannot be shared — name a normal account")
	}
	if name == ServiceAccount {
		return nil, errors.New("sshkeys: the service account cannot be shared")
	}
	u, err := user.Lookup(name)
	if err != nil {
		return nil, fmt.Errorf("sshkeys: no account %q", name)
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	if uid == 0 {
		return nil, errors.New("sshkeys: root cannot be shared — name a normal account")
	}
	if u.HomeDir == "" || u.HomeDir == "/" || u.HomeDir == "/nonexistent" || !strings.HasPrefix(u.HomeDir, "/") {
		return nil, fmt.Errorf("sshkeys: account %q has no home directory", name)
	}
	return &Account{Name: u.Username, UID: uid, GID: gid, Home: u.HomeDir}, nil
}

// ownerOf → the owner and whether the file has exactly one link.
func ownerOf(fi fs.FileInfo) (uid int, oneLink bool, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false, false
	}
	return int(st.Uid), st.Nlink == 1, true
}

// openHome opens the account's home as a root that operations cannot leave. The home must be a plain
// directory of the account or of root.
func openHome(a *Account) (*os.Root, error) {
	fi, err := os.Lstat(a.Home)
	if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("sshkeys: home of %s missing", a.Name)
	}
	if uid, _, ok := ownerOf(fi); ok && uid != a.UID && uid != 0 {
		return nil, errors.New("sshkeys: home belongs to another account — refusing")
	}
	return os.OpenRoot(a.Home)
}

// openSSH opens ~/.ssh (create: made 0700 for the account when missing) → nil, nil when missing.
func openSSH(a *Account, home *os.Root, create bool) (*os.Root, error) {
	fi, err := home.Lstat(".ssh")
	switch {
	case errors.Is(err, os.ErrNotExist):
		if !create {
			return nil, nil
		}
		if err := home.Mkdir(".ssh", 0o700); err != nil {
			return nil, err
		}
		if err := home.Lchown(".ssh", a.UID, a.GID); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	case fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir():
		return nil, errors.New("sshkeys: ~/.ssh is not a plain directory — refusing")
	}
	r, err := home.OpenRoot(".ssh")
	if err != nil {
		return nil, err
	}
	// check what was opened (not the name: it may have been swapped meanwhile)
	fi, err = r.Stat(".")
	if err != nil {
		_ = r.Close()
		return nil, err
	}
	if uid, _, ok := ownerOf(fi); !fi.IsDir() || (ok && uid != a.UID) {
		_ = r.Close()
		return nil, errors.New("sshkeys: ~/.ssh belongs to another account — refusing")
	}
	return r, nil
}

// readKeys reads authorized_keys below ~/.ssh ("" when missing): a plain file of the account with one link.
func readKeys(a *Account, dir *os.Root) (string, bool, error) {
	fi, err := dir.Lstat("authorized_keys")
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return "", false, errors.New("sshkeys: authorized_keys is not a plain file — refusing")
	}
	f, err := dir.OpenFile("authorized_keys", os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = f.Close() }()
	fi, err = f.Stat()
	if err != nil {
		return "", false, err
	}
	uid, oneLink, ok := ownerOf(fi)
	if !fi.Mode().IsRegular() || (ok && (uid != a.UID || !oneLink)) {
		return "", false, errors.New("sshkeys: authorized_keys belongs to another account or has more links — refusing")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return "", false, err
	}
	if len(b) > maxFile {
		return "", false, errors.New("sshkeys: authorized_keys too large")
	}
	return string(b), true, nil
}

// Install writes the agent's lines for the account (none: removes them). Other lines stay as they are.
func Install(a *Account, lines ...string) error {
	want := false
	for _, l := range lines {
		if l != "" {
			want = true
		}
	}
	home, err := openHome(a)
	if err != nil {
		if !want {
			return nil // nothing to remove without a home
		}
		return err
	}
	defer func() { _ = home.Close() }()
	dir, err := openSSH(a, home, want)
	if err != nil || dir == nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	old, exists, err := readKeys(a, dir)
	if err != nil {
		return err
	}
	if !exists && !want {
		return nil
	}
	next := Merge(old, lines...)
	if exists && next == old {
		return nil
	}
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	tmp := ".authorized_keys.gc-" + hex.EncodeToString(rnd[:])
	f, err := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Remove(tmp) }()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chown(a.UID, a.GID); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.WriteString(next); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return dir.Rename(tmp, "authorized_keys")
}

// Applied returns the fingerprints of the agent's lines in the account's authorized_keys.
func Applied(a *Account) ([]string, error) {
	home, err := openHome(a)
	if err != nil {
		return []string{}, err
	}
	defer func() { _ = home.Close() }()
	dir, err := openSSH(a, home, false)
	if err != nil || dir == nil {
		return []string{}, err
	}
	defer func() { _ = dir.Close() }()
	content, _, err := readKeys(a, dir)
	if err != nil {
		return []string{}, err
	}
	return Fingerprints(content), nil
}

const maxFile = 4 << 20
