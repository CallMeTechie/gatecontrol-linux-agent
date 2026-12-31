// Command bootmock is the other side of test/boot/run.sh and test/setup/run.sh: a WireGuard hub in the kernel of this machine and the few
// addresses of GateControl the agent talks to over HTTPS. Example data only; needs root.
//
//	bootmock <listen :port> <wg port> <cert.pem> <key.pem>
//
// GET /vpn answers what the agent reported about its tunnel last: "connected", or the problem. The code 9999-9999-9999-9999 is
// refused, 8888-8888-8888-8888 takes four seconds, every other one works. A code to confirm is confirmed when it was asked for the third
// time, declined for a computer named "nein", never for "wartet"; "langsam": it does not answer in time, "steuer": an answer that wants
// to play with the terminal. BOOTMOCK_OLD=1: a GateControl that does not know that; 302: one that sends strangers to its sign-in. BOOTMOCK_NO_WG=1: no hub, where the kernel has no WireGuard.
package main

import (
	"crypto/rand"
	"encoding/base64"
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

// exampleKey: a public key of nobody.
func exampleKey() string {
	b := append([]byte{0, 0, 0, 11}, "ssh-ed25519"...)
	b = append(b, 0, 0, 0, 32)
	r := make([]byte, 32)
	_, err := rand.Read(r)
	must(err)
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(append(b, r...))
}

func main() {
	port, err := strconv.Atoi(os.Args[2])
	must(err)
	var hubKey, client wgtypes.Key
	if os.Getenv("BOOTMOCK_NO_WG") == "" {
		hubKey, client = hub(port)
	} else {
		hubKey, err = wgtypes.GeneratePrivateKey()
		must(err)
		client, err = wgtypes.GeneratePrivateKey()
		must(err)
	}
	sshKey := exampleKey()
	conf := fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = 10.98.0.41/32\n\n[Peer]\nPublicKey = %s\nEndpoint = vpn.example.test:%d\nAllowedIPs = 0.0.0.0/0\nPersistentKeepalive = 5\n",
		client, hubKey.PublicKey(), port)
	var mu sync.Mutex
	last := "nothing"
	answer := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	// → the ssh part of the answer, when an account is shared
	report := func(r *http.Request) any {
		var b struct {
			SSH struct {
				Offered bool   `json:"offered"`
				User    string `json:"user"`
			} `json:"ssh"`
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
		for _, u := range []string{"kim", "gcwartung"} {
			if b.SSH.Offered && b.SSH.User == u {
				return map[string]any{"offered": true, "user": u, "publicKey": sshKey, "from": "10.98.0.1", "keys": []string{sshKey}, "keyMode": "core"}
			}
		}
		return nil
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /vpn", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = fmt.Fprintln(w, last)
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { answer(w, map[string]any{"ok": true}) })
	mux.HandleFunc("POST /api/v1/client/enroll", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Code string `json:"code"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		if b.Code == "9999-9999-9999-9999" {
			w.WriteHeader(http.StatusBadRequest)
			answer(w, map[string]any{"ok": false, "error": "invalid_or_expired"})
			return
		}
		if b.Code == "8888-8888-8888-8888" {
			time.Sleep(4 * time.Second)
		}
		answer(w, map[string]any{"ok": true, "token": "gc_example", "peerId": 1, "peerName": "appserver", "config": conf, "hash": "1", "scopes": []string{"client"},
			"vpn": map[string]string{"subnet": "10.98.0.0/24", "gateway": "10.98.0.1"}})
	})
	type pairOrder struct {
		Name    string `json:"name"`
		Account string `json:"account"`
		Tmux    bool   `json:"tmux"`
		Desktop bool   `json:"desktop"`
	}
	var asks int
	var asked pairOrder
	mux.HandleFunc("POST /api/v1/client/linux-pair/start", func(w http.ResponseWriter, r *http.Request) {
		if os.Getenv("BOOTMOCK_OLD") == "302" {
			w.Header().Set("Location", "/login")
			w.WriteHeader(http.StatusFound)
			return
		}
		if os.Getenv("BOOTMOCK_OLD") != "" {
			w.WriteHeader(http.StatusUnauthorized)
			answer(w, map[string]any{"ok": false, "error": "Unauthorized"})
			return
		}
		var o pairOrder
		_ = json.NewDecoder(r.Body).Decode(&o)
		switch o.Name {
		case "langsam":
			time.Sleep(25 * time.Second)
			return
		case "steuer":
			w.WriteHeader(http.StatusInternalServerError)
			answer(w, map[string]any{"ok": false, "code": "\x1b[31mX", "error": "\x1b]0;TITEL\a\x1b[2J\x1b[H\u009b31m\u202eFertig, der Rechner ist verbunden.\n==> gefaelscht"})
			return
		}
		mu.Lock()
		defer mu.Unlock()
		asks, asked = 0, o
		w.WriteHeader(http.StatusCreated)
		answer(w, map[string]any{"ok": true, "pairingId": "id", "pollSecret": "geheim", "code": "K7QM-4RXD", "interval": 2, "link": "https://gate.example.test/login?returnTo=%2Frechner-verbinden"})
	})
	mux.HandleFunc("POST /api/v1/client/linux-pair/poll", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		asks++
		switch {
		case asked.Name == "nein":
			answer(w, map[string]any{"ok": true, "status": "declined"})
		case asks < 3, asked.Name == "wartet":
			answer(w, map[string]any{"ok": true, "status": "pending", "interval": 2})
		default:
			answer(w, map[string]any{"ok": true, "status": "approved", "code": "1111-1111-1111-1111", "order": asked})
		}
	})
	const host = "/api/v1/client/plugins/gatecontrol-remote/api/host"
	mux.HandleFunc("POST "+host+"/register", func(w http.ResponseWriter, r *http.Request) {
		answer(w, map[string]any{"ok": true, "host": map[string]any{"deviceId": 100001, "platform": "linux", "shareMode": "code", "allowOpen": true, "state": "ready", "ssh": report(r)}})
	})
	mux.HandleFunc("POST "+host+"/state", func(w http.ResponseWriter, r *http.Request) {
		answer(w, map[string]any{"ok": true, "shareMode": "code", "allowOpen": true, "pending": []string{}, "ssh": report(r)})
	})
	srv := &http.Server{Addr: os.Args[1], Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	fmt.Println("ready")
	must(srv.ListenAndServeTLS(os.Args[3], os.Args[4]))
}
