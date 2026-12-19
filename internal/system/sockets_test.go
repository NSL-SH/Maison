package system

import (
	"net"
	"strings"
	"testing"
)

func TestParseSocketsTCP(t *testing.T) {
	in := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1001 1 0000000000000000 100 0 0 10 0
   1: 0100007F:0CEA 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1002 1 0000000000000000 100 0 0 10 0
   2: 0A00020F:0016 0A000201:D2F0 01 00000000:00000000 02:000A7B2C 00000000     0        0 1003 4 0000000000000000 20 4 30 10 -1
`
	got := parseSockets(strings.NewReader(in), "tcp")
	if len(got) != 2 {
		t.Fatalf("got %+v, want the two LISTEN sockets", got)
	}
	if got[0].Addr != "0.0.0.0" || got[0].Port != 22 || got[0].Inode != 1001 || !got[0].Wildcard() {
		t.Errorf("first = %+v", got[0])
	}
	if got[1].Addr != "127.0.0.1" || got[1].Port != 3306 {
		t.Errorf("second = %+v", got[1])
	}
}

func TestParseSocketsUDPAndV6(t *testing.T) {
	in := `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode ref pointer drops
  10: 00000000000000000000000000000000:1AE1 00000000000000000000000000000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 2001 2 0000000000000000 0
  11: 0000000000000000FFFF00000100007F:0035 00000000000000000000000000000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 2002 2 0000000000000000 0
  12: 00000000000000000000000000000000:A000 0000000000000000FFFF00000101A8C0:0035 01 00000000:00000000 00:00000000 00000000     0        0 2003 2 0000000000000000 0
`
	got := parseSockets(strings.NewReader(in), "udp")
	if len(got) != 2 {
		t.Fatalf("got %+v, want two bound unconnected sockets", got)
	}
	if got[0].Addr != "::" || got[0].Port != 6881 || !got[0].Wildcard() {
		t.Errorf("first = %+v", got[0])
	}
	if got[1].Addr != "127.0.0.1" || got[1].Port != 53 {
		t.Errorf("mapped v4 = %+v", got[1])
	}
}

func TestIfaceForPicksMostSpecificRoute(t *testing.T) {
	in := `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
eth0	00000000	0102A8C0	0003	0	0	0	00000000	0	0	0
eth0	0002A8C0	00000000	0001	0	0	0	00FFFFFF	0	0	0
docker0	000011AC	00000000	0001	0	0	0	0000FFFF	0	0	0
wg0	0100000A	00000000	0005	0	0	0	FFFFFFFF	0	0	0
`
	routes := parseRoutes(strings.NewReader(in))
	for addr, want := range map[string]string{"192.168.2.10": "eth0", "172.17.0.1": "docker0", "10.0.0.1": "wg0",
		// Configured noprefixroute (Contabo): only the default route contains it.
		"77.216.215.22": "eth0"} {
		if got := ifaceFor(routes, net.ParseIP(addr)); got != want {
			t.Errorf("%s → %q, want %q", addr, got, want)
		}
	}
}
