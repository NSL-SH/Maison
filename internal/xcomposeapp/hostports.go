package xcomposeapp

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// HostPort is one host port an app asks Maison to pick for it (`host-ports`).
//
// It is for a protocol an HTTP proxy cannot carry — BitTorrent, a libp2p swarm,
// WireGuard, a game server — where the app needs *a* port reachable on the host and
// does not care which. Maison picks a free one at random, writes it into the app's
// .env under the declared key, and keeps it: the compose publishes it
// (`"${BT_PORT}:${BT_PORT}"`) and the app announces it to its peers. See
// docs/x-compose-app.md, "Host ports".
type HostPort struct {
	// Protocol is what the port carries: tcp, udp or tcp+udp. It says which of the
	// host's sockets compete with it, which `ports:` entries Maison writes when
	// Service is set, and is what the Ports page shows.
	Protocol string `yaml:"protocol,omitempty"`
	// Label names the port for the operator ("BitTorrent"). Optional.
	Label Localized `yaml:"label,omitempty"`
	// Service is the compose service Maison publishes the port on itself — one
	// `"${KEY}:${KEY}/<proto>"` entry per protocol, in the override. Empty: the
	// listing's own `ports:` publish it.
	Service string `yaml:"service,omitempty"`
	// Optional is for an app that works without the port and better with it (a
	// BitTorrent client that can still dial out): Maison picks and publishes it only
	// on a box with the public-ip capability, and on any other box leaves the key
	// unset and publishes nothing. Requires Service, since a compose cannot leave out
	// a `ports:` entry whose variable is empty.
	Optional bool `yaml:"optional,omitempty"`
}

// Active reports whether the port is picked and published on a box whose public-ip
// capability is publicIP (requirements' yes / no / unknown). A required port always
// is; an optional one only where the box is known to be reachable — unknown
// publishes nothing, and the owner's "yes" override in Settings › App stores is
// how a home server with a forwarded port says otherwise.
func (h HostPort) Active(publicIP string) bool {
	return !h.Optional || publicIP == "yes"
}

// Host-port protocols.
const (
	ProtoTCP    = "tcp"
	ProtoUDP    = "udp"
	ProtoTCPUDP = "tcp+udp"
)

// TCP and UDP report which transports the port is declared for.
func (h HostPort) TCP() bool { return h.Protocol != ProtoUDP }
func (h HostPort) UDP() bool { return h.Protocol != ProtoTCP }

// hostPortKey is a variable name the app's compose can reference. APP_ is Maison's
// own namespace (.env.app, the routing variables) and is refused: a host port
// written over APP_PORT_<route> would move the app's web address.
var hostPortKey = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// HostPortKeys returns the declared keys in a stable order.
func (a *App) HostPortKeys() []string {
	keys := make([]string, 0, len(a.HostPorts))
	for k := range a.HostPorts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// checkHostPorts normalises `host-ports` to its long form, dropping each entry it
// cannot read with one problem apiece — the rest of the block still loads, as for
// every other field Parse checks. ext itself is never modified.
//
//	host-ports:
//	  BT_PORT: tcp+udp                                   # short form: the protocol
//	  DHT_PORT: { protocol: udp, label: { en_us: DHT } } # long form
//	  GAME_PORT: {}                                      # tcp
func checkHostPorts(ext map[string]any) (map[string]any, []string) {
	v, ok := ext["host-ports"]
	if !ok || v == nil {
		return ext, nil
	}
	out := make(map[string]any, len(ext))
	for k, e := range ext {
		out[k] = e
	}
	m, ok := v.(map[string]any)
	if !ok {
		delete(out, "host-ports")
		return out, []string{"host-ports: must be a mapping of variable name to protocol, e.g. host-ports: { BT_PORT: tcp+udp }"}
	}
	var problems []string
	clean := make(map[string]any, len(m))
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !hostPortKey.MatchString(key) {
			problems = append(problems, fmt.Sprintf("host-ports.%s: not a variable name (upper case letters, digits and _)", key))
			continue
		}
		if strings.HasPrefix(key, "APP_") {
			problems = append(problems, fmt.Sprintf("host-ports.%s: APP_ variables are Maison's own; choose another name", key))
			continue
		}
		entry := map[string]any{}
		switch e := m[key].(type) {
		case nil:
		case string:
			entry["protocol"] = e
		case map[string]any:
			if p, ok := e["protocol"]; ok && p != nil {
				s, ok := p.(string)
				if !ok {
					problems = append(problems, fmt.Sprintf("host-ports.%s.protocol: must be tcp, udp or tcp+udp", key))
					continue
				}
				entry["protocol"] = s
			}
			if l, ok := e["label"]; ok && l != nil {
				if !validLocalized(l) {
					problems = append(problems, localizedProblem("host-ports."+key+".label"))
				} else {
					entry["label"] = l
				}
			}
			if s, ok := e["service"]; ok && s != nil {
				name, ok := s.(string)
				if !ok || strings.TrimSpace(name) == "" {
					problems = append(problems, fmt.Sprintf("host-ports.%s.service: must be the name of a service in the compose", key))
					continue
				}
				entry["service"] = strings.TrimSpace(name)
			}
			if o, ok := e["optional"]; ok && o != nil {
				b, ok := o.(bool)
				if !ok {
					problems = append(problems, fmt.Sprintf("host-ports.%s.optional: must be true or false", key))
					continue
				}
				entry["optional"] = b
			}
			// An optional port must be published by Maison: a listing's own
			// `"${BT_PORT}:${BT_PORT}"` is invalid compose when the key is unset, so the
			// listing cannot be the one to leave it out.
			if entry["optional"] == true && entry["service"] == nil {
				problems = append(problems, fmt.Sprintf("host-ports.%s: optional needs service — Maison publishes an optional port itself, on that service", key))
				continue
			}
		default:
			problems = append(problems, fmt.Sprintf("host-ports.%s: must be a protocol (tcp, udp, tcp+udp) or a mapping", key))
			continue
		}
		p, _ := entry["protocol"].(string)
		switch p = strings.ToLower(strings.TrimSpace(p)); p {
		case "":
			p = ProtoTCP
		case ProtoTCP, ProtoUDP, ProtoTCPUDP:
		case "udp+tcp":
			p = ProtoTCPUDP
		default:
			problems = append(problems, fmt.Sprintf("host-ports.%s: unknown protocol %q (tcp, udp or tcp+udp)", key, p))
			continue
		}
		entry["protocol"] = p
		clean[key] = entry
	}
	if len(clean) == 0 {
		delete(out, "host-ports")
	} else {
		out["host-ports"] = clean
	}
	return out, problems
}
