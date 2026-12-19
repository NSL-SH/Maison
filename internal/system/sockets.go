package system

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Socket is one port the HOST listens on: a TCP socket in LISTEN, or a bound,
// unconnected UDP socket.
type Socket struct {
	Proto string `json:"proto"` // tcp | udp
	// Addr is the address it is bound to, canonical: "0.0.0.0" or "::" for every
	// address of that family.
	Addr string `json:"addr"`
	Port int    `json:"port"`
	// Inode identifies the socket, to find the process holding it.
	Inode uint64 `json:"-"`
}

// Wildcard reports whether the socket is bound to every address of its family.
func (s Socket) Wildcard() bool { return s.Addr == "0.0.0.0" || s.Addr == "::" }

// HostSockets lists the host's listening sockets. ok is false without the host's
// /proc (HOST_PROC): this container's own sockets are not the host's, and reading
// them would report a box that listens on nothing.
//
// PID 1's net directory, for the reason HostAddresses gives: /proc/net resolves in
// the reader's network namespace, only an explicit PID gets the host's.
func HostSockets() ([]Socket, bool) {
	if !HasHostProc() {
		return nil, false
	}
	dir := filepath.Join(hostProc(), "1", "net")
	var out []Socket
	for _, f := range []struct{ name, proto string }{
		{"tcp", "tcp"}, {"tcp6", "tcp"}, {"udp", "udp"}, {"udp6", "udp"},
	} {
		fh, err := os.Open(filepath.Join(dir, f.name))
		if err != nil {
			continue // IPv6 disabled: no tcp6/udp6, not no answer
		}
		out = append(out, parseSockets(fh, f.proto)...)
		fh.Close()
	}
	return dedupeSockets(out), true
}

// parseSockets reads one /proc/net/{tcp,udp}{,6} table:
//
//	sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
//	 0: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 12345 …
//
// TCP keeps state 0A (LISTEN). UDP keeps 07 (CLOSE, i.e. bound and unconnected)
// with no remote port: a connected UDP socket is a client, not a listener.
func parseSockets(r io.Reader, proto string) []Socket {
	var out []Socket
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	first := true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) < 10 {
			continue
		}
		switch {
		case proto == "tcp" && f[3] != "0A":
			continue
		case proto == "udp" && f[3] != "07":
			continue
		}
		if proto == "udp" {
			if _, rport, ok := strings.Cut(f[2], ":"); !ok || rport != "0000" {
				continue
			}
		}
		addr, port, ok := parseHexAddr(f[1])
		if !ok || port == 0 {
			continue
		}
		inode, _ := strconv.ParseUint(f[9], 10, 64)
		out = append(out, Socket{Proto: proto, Addr: addr, Port: port, Inode: inode})
	}
	return out
}

// parseHexAddr decodes "0100007F:0016" (IPv4) or the 32-digit IPv6 form. The
// kernel prints each 32-bit word in host byte order — little-endian on every
// platform a PCS runs on.
func parseHexAddr(s string) (string, int, bool) {
	h, p, ok := strings.Cut(s, ":")
	if !ok {
		return "", 0, false
	}
	port, err := strconv.ParseUint(p, 16, 16)
	if err != nil {
		return "", 0, false
	}
	b, err := hex.DecodeString(h)
	if err != nil || (len(b) != 4 && len(b) != 16) {
		return "", 0, false
	}
	ip := make(net.IP, len(b))
	for i := 0; i < len(b); i += 4 {
		binary.BigEndian.PutUint32(ip[i:], binary.LittleEndian.Uint32(b[i:]))
	}
	if v4 := ip.To4(); v4 != nil && len(b) == 16 && !ip.Equal(net.IPv6zero) {
		// ::ffff:a.b.c.d, a v4 socket on a dual-stack one: name it as v4.
		return v4.String(), int(port), true
	}
	return ip.String(), int(port), true
}

// dedupeSockets drops the repeats SO_REUSEPORT produces (one line per worker
// socket) and sorts by port.
func dedupeSockets(in []Socket) []Socket {
	seen := map[string]bool{}
	out := in[:0]
	for _, s := range in {
		k := s.Proto + "|" + s.Addr + "|" + strconv.Itoa(s.Port)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Port != out[j].Port {
			return out[i].Port < out[j].Port
		}
		if out[i].Proto != out[j].Proto {
			return out[i].Proto < out[j].Proto
		}
		return out[i].Addr < out[j].Addr
	})
	return out
}

// HostInterface is one host network interface and the addresses it carries.
type HostInterface struct {
	Name  string   `json:"name"`
	Addrs []string `json:"addrs"`
	// Virtual marks Docker's bridges and veths and the loopback, which the page
	// folds away by default.
	Virtual bool `json:"virtual"`
}

