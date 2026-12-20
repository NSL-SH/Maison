package stackup

import (
	"crypto/rand"
	"fmt"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/yundera/maison/internal/composefile"
	"github.com/yundera/maison/internal/config"
	"github.com/yundera/maison/internal/envinject"
	"github.com/yundera/maison/internal/incident"
	"github.com/yundera/maison/internal/routes"
	"github.com/yundera/maison/internal/routing"
	"github.com/yundera/maison/internal/xcomposeapp"
)

// hostPortsMu serialises allocation across apps: two installs running at once
// must not both see a port free and both take it. The .env write happens under it,
// so the next app's scan already sees the port as kept.
var hostPortsMu sync.Mutex

// EnsureHostPorts gives each declared host port (x-compose-app `host-ports`) a
// value in the app's .env, and returns the keys it (re)assigned.
//
// The contract is the one secrets have, for the same reason: a port is part of how
// the app is reached — its peers learnt it, a router forwards it — so it is picked
// once and then kept. A value already in the .env is kept, including one the
// operator typed in, which is how a port is pinned. It is replaced only when it
// cannot work: not a port number, held by another app, or in avoid (compose just
// failed to bind it).
//
// A new port is drawn at random from the box's port range (Settings › Routing,
// shared with the ports renderer) among those no app holds and no host socket
// listens on. Random rather than first-free: an uninstalled app's port is not
// handed to the next app straight away, where its old peers would still knock.
func EnsureHostPorts(cfg config.Config, project, dir string, ports map[string]xcomposeapp.HostPort, avoid map[int]bool) ([]string, error) {
	if len(ports) == 0 {
		return nil, nil
	}
	hostPortsMu.Lock()
	defer hostPortsMu.Unlock()

	have := envinject.EnvFileVars(readEnvFile(dir))
	// Not free for a new port: what Docker publishes and the host listens on
	// (cfg.PortsInUse), what every other app keeps in its .env, this app's own web
	// routes, and this call's avoid.
	taken := takenPorts(cfg, project, avoid)
	for k, v := range have {
		if strings.HasPrefix(k, "APP_PORT_") {
			if n, err := strconv.Atoi(v); err == nil {
				taken[n] = true
			}
		}
	}
	// Held by another app: even a kept value yields to that, or two apps would
	// publish one port and the second would never start.
	held := otherAppsHostPorts(cfg, project)
	for p := range otherAppsRoutePorts(cfg, project) {
		held[p] = true
	}

	lo, hi := routing.DefaultPortLow, routing.DefaultPortHigh
	if cfg.Routing != nil {
		if r := cfg.Routing().PortRange; r[0] > 0 && r[1] >= r[0] {
			lo, hi = r[0], r[1]
		}
	}

	pub := publicIP(cfg)
	out := map[string]string{}
	var moved []string
	for _, key := range sortedHostPortKeys(ports) {
		if !ports[key].Active(pub) {
			// An optional port on a box nobody can dial in to: nothing is picked and
			// nothing published. A value already in the .env stays, so the app gets
			// the same port back if the box becomes reachable.
			continue
		}
		kept, err := strconv.Atoi(have[key])
		if err == nil && kept > 0 && kept <= 65535 && !avoid[kept] && !held[kept] {
			taken[kept] = true
			continue
		}
		port, err := randomFreePort(lo, hi, taken)
		if err != nil {
			return moved, fmt.Errorf("host port %s: %w", key, err)
		}
		taken[port] = true
		out[key] = strconv.Itoa(port)
		if have[key] != "" {
			log.Printf("%s: host port %s moved from %s to %d", project, key, have[key], port)
			moved = append(moved, key)
		}
	}
	if len(out) == 0 {
		return moved, nil
	}
	if err := envinject.EnsureVars(filepath.Join(dir, ".env"), out); err != nil {
		return moved, fmt.Errorf("write host ports to .env: %w", err)
	}
	return moved, nil
}

// randomFreePort draws uniformly among the free ports of [lo, hi].
func randomFreePort(lo, hi int, taken map[int]bool) (int, error) {
	var free []int
	for p := lo; p <= hi; p++ {
		if !taken[p] {
			free = append(free, p)
		}
	}
	if len(free) == 0 {
		return 0, fmt.Errorf("no free port left in %d-%d (Settings › Routing › port range)", lo, hi)
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(len(free))))
	if err != nil {
		return 0, err
	}
	return free[n.Int64()], nil
}

func sortedHostPortKeys(m map[string]xcomposeapp.HostPort) []string {
	a := xcomposeapp.App{HostPorts: m}
	return a.HostPortKeys()
}

