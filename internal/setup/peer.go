package setup

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// peerUID: which account holds the other end of a connection on 127.0.0.1 (the kernel's table of TCP connections)?
func peerUID(client, server netip.AddrPort, root string) (int, bool) {
	mapped := func(a netip.AddrPort) netip.AddrPort {
		return netip.AddrPortFrom(netip.AddrFrom16(a.Addr().As16()), a.Port())
	}
	if uid, ok := findSocket(root+"/proc/net/tcp", procAddr(client), procAddr(server)); ok {
		return uid, true
	}
	return findSocket(root+"/proc/net/tcp6", procAddr(mapped(client)), procAddr(mapped(server)))
}

// procAddr writes an address as /proc/net/tcp does: words of 32 bits in the order of the processor.
func procAddr(a netip.AddrPort) string {
	b := a.Addr().AsSlice()
	for i := 0; i+4 <= len(b); i += 4 {
		binary.BigEndian.PutUint32(b[i:], binary.NativeEndian.Uint32(b[i:]))
	}
	return strings.ToUpper(hex.EncodeToString(b)) + fmt.Sprintf(":%04X", a.Port())
}

func findSocket(file, local, remote string) (int, bool) {
	f, err := os.Open(file) // #nosec G304 -- /proc/net/tcp
	if err != nil {
		return 0, false
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		// sl local remote state queues timer retransmits uid …; 01 is an established connection
		w := strings.Fields(sc.Text())
		if len(w) > 7 && w[1] == local && w[2] == remote && w[3] == "01" {
			uid, err := strconv.Atoi(w[7])
			return uid, err == nil
		}
	}
	return 0, false
}