// HostInterfaces lists the host's interfaces with their addresses. IPv6 names its
// interface in if_inet6. IPv4 does not in any /proc file: an address from fib_trie
// is given to the interface of the most specific route that contains it, which is
// the interface the kernel configured it on.
func HostInterfaces() ([]HostInterface, bool) {
	if !HasHostProc() {
		return nil, false
	}
	dir := filepath.Join(hostProc(), "1", "net")
	byName := map[string]*HostInterface{}
	add := func(name, addr string) {
		if name == "" {
			name = "?"
		}
		i := byName[name]
		if i == nil {
			i = &HostInterface{Name: name, Virtual: isVirtualInterface(name)}
			byName[name] = i
		}
		for _, a := range i.Addrs {
			if a == addr {
				return
			}
		}
		i.Addrs = append(i.Addrs, addr)
	}

	var routes []route4
	if f, err := os.Open(filepath.Join(dir, "route")); err == nil {
		routes = parseRoutes(f)
		f.Close()
	}
	if f, err := os.Open(filepath.Join(dir, "fib_trie")); err == nil {
		for a := range parseFibTrie(f) {
			ip := net.ParseIP(a)
			if ip.IsLoopback() {
				add("lo", a)
				continue
			}
			add(ifaceFor(routes, ip), a)
		}
		f.Close()
	}
	if f, err := os.Open(filepath.Join(dir, "if_inet6")); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fl := strings.Fields(sc.Text())
			if len(fl) < 6 || len(fl[0]) != 32 {
				continue
			}
			b, err := hex.DecodeString(fl[0])
			if err != nil {
				continue
			}
			add(fl[5], net.IP(b).String())
		}
		f.Close()
	}
	out := make([]HostInterface, 0, len(byName))
	for _, i := range byName {
		sort.Strings(i.Addrs)
		out = append(out, *i)
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Virtual != out[b].Virtual {
			return !out[a].Virtual
		}
		return out[a].Name < out[b].Name
	})
	return out, true
}

type route4 struct {
	iface      string
	dest, mask uint32
	metric     uint64
}

// parseRoutes reads /proc/net/route: Iface Destination Gateway Flags RefCnt Use
// Metric Mask …, addresses in little-endian hex. The default route (mask 0) is
// kept as the last resort: an address configured without a subnet route
// (`noprefixroute`, as on Contabo's VPSs) is on the interface the box's traffic
// leaves by.
func parseRoutes(r io.Reader) []route4 {
	var out []route4
	sc := bufio.NewScanner(r)
	first := true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) < 8 {
			continue
		}
		d, err1 := strconv.ParseUint(f[1], 16, 32)
		m, err2 := strconv.ParseUint(f[7], 16, 32)
		if err1 != nil || err2 != nil {
			continue
		}
		metric, _ := strconv.ParseUint(f[6], 10, 64)
		out = append(out, route4{iface: f[0], dest: uint32(d), mask: uint32(m), metric: metric})
	}
	return out
}

func ifaceFor(routes []route4, ip net.IP) string {
	v4 := ip.To4()
	if v4 == nil {
		return ""
	}
	a := binary.LittleEndian.Uint32(v4)
	best, bestBits, bestMetric := "", -1, uint64(0)
	for _, r := range routes {
		if a&r.mask != r.dest {
			continue
		}
		bits := 0
		for m := r.mask; m != 0; m &= m - 1 {
			bits++
		}
		if bits > bestBits || (bits == bestBits && r.metric < bestMetric) {
			best, bestBits, bestMetric = r.iface, bits, r.metric
		}
	}
	return best
}

// SocketOwners names the process holding each socket inode, where the host lets
// this container read it: /proc/<pid>/fd of another process is commonly refused
// (AppArmor's docker-default profile), so an inode may stay unnamed — the caller
// then falls back to what Docker says it publishes. Bounded in time: a box with
// thousands of processes gets the names found so far.
func SocketOwners(inodes map[uint64]bool) map[uint64]string {
	out := map[uint64]string{}
	if len(inodes) == 0 || !HasHostProc() {
		return out
	}
	root := hostProc()
	entries, err := os.ReadDir(root)
	if err != nil {
		return out
	}
	deadline := time.Now().Add(2 * time.Second)
	for _, e := range entries {
		if time.Now().After(deadline) || len(out) == len(inodes) {
			break
		}
		pid := e.Name()
		if pid == "" || pid[0] < '0' || pid[0] > '9' {
			continue
		}
		fdDir := filepath.Join(root, pid, "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		var comm string
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil || !strings.HasPrefix(link, "socket:[") {
				continue
			}
			n, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]"), 10, 64)
			if err != nil || !inodes[n] {
				continue
			}
			if _, done := out[n]; done {
				continue
			}
			if comm == "" {
				b, _ := os.ReadFile(filepath.Join(root, pid, "comm"))
				comm = strings.TrimSpace(string(b))
				if comm == "" {
					comm = "pid " + pid
				}
			}
			out[n] = comm
		}
	}
	return out
}
