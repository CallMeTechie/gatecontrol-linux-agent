package main

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"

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
	var out []setup.Interface
	for _, l := range links {
		at := l.Attrs()
		if at.Flags&net.FlagUp == 0 {
			continue
		}
		x := setup.Interface{Name: at.Name, WayOut: way[at.Index], Kind: linkKind("/", l), Ethernet: at.EncapType == "ether",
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

// linkKind: what the kernel calls it (bridge, vlan, wireguard, …), and more exactly where that says too little: "device" only for real
// hardware, "tuntap" also for a bridge that has nothing but such.
func linkKind(root string, l netlink.Link) string {
	dir := filepath.Join(root, "sys/class/net", l.Attrs().Name)
	there := func(p ...string) bool {
		_, err := os.Stat(filepath.Join(append([]string{root, "sys/class/net"}, p...)...))
		return err == nil
	}
	name, kind := l.Attrs().Name, l.Type()
	switch {
	case there(name, "tun_flags"):
		return "tuntap"
	case kind == "device" && !there(name, "device"):
		return "unknown"
	case kind == "bridge":
		ports, err := os.ReadDir(filepath.Join(dir, "brif"))
		if err != nil {
			return "unknown"
		}
		for _, p := range ports {
			if !there(p.Name(), "tun_flags") {
				return kind
			}
		}
		return "tuntap"
	}
	return kind
}
