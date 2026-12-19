package server

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/yundera/maison/internal/dockerx"
	"github.com/yundera/maison/internal/routing"
	"github.com/yundera/maison/internal/stackup"
	"github.com/yundera/maison/internal/system"
)

// Settings › Ports: every port the host listens on, per network, with what holds
// it — an app (Docker publishes it), a process on the host, or nothing Maison can
// name — and the host ports Maison picked for apps (x-compose-app `host-ports`).
// Read-only: the page explains, the app's own Config changes.

// portEntry is one listening port as the page shows it.
type portEntry struct {
	Proto string `json:"proto"`
	Addr  string `json:"addr"`
	Port  int    `json:"port"`
	// Process is the host process holding the socket, when the host lets Maison
	// read it (see system.SocketOwners).
	Process string `json:"process,omitempty"`
	// App, Service and Container name the container Docker publishes the port for.
	App       string `json:"app,omitempty"`
	Service   string `json:"service,omitempty"`
	Container string `json:"container,omitempty"`
	// Private is the container port it forwards to.
	Private int `json:"private,omitempty"`
	// HostPortKey is set when the port is one Maison picked for App.
	HostPortKey string `json:"host_port_key,omitempty"`
	// Docker is set when the port comes only from Docker's list: published through
	// the firewall with no proxy process, or the host's sockets are not readable.
	Docker bool `json:"docker,omitempty"`
}

type portsReport struct {
	// HostProc is false when the host's /proc is not mounted: only what Docker
	// publishes is listed then.
	HostProc    bool                   `json:"host_proc"`
	Interfaces  []system.HostInterface `json:"interfaces"`
	Ports       []portEntry            `json:"ports"`
	Allocations []stackup.AppHostPort  `json:"allocations"`
	Range       [2]int                 `json:"range"`
}

func (s *Server) handlePorts(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	rep := portsReport{Interfaces: []system.HostInterface{}, Ports: []portEntry{}}
	rep.Range = [2]int{routing.DefaultPortLow, routing.DefaultPortHigh}
	if s.cfg.Routing != nil {
		if pr := s.cfg.Routing().PortRange; pr[0] > 0 {
			rep.Range = pr
		}
	}
	rep.Allocations = stackup.HostPortAllocations(s.cfg)
	if rep.Allocations == nil {
		rep.Allocations = []stackup.AppHostPort{}
	}
	keyOf := map[string]string{} // app|port → host-port key
	for _, a := range rep.Allocations {
		if a.Port > 0 {
			keyOf[a.App+"|"+strconv.Itoa(a.Port)] = a.Key
		}
	}

	var conts []dockerx.Container
	if s.dx != nil {
		conts, _ = s.dx.ListAllContainers(ctx)
	}
	// What Docker publishes, by protocol and host port. A port bound to every
	// address is keyed on the port alone; one bound to an address on that address.
	type pub struct {
		c dockerx.Container
		p dockerx.Port
	}
	published := map[string][]pub{}
	pubKey := func(proto string, port int) string { return proto + "|" + strconv.Itoa(port) }
	for _, c := range conts {
		if c.State != "running" {
			continue
		}
		for _, p := range c.Ports {
			proto := p.Proto
			if proto == "" {
				proto = "tcp"
			}
			published[pubKey(proto, int(p.Public))] = append(published[pubKey(proto, int(p.Public))], pub{c, p})
		}
	}
	attach := func(e *portEntry) bool {
		for _, pb := range published[pubKey(e.Proto, e.Port)] {
			if pb.p.IP != "" && pb.p.IP != e.Addr && !(isWildcard(pb.p.IP) && isWildcard(e.Addr)) {
				continue
			}
			e.App, e.Service, e.Container, e.Private = pb.c.Project, pb.c.Service, pb.c.Name, int(pb.p.Private)
			e.HostPortKey = keyOf[e.App+"|"+strconv.Itoa(e.Port)]
			return true
		}
		return false
	}

	seen := map[string]bool{}
	if socks, ok := system.HostSockets(); ok {
		rep.HostProc = true
		rep.Interfaces, _ = system.HostInterfaces()
		inodes := map[uint64]bool{}
		for _, sk := range socks {
			inodes[sk.Inode] = true
		}
		owners := system.SocketOwners(inodes)
		for _, sk := range socks {
			e := portEntry{Proto: sk.Proto, Addr: sk.Addr, Port: sk.Port, Process: owners[sk.Inode]}
			attach(&e)
			seen[e.Proto+"|"+e.Addr+"|"+strconv.Itoa(e.Port)] = true
			rep.Ports = append(rep.Ports, e)
		}
	}
	// What Docker publishes without a socket on the host (no userland proxy: the
	// firewall forwards it), or everything Docker publishes when the host's sockets
	// cannot be read.
	for _, list := range published {
		for _, pb := range list {
			proto := pb.p.Proto
			if proto == "" {
				proto = "tcp"
			}
			addr := pb.p.IP
			if addr == "" {
				addr = "0.0.0.0"
			}
			if seen[proto+"|"+addr+"|"+strconv.Itoa(int(pb.p.Public))] {
				continue
			}
			seen[proto+"|"+addr+"|"+strconv.Itoa(int(pb.p.Public))] = true
			rep.Ports = append(rep.Ports, portEntry{
				Proto: proto, Addr: addr, Port: int(pb.p.Public), Docker: true,
				App: pb.c.Project, Service: pb.c.Service, Container: pb.c.Name, Private: int(pb.p.Private),
				HostPortKey: keyOf[pb.c.Project+"|"+strconv.Itoa(int(pb.p.Public))],
			})
		}
	}
	sort.SliceStable(rep.Ports, func(i, j int) bool {
		a, b := rep.Ports[i], rep.Ports[j]
		if a.Port != b.Port {
			return a.Port < b.Port
		}
		if a.Proto != b.Proto {
			return a.Proto < b.Proto
		}
		return a.Addr < b.Addr
	})
	writeJSON(w, http.StatusOK, rep)
}

func isWildcard(addr string) bool { return addr == "" || addr == "0.0.0.0" || addr == "::" }

// hostSocketPorts is every port a host socket listens on, minus the ones Docker
// publishes for exclude's own containers: a running app's proxy holds its own
// published port, and that must not read as taken to the app's own next up.
func hostSocketPorts(conts []dockerx.Container, exclude string) map[int]bool {
	socks, ok := system.HostSockets()
	if !ok {
		return nil
	}
	own := map[int]bool{}
	for _, c := range conts {
		if c.Project == exclude {
			for _, p := range c.Ports {
				own[int(p.Public)] = true
			}
		}
	}
	out := map[int]bool{}
	for _, sk := range socks {
		if !own[sk.Port] {
			out[sk.Port] = true
		}
	}
	return out
}
