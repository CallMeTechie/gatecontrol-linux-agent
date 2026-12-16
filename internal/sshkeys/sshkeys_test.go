package sshkeys

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const pub = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl gc"

// edKey makes a valid ssh-ed25519 public key line from a seed byte.
func edKey(seed byte) string {
	k := ed25519.NewKeyFromSeed(make([]byte, 32)).Public().(ed25519.PublicKey)
	if seed != 0 {
		s := make([]byte, 32)
		s[0] = seed
		k = ed25519.NewKeyFromSeed(s).Public().(ed25519.PublicKey)
	}
	var b []byte
	for _, part := range [][]byte{[]byte("ssh-ed25519"), k} {
		b = binary.BigEndian.AppendUint32(b, uint32(len(part)))
		b = append(b, part...)
	}
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(b) + " gatecontrol:server"
}

var hub = netip.MustParseAddr("10.8.0.1")

func TestLine(t *testing.T) {
	l, err := Line(pub, hub, 100042)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(l, `from="10.8.0.1",no-agent-forwarding,no-X11-forwarding,no-port-forwarding,no-user-rc ssh-ed25519 AAAA`) || !strings.HasSuffix(l, " gatecontrol-agent:100042") {
		t.Fatal(l)
	}
	if strings.Contains(l, " gc ") {
		t.Fatal("the server's comment must not reach the line")
	}
	if _, err := Line("ssh-rsa AAAA", hub, 1); err == nil {
		t.Fatal("rsa accepted")
	}
	if _, err := Line(pub+"\ncommand=\"x\"", hub, 1); err == nil {
		t.Fatal("a second line in the key accepted")
	}
	if _, err := Line(pub, netip.Addr{}, 1); err == nil {
		t.Fatal("no hub accepted")
	}
	if _, err := Line(pub, hub, 0); err == nil {
		t.Fatal("device 0 accepted")
	}
}

