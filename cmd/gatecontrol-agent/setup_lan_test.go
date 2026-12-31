package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLinkKind(t *testing.T) {
	// name → kind, and what lies in /sys/class/net/<name>
	links := map[string][]string{
		"eth0": {"device", "device"}, "wlan0": {"device", "device"}, "tap0": {"tuntap", "tun_flags"}, "tap1": {"tuntap", "tun_flags"}, "vx0": {"vxlan"}, "gre0": {"gretap", "lower_eth0"}, "odd0": {"device"},
		"veth1": {"veth"}, "vlan5": {"vlan", "lower_eth0"}, "vlan6": {"vlan", "lower_tap0"}, "mac0": {"macvlan", "lower_eth0"}, "mac1": {"macvlan", "lower_tap0"}, "mac2": {"macvlan"},
		"bond0": {"bond", "lower_eth0", "lower_wlan0"}, "bond1": {"bond", "lower_eth0", "lower_vx0"},
		"br0": {"bridge", "brif/eth0", "lower_eth0"}, "br1": {"bridge", "brif/vlan5", "brif/veth1", "lower_vlan5", "lower_veth1"}, "br2": {"bridge", "brif/vx0"},
		"br3": {"bridge", "brif/eth0", "brif/tap0"}, "br4": {"bridge", "brif/tap1"}, "br5": {"bridge", "brif/vlan6", "brif/eth0"}, "docker0": {"bridge"}, "deep0": {"macvlan", "lower_br5"},
		"loop0": {"bridge", "brif/loop1"}, "loop1": {"vlan", "lower_loop0"},
	}
	root, kinds := t.TempDir(), map[string]string{}
	for n, l := range links {
		kinds[n] = l[0]
		dir := filepath.Join(root, "sys/class/net", n)
		_ = os.MkdirAll(dir, 0o755)
		for _, f := range l[1:] {
			_ = os.MkdirAll(filepath.Join(dir, f), 0o755)
		}
	}
	for n, want := range map[string]string{
		"eth0": "device", "vlan5": "vlan", "mac0": "macvlan", "bond0": "bond", "br0": "bridge", "br1": "bridge", "veth1": "veth",
		"tap0": "tuntap", "vx0": "vxlan", "gre0": "gretap", "odd0": "unknown", "vlan6": "tuntap", "mac1": "tuntap", "bond1": "vxlan", "br2": "vxlan", "br3": "tuntap", "br4": "tuntap", "br5": "tuntap", "deep0": "tuntap",
		"mac2": "unknown", "docker0": "unknown", "nobody": "unknown",
	} {
		if got := linkKind(root, n, kinds); got != want {
			t.Errorf("%s: %s, want %s", n, got, want)
		}
	}
	linkKind(root, "loop0", kinds) // (ends)
	// one below that nobody lists (another network namespace)
	_ = os.MkdirAll(filepath.Join(root, "sys/class/net/eth9/lower_gone"), 0o755)
	kinds["eth9"] = "vlan"
	if got := linkKind(root, "eth9", kinds); got != "unknown" {
		t.Error(got)
	}
}
