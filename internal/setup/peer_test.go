package setup

import (
	"net"
	"net/netip"
	"os"
	"testing"
)

func TestPeerUID(t *testing.T) {
	for _, network := range []string{"tcp4", "tcp"} {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		c, err := net.Dial(network, l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		s, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		client, server := netip.MustParseAddrPort(s.RemoteAddr().String()), netip.MustParseAddrPort(s.LocalAddr().String())
		if uid, ok := peerUID(client, server, ""); !ok || uid != os.Getuid() {
			t.Fatalf("%d %v", uid, ok)
		}
		if _, ok := peerUID(netip.AddrPortFrom(client.Addr(), client.Port()^1), server, ""); ok {
			t.Fatal("a connection that does not exist")
		}
		_ = c.Close()
		_ = s.Close()
		_ = l.Close()
	}
}
