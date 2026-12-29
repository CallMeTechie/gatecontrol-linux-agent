// Command bootmock is the other side of test/boot/run.sh: a WireGuard hub in the kernel of this machine and the few
// addresses of GateControl the agent talks to over HTTPS. Example data only; needs root.
//
//	bootmock <listen :port> <wg port> <cert.pem> <key.pem>
//
// GET /vpn answers what the agent reported about its tunnel last: "connected", or the problem.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/vishvananda/netlink"
	"golang.zx2c4.com/wireguard/wgctrl"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

const iface = "gc-boothub"

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func hub(port int) (hubKey, client wgtypes.Key) {
	hubKey, err := wgtypes.GeneratePrivateKey()
	must(err)
	client, err = wgtypes.GeneratePrivateKey()
	must(err)
	attrs := netlink.NewLinkAttrs()
	attrs.Name = iface
	link := &netlink.GenericLink{LinkAttrs: attrs, LinkType: "wireguard"}
	must(netlink.LinkAdd(link))
	c, err := wgctrl.New()
	must(err)
	must(c.ConfigureDevice(iface, wgtypes.Config{PrivateKey: &hubKey, ListenPort: &port, Peers: []wgtypes.PeerConfig{{PublicKey: client.PublicKey(),
		AllowedIPs: []net.IPNet{{IP: net.IPv4(10, 98, 0, 41), Mask: net.CIDRMask(32, 32)}}}}}))
	a, err := netlink.ParseAddr("10.98.0.1/24")
	must(err)
	must(netlink.AddrAdd(link, a))
	must(netlink.LinkSetUp(link))
	return hubKey, client
}

func main() {
	port, err := strconv.Atoi(os.Args[2])
	must(err)
	hubKey, client := hub(port)
	conf := fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = 10.98.0.41/32\n\n[Peer]\nPublicKey = %s\nEndpoint = vpn.example.test:%d\nAllowedIPs = 0.0.0.0/0\nPersistentKeepalive = 5\n",
		client, hubKey.PublicKey(), port)
	var mu sync.Mutex
	last := "nothing"
	answer := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	report := func(r *http.Request) {
		var b struct {
			VPN struct {
				Connected bool   `json:"connected"`
				Problem   string `json:"problem"`
			} `json:"vpn"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		defer mu.Unlock()
		// only words of this file, never what came in
		last = "unknown"
		switch b.VPN.Problem {
		case "dns":
			last = "dns"
		case "interface":
			last = "interface"
		case "connecting":
			last = "connecting"
		case "no_handshake":
			last = "no_handshake"
		}
		if b.VPN.Connected {
			last = "connected"
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /vpn", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = fmt.Fprintln(w, last)
	})
	mux.HandleFunc("POST /api/v1/client/enroll", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"ok": true, "token": "gc_example", "peerId": 1, "peerName": "appserver", "config": conf, "hash": "1", "scopes": []string{"client"},
			"vpn": map[string]string{"subnet": "10.98.0.0/24", "gateway": "10.98.0.1"}})
	})
	const host = "/api/v1/client/plugins/gatecontrol-remote/api/host"
	mux.HandleFunc("POST "+host+"/register", func(w http.ResponseWriter, r *http.Request) {
		report(r)
		answer(w, map[string]any{"ok": true, "host": map[string]any{"deviceId": 100001, "platform": "linux", "shareMode": "code", "allowOpen": true, "state": "ready"}})
	})
	mux.HandleFunc("POST "+host+"/state", func(w http.ResponseWriter, r *http.Request) {
		report(r)
		answer(w, map[string]any{"ok": true, "shareMode": "code", "allowOpen": true, "pending": []string{}})
	})
	srv := &http.Server{Addr: os.Args[1], Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	fmt.Println("ready")
	must(srv.ListenAndServeTLS(os.Args[3], os.Args[4]))
}
