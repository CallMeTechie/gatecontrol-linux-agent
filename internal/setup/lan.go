package setup

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// LANPort of the page in the home network.
const LANPort = 8765

// Why the page may not open in the network.
var (
	ErrVPN    = errors.New("vpn")         // the way to the internet is a VPN, or may be one
	ErrNoLAN  = errors.New("no_lan")      // no private address on the way to the internet
	ErrPublic = errors.New("public")      // an address the whole internet reaches
	ErrCloud  = errors.New("cloud")       // a rented server
	ErrPort   = errors.New("port_in_use") // something else has the port
)

// Interface of this computer.
type Interface struct {
	Name   string
	WayOut bool // the way to the internet leads through it
	Prefix []netip.Prefix
	// what it is
	Kind         string // device (hardware), bridge, veth, …
	Ethernet     bool
	Broadcast    bool
	PointToPoint bool
}

// kinds a home network has. Everything else may be the network of somebody else's VPN: a tunnel, also one that looks like Ethernet (tap,
// gretap, vxlan), or something nobody knows here.
var homeKinds = []string{"device", "bridge", "bond", "team", "vlan", "macvlan", "ipvlan", "veth"}

func (i Interface) home() bool {
	return i.Ethernet && i.Broadcast && !i.PointToPoint && HomeKind(i.Kind)
}

// HomeKind of an interface: one a home network has.
func HomeKind(kind string) bool { return slices.Contains(homeKinds, kind) }

var private4 = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16")}

// addresses nobody outside reaches, though they are not of a home network: a provider's or another VPN's (100.64/10), link-local, …
var other4 = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("224.0.0.0/3")}

func in4(a netip.Addr, l []netip.Prefix) bool {
	for _, p := range l {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// LANAddress: the one address the page may listen on, with its network: the private IPv4 address of the interface that leads to the
// internet. Never when any interface has a public IPv4 address, never on a rented server. (A public IPv6 address is normal at home;
// the page never listens there.)
func LANAddress(list []Interface, root string) (netip.Prefix, error) {
	var found netip.Prefix
	ways, foreign := 0, false
	for _, i := range list {
		if i.WayOut {
			ways++
			foreign = foreign || !i.home()
		}
		for _, p := range i.Prefix {
			a := p.Addr()
			switch {
			case !a.Is4():
			case in4(a, private4):
				if i.WayOut && !found.IsValid() && p.Bits() <= 30 {
					found = p
				}
			case !in4(a, other4):
				return netip.Prefix{}, ErrPublic
			}
		}
	}
	switch {
	case foreign, ways > 1:
		return netip.Prefix{}, ErrVPN
	case !found.IsValid():
		return netip.Prefix{}, ErrNoLAN
	}
	if cloud(root) {
		return netip.Prefix{}, ErrCloud
	}
	return found, nil
}

// what the makers of rented computers write into them
var clouds = []string{"amazon", "ec2", "google", "digitalocean", "hetzner", "vultr", "linode", "akamai", "scaleway", "openstack", "alibaba", "tencent", "oraclecloud",
	"exoscale", "upcloud", "netcup", "ovh", "ionos", "contabo", "cloudsigma", "hcloud", "7783-7084-3265-9085-8269-3286-77"} // (the last: Azure)

func cloud(root string) bool {
	for _, f := range []string{"sys_vendor", "product_name", "product_family", "board_vendor", "bios_vendor", "bios_version", "chassis_asset_tag", "chassis_vendor"} {
		b, err := os.ReadFile(filepath.Join(root, "sys/class/dmi/id", f)) // #nosec G304 -- fixed names
		if err != nil {
			continue
		}
		s := strings.ToLower(string(b))
		// (a Chromebook is a computer of Google at home)
		if strings.Contains(s, "google") && !strings.Contains(s, "google compute engine") {
			s = strings.ReplaceAll(s, "google", "")
		}
		for _, c := range clouds {
			if strings.Contains(s, c) {
				return true
			}
		}
	}
	return false
}
