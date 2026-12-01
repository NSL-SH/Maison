// Package composefile is a light reader for docker-compose.yml files — just
// enough to extract an app's metadata and service names without pulling in the
// full compose engine.
package composefile

import (
	"errors"
	"os"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/yundera/maison/internal/xcasaos"
	"github.com/yundera/maison/internal/xcomposeapp"
)

// File is a minimal view of a compose project file.
type File struct {
	Name        string             `yaml:"name,omitempty"`
	Services    map[string]Service `yaml:"services"`
	XCasaOS     map[string]any     `yaml:"x-casaos"`
	XComposeApp map[string]any     `yaml:"x-compose-app"`
}

// Service is a minimal view of one compose service.
type Service struct {
	Image string `yaml:"image,omitempty"`
	// ContainerName is the service's `container_name:`, the host name other
	// containers on its networks reach it at. Read for an OIDC client's internal
	// back-channel logout URI (internal/oidcprov).
	ContainerName string `yaml:"container_name,omitempty"`
	// Expose is the service's `expose:` list, each entry as written (`80`, `"80/tcp"`).
	Expose []string `yaml:"expose,omitempty"`
	// Ports is the service's `ports:` list, each entry as written: a short-syntax
	// string (`"51820:51820/udp"`) or a long-syntax mapping. Read by `maison lint`.
	Ports []any `yaml:"ports,omitempty"`
	// Build and PullPolicy say whether compose pulls Image at all: a service it
	// builds, or one with pull_policy build/never, never reaches a registry. Read
	// by the update's pull, which must not refuse over an image no pull can fetch.
	Build      any    `yaml:"build,omitempty"`
	PullPolicy string `yaml:"pull_policy,omitempty"`
}

// Pulled reports whether `compose up` would fetch the service's image from a
// registry: it names one literally (no ${VAR}, which only compose can resolve),
// and compose neither builds it nor is forbidden to pull it.
func (s Service) Pulled() bool {
	if s.Image == "" || strings.Contains(s.Image, "${") || s.Build != nil {
		return false
	}
	switch s.PullPolicy {
	case "build", "never":
		return false
	}
	return true
}

// MainService is the service that serves the app's web UI: the service of its first
// web-UI route, else of its first route, else the app's only service. It returns
// that service's name and the host name its siblings reach it at — its
// container_name, or the service name when it sets none. Both are "" when the
// file does not say (several services, and no route naming one).
func (f *File) MainService(a *xcomposeapp.App) (service, host string) {
	if f == nil {
		return "", ""
	}
	if a != nil {
		for _, r := range a.Routes {
			if r.IsWebUI() && r.Service != "" {
				service = r.Service
				break
			}
		}
		if service == "" {
			for _, r := range a.Routes {
				if r.Service != "" {
					service = r.Service
					break
				}
			}
		}
	}
	if service == "" && len(f.Services) == 1 {
		for n := range f.Services {
			service = n
		}
	}
	svc, ok := f.Services[service]
	if !ok {
		return "", ""
	}
	if svc.ContainerName != "" && !strings.Contains(svc.ContainerName, "${") {
		return service, svc.ContainerName
	}
	return service, service
}

// Hosts are the names the file's services are reached at by their siblings: each
// one's container_name, or its service name when it sets none (or sets one only
// compose can resolve), sorted.
func (f *File) Hosts() []string {
	if f == nil {
		return nil
	}
	out := make([]string, 0, len(f.Services))
	for name, svc := range f.Services {
		if svc.ContainerName != "" && !strings.Contains(svc.ContainerName, "${") {
			out = append(out, svc.ContainerName)
		} else {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// Exposed maps every service to the ports it lists under `expose:` — what route
// validation checks a route's upstream port against.
func (f *File) Exposed() map[string][]string {
	out := make(map[string][]string, len(f.Services))
	for name, svc := range f.Services {
		out[name] = svc.Expose
	}
	return out
}

// Load parses a compose file from disk.
func Load(path string) (*File, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse parses compose YAML bytes.
func Parse(b []byte) (*File, error) {
	var f File
	if err := yaml.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

// ComposeApp returns this file's own x-compose-app block, parsed, or an error if
// absent. It never falls back to x-casaos: it is for reading what Maison itself
// writes into an override (store-ref) or declares only natively (lifecycle).
// An app's metadata is App / Resolve.
func (f *File) ComposeApp() (*xcomposeapp.App, error) {
	return xcomposeapp.Parse(f.XComposeApp)
}

// App resolves the app's metadata from this file alone. See Resolve.
func (f *File) App() (*xcomposeapp.App, error) {
	return Resolve(f)
}

// Resolve returns an app's metadata from its compose files, in the order they are
// passed to `docker compose` (base first; nil entries are skipped).
//
// x-compose-app is Maison's definition of an app, and the two blocks never mix.
// The base decides which one the app speaks: its x-compose-app if it carries one,
// otherwise its x-casaos block translated whole (xcasaos.ComposeApp) — a compose
// carrying both is read as x-compose-app and its x-casaos ignored. A base whose
// x-compose-app declares a schema_version this build predates counts as carrying
// none.
//
// The later files — the override Maison and the operator write (store-ref, tips,
// a pinned webui-host) — layer their x-compose-app keys on top, key by key, in
// either case: that is operator state, not the app's authoring, and it is what
// keeps Maison's own bookkeeping from turning a CasaOS app into an empty native
// one. Their x-casaos blocks are never read.
//
// It returns xcomposeapp.ErrNoExtension when no file says anything.
func Resolve(files ...*File) (*xcomposeapp.App, error) {
	var base *File
	var over []*File
	for _, f := range files {
		switch {
		case f == nil:
		case base == nil:
			base = f
		default:
			over = append(over, f)
		}
	}
	if base == nil {
		return nil, xcomposeapp.ErrNoExtension
	}
	layer := func(ext map[string]any) (*xcomposeapp.App, error) {
		for _, f := range over {
			ext = merge(ext, f.XComposeApp)
		}
		return xcomposeapp.Parse(ext)
	}
	if base.XComposeApp != nil {
		a, err := layer(base.XComposeApp)
		if !errors.Is(err, xcomposeapp.ErrUnsupportedVersion) {
			return a, err
		}
	}
	var legacy *xcasaos.StoreInfo
	var ext map[string]any
	if si, err := xcasaos.Parse(base.XCasaOS); err == nil {
		legacy, ext = si, si.ComposeApp()
	}
	a, err := layer(ext)
	if err == nil && legacy != nil {
		a.Legacy = &xcomposeapp.Legacy{WebUIPort: legacy.WebUIPort}
		for i := range a.Steps {
			if n := a.Steps[i].Name; n == xcasaos.CasaOSPreInstallStep || n == xcasaos.CasaOSPostInstallStep {
				a.Steps[i].Lenient = true
			}
		}
	}
	return a, err
}

// merge layers over's keys on top of base (over wins). Either map may be nil.
func merge(base, over map[string]any) map[string]any {
	if over == nil {
		return base
	}
	if base == nil {
		return over
	}
	out := make(map[string]any, len(base)+len(over))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}

// Data returns the app's data_version and migrations (see xcomposeapp.ParseData).
// Only meaningful on a base compose: an override has no say over the data's history.
func (f *File) Data() (xcomposeapp.Data, error) {
	return xcomposeapp.ParseData(f.XComposeApp)
}