// AppHostPort is one host port an installed app was given.
type AppHostPort struct {
	App      string                `json:"app"`
	Key      string                `json:"key"`
	Port     int                   `json:"port"`
	Protocol string                `json:"protocol"`
	Label    xcomposeapp.Localized `json:"label,omitempty"`
	// Optional ports are picked and published only on a box with a public
	// address; Active says whether this box is one (always true otherwise).
	Optional bool `json:"optional,omitempty"`
	Active   bool `json:"active"`
}

// publicIP is the box's public-ip capability: yes, no or unknown.
func publicIP(cfg config.Config) string {
	if cfg.PublicIP == nil {
		return "unknown"
	}
	return cfg.PublicIP()
}

// hostPortPublishes is what Maison publishes for the app in dir itself: each
// declared host port with a service, when it is active on this box.
func hostPortPublishes(cfg config.Config, dir string) []routes.HostPortPublish {
	ports := declaredHostPorts(dir)
	pub := ""
	var out []routes.HostPortPublish
	for _, key := range sortedHostPortKeys(ports) {
		h := ports[key]
		if h.Service == "" {
			continue
		}
		if h.Optional && pub == "" {
			pub = publicIP(cfg)
		}
		if !h.Active(pub) {
			continue
		}
		out = append(out, routes.HostPortPublish{Service: h.Service, Key: key, TCP: h.TCP(), UDP: h.UDP()})
	}
	return out
}

// HostPortAllocations lists every host port the installed apps declare, with the
// value each holds in its .env (0 before its first start).
func HostPortAllocations(cfg config.Config) []AppHostPort {
	var out []AppHostPort
	pub := ""
	dirs, _ := filepath.Glob(filepath.Join(cfg.AppsDir(), "*", "docker-compose.yml"))
	for _, base := range dirs {
		dir := filepath.Dir(base)
		app := declaredHostPorts(dir)
		if len(app) == 0 {
			continue
		}
		have := envinject.EnvFileVars(readEnvFile(dir))
		for _, key := range sortedHostPortKeys(app) {
			n, _ := strconv.Atoi(have[key])
			h := app[key]
			active := true
			if h.Optional {
				if pub == "" {
					pub = publicIP(cfg)
				}
				active = h.Active(pub)
			}
			out = append(out, AppHostPort{
				App: filepath.Base(dir), Key: key, Port: n,
				Protocol: h.Protocol, Label: h.Label,
				Optional: h.Optional, Active: active,
			})
		}
	}
	return out
}

// declaredHostPorts reads an app's host-ports from its compose files.
func declaredHostPorts(dir string) map[string]xcomposeapp.HostPort {
	var fs []*composefile.File
	for _, name := range []string{"docker-compose.yml", "docker-compose.override.yml"} {
		if f, err := composefile.Load(filepath.Join(dir, name)); err == nil {
			fs = append(fs, f)
		}
	}
	if len(fs) == 0 {
		return nil
	}
	a, err := composefile.Resolve(fs...)
	if err != nil || a == nil {
		return nil
	}
	return a.HostPorts
}

// otherAppsHostPorts is every host port another app keeps for its declared keys.
func otherAppsHostPorts(cfg config.Config, project string) map[int]bool {
	out := map[int]bool{}
	for _, a := range HostPortAllocations(cfg) {
		if a.App != project && a.Port > 0 {
			out[a.Port] = true
		}
	}
	return out
}

// otherAppsRoutePorts is every APP_PORT_* another app keeps (ports renderer).
func otherAppsRoutePorts(cfg config.Config, project string) map[int]bool {
	out := map[int]bool{}
	envs, _ := filepath.Glob(filepath.Join(cfg.AppsDir(), "*", ".env"))
	for _, path := range envs {
		if filepath.Base(filepath.Dir(path)) == project {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for k, v := range envinject.EnvFileVars(raw) {
			if strings.HasPrefix(k, "APP_PORT_") {
				if n, err := strconv.Atoi(v); err == nil {
					out[n] = true
				}
			}
		}
	}
	return out
}

// hostPortValues maps each declared key to its current value in the app's .env.
func hostPortValues(dir string, ports map[string]xcomposeapp.HostPort) map[string]string {
	have := envinject.EnvFileVars(readEnvFile(dir))
	out := map[string]string{}
	for k := range ports {
		out[k] = have[k]
	}
	return out
}

// hostPortIncident tells the operator a declared host port changed under them:
// peers and any router forwarding the old port need the new one.
func hostPortIncident(project string, port int, key, now string) incident.Report {
	return incident.Report{
		ID:       "app.address.hostport:" + project,
		Kind:     incident.KindAppAddress,
		Severity: incident.Warning,
		Title:    project + " moved off port " + strconv.Itoa(port),
		Detail: "Port " + strconv.Itoa(port) + " was already in use on this machine, so " + project +
			" now uses port " + now + " for " + key + ". A router forwarding the old port must forward the new one. " +
			"To choose the port yourself, set " + key + " in the app's Config › Env.",
		Args: map[string]string{"app": project},
	}
}