func TestLinesRefuses(t *testing.T) {
	two := []string{edKey(1), edKey(2)}
	l, err := Lines(two, hub, 7)
	if err != nil || len(l) != 2 || !strings.HasSuffix(l[0], " gatecontrol-agent:7") || !strings.HasSuffix(l[1], " gatecontrol-agent:7") {
		t.Fatalf("%v %v", l, err)
	}
	if l, _ := Lines([]string{edKey(1), edKey(1)}, hub, 7); len(l) != 1 {
		t.Fatal("a duplicate key twice")
	}
	if _, err := Lines([]string{edKey(1), edKey(2), edKey(3)}, hub, 7); err == nil {
		t.Fatal("three keys accepted")
	}
	if _, err := Lines(nil, hub, 7); err == nil {
		t.Fatal("no key accepted")
	}
	for _, ip := range []string{"127.0.0.1", "0.0.0.0", "0.1.2.3", "224.0.0.1", "255.255.255.255", "::1", "fd00::1"} {
		if _, err := Lines(two, netip.MustParseAddr(ip), 7); err == nil {
			t.Errorf("from %s accepted", ip)
		}
	}
	// a blob of the wrong length, a type that does not match the blob, junk, control characters
	short := "ssh-ed25519 " + base64.StdEncoding.EncodeToString([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x01x"))
	for _, k := range []string{short, "ssh-ed25519 !!!", "ssh-ed25519", "ssh-ed25519\tAAAA", strings.Replace(edKey(1), " gatecontrol", "\x00gatecontrol", 1), "ecdsa-sha2-nistp256 " + strings.Fields(edKey(1))[1]} {
		if _, err := Lines([]string{k}, hub, 7); err == nil {
			t.Errorf("key %q accepted", k)
		}
	}
}

func TestCheckKeyFingerprint(t *testing.T) {
	key, fp, err := CheckKey(pub)
	if err != nil || key != strings.TrimSuffix(pub, " gc") || !strings.HasPrefix(fp, "SHA256:") || len(fp) != 50 {
		t.Fatalf("%q %q %v", key, fp, err)
	}
}

func TestMerge(t *testing.T) {
	old := "# my keys\nssh-ed25519 AAAAown me@laptop\nfrom=\"10.8.0.1\" ssh-ed25519 OLD gatecontrol-agent:7\nssh-ed25519 AAAAgw gatecontrol:server\n\n"
	got := Merge(old, "NEW1 gatecontrol-agent:8", "NEW2 gatecontrol-agent:8")
	if got != "# my keys\nssh-ed25519 AAAAown me@laptop\nssh-ed25519 AAAAgw gatecontrol:server\nNEW1 gatecontrol-agent:8\nNEW2 gatecontrol-agent:8\n" {
		t.Fatalf("%q", got)
	}
	if Merge(got) != "# my keys\nssh-ed25519 AAAAown me@laptop\nssh-ed25519 AAAAgw gatecontrol:server\n" {
		t.Fatal("remove failed")
	}
	if Merge("", "") != "" {
		t.Fatal("empty")
	}
}

func me(t *testing.T) *Account {
	return &Account{Name: "x", UID: os.Getuid(), GID: os.Getgid(), Home: t.TempDir()}
}

func TestInstallRefusesSymlink(t *testing.T) {
	a := me(t)
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(a.Home, ".ssh")); err != nil {
		t.Fatal(err)
	}
	if err := Install(a, "L gatecontrol-agent:1"); err == nil {
		t.Fatal("symlinked ~/.ssh accepted")
	}
	if _, err := os.Stat(filepath.Join(target, "authorized_keys")); err == nil {
		t.Fatal("wrote through the link")
	}
}

func TestInstallRefusesLinkedFile(t *testing.T) {
	a := me(t)
	_ = os.Mkdir(filepath.Join(a.Home, ".ssh"), 0o700)
	other := filepath.Join(t.TempDir(), "secret")
	_ = os.WriteFile(other, []byte("secret\n"), 0o600)
	ak := filepath.Join(a.Home, ".ssh", "authorized_keys")
	if err := os.Symlink(other, ak); err != nil {
		t.Fatal(err)
	}
	if err := Install(a, "L gatecontrol-agent:1"); err == nil {
		t.Fatal("symlinked authorized_keys accepted")
	}
	_ = os.Remove(ak)
	if err := os.Link(other, ak); err != nil {
		t.Skip("no hard links here")
	}
	if err := Install(a, "L gatecontrol-agent:1"); err == nil {
		t.Fatal("hard-linked authorized_keys accepted")
	}
	if b, _ := os.ReadFile(other); string(b) != "secret\n" {
		t.Fatal("the linked file changed")
	}
}

func TestInstallKeepsOwnLinesAndReportsApplied(t *testing.T) {
	a := me(t)
	_ = os.Mkdir(filepath.Join(a.Home, ".ssh"), 0o700)
	f := filepath.Join(a.Home, ".ssh", "authorized_keys")
	own := "# mine\nssh-ed25519 AAAAown me@laptop\n"
	_ = os.WriteFile(f, []byte(own), 0o600)
	lines, err := Lines([]string{edKey(1), edKey(2)}, hub, 9)
	if err != nil {
		t.Fatal(err)
	}
	if err := Install(a, lines...); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(f)
	if !strings.HasPrefix(string(b), own) || strings.Count(string(b), "gatecontrol-agent:9") != 2 {
		t.Fatalf("%q", b)
	}
	got, err := Applied(a)
	_, fp1, _ := CheckKey(edKey(1))
	_, fp2, _ := CheckKey(edKey(2))
	if err != nil || len(got) != 2 || got[0] != fp1 || got[1] != fp2 {
		t.Fatalf("%v %v", got, err)
	}
	if err := Install(a); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(f); string(b) != own {
		t.Fatalf("%q", b)
	}
	if got, _ := Applied(a); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestInstallWritesAndRemoves(t *testing.T) {
	a := me(t)
	if err := Install(a, "L gatecontrol-agent:1"); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(a.Home, ".ssh", "authorized_keys")
	b, _ := os.ReadFile(f)
	fi, _ := os.Stat(f)
	if string(b) != "L gatecontrol-agent:1\n" || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%q %v", b, fi.Mode())
	}
	if err := Install(a); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(f)
	if len(b) != 0 {
		t.Fatalf("%q", b)
	}
	// removing without ~/.ssh creates nothing
	b2 := me(t)
	if err := Install(b2); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(b2.Home, ".ssh")); err == nil {
		t.Fatal("~/.ssh created to remove nothing")
	}
}

func TestLookupRefuses(t *testing.T) {
	for _, n := range []string{"root", ServiceAccount, "Bad", "a b", "../x", "", "-x"} {
		if _, err := Lookup(n); err == nil {
			t.Errorf("%q accepted", n)
		}
	}
}
