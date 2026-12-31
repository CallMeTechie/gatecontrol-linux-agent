package main

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/vishvananda/netlink"

	"github.com/CallMeTechie/gatecontrol-linux-agent/internal/setup"
)

// interfaces of this computer, as far as setup.LANAddress needs to know them.
func interfaces() ([]setup.Interface, error) {
	// where the way to the internet really leads, with every table and rule there is: a VPN often leaves the default route alone and
	// puts two halves before it, so one address of each half is asked for
	way := map[int]bool{}
	for _, a := range []string{"9.9.9.9", "193.0.14.129"} {
		routes, err := netlink.RouteGet(net.ParseIP(a))
		if err != nil || len(routes) == 0 {
			return nil, setup.ErrNoLAN
		}
		for _, r := range routes {
			way[r.LinkIndex] = true
		}
	}
	links, err := netlink.LinkList()
	if err != nil {
		return nil, err
	}
	kinds := map[string]string{}
	for _, l := range links {
		kinds[l.Attrs().Name] = l.Type()
	}
	var out []setup.Interface
	for _, l := range links {
		at := l.Attrs()
		if at.Flags&net.FlagUp == 0 {
			continue
		}
		x := setup.Interface{Name: at.Name, WayOut: way[at.Index], Kind: linkKind("/", at.Name, kinds), Ethernet: at.EncapType == "ether",
			Broadcast: at.Flags&net.FlagBroadcast != 0, PointToPoint: at.Flags&net.FlagPointToPoint != 0}
		addrs, err := netlink.AddrList(l, netlink.FAMILY_V4)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", at.Name, err)
		}
		for _, a := range addrs {
			ones, _ := a.Mask.Size()
			if ip, ok := netip.AddrFromSlice(a.IP.To4()); ok {
				x.Prefix = append(x.Prefix, netip.PrefixFrom(ip, ones))
			}
		}
		out = append(out, x)
	}
	return out, nil
}

// stacked: kinds that stand on other interfaces
var stacked = []string{"bridge", "bond", "team", "vlan", "macvlan", "ipvlan"}

// linkKind: what the kernel calls it (bridge, vlan, wireguard, …), and more exactly where that says too little: "device" only for real
// hardware, and for one that stands on others (a bridge on its ports, a VLAN on its card) the first of them, down to the bottom, that
// does not belong to a home network. What cannot be seen is "unknown".
func linkKind(root, name string, kinds map[string]string) string {
	return linkKindIn(root, name, kinds, map[string]bool{})
}

func linkKindIn(root, name string, kinds map[string]string, seen map[string]bool) string {
	dir := filepath.Join(root, "sys/class/net", name)
	there := func(f string) bool { _, err := os.Stat(filepath.Join(dir, f)); return err == nil }
	kind := kinds[name]
	switch {
	case there("tun_flags"):
		return "tuntap"
	case kind == "", kind == "device" && !there("device"):
		return "unknown"
	}
	seen[name] = true
	var below []string
	list, err := os.ReadDir(dir)
	if err != nil {
		return "unknown"
	}
	for _, f := range list {
		if n, ok := strings.CutPrefix(f.Name(), "lower_"); ok {
			below = append(below, n)
		}
	}
	if ports, err := os.ReadDir(filepath.Join(dir, "brif")); err == nil {
		for _, f := range ports {
			below = append(below, f.Name())
		}
	}
	if len(below) == 0 && slices.Contains(stacked, kind) {
		return "unknown"
	}
	for _, n := range below {
		if seen[n] {
			continue
		}
		if k := linkKindIn(root, n, kinds, seen); !setup.HomeKind(k) {
			return k
		}
	}
	return kind
}
