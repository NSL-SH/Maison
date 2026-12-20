package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/yundera/maison/internal/composefile"
	"github.com/yundera/maison/internal/xcomposeapp"
)

// runLint checks store compose files the way Maison will read them, without a
// running server: everything Parse refuses and drops (a user-facing string that is
// not a locale map with en_us), a block it cannot read at all, a data_version /
// migrations declaration an update would refuse, and every script entry — steps,
// migration steps, credential changes — that would fail before running, including
// a `file:` the store app does not ship. It is for a store's maintainers
// and CI — on a box the same refusals only reach the log.
//
// Exit status: 0 when every file is clean, 1 when any problem is found, 2 on usage.
func runLint(files []string, stdout, stderr io.Writer) int {
	if len(files) == 0 {
		fmt.Fprintln(stderr, "usage: maison lint <docker-compose.yml>…")
		return 2
	}
	bad := 0
	for _, path := range files {
		problems := lintFile(path)
		for _, p := range problems {
			fmt.Fprintf(stdout, "%s: %s\n", path, p)
		}
		if len(problems) > 0 {
			bad++
		}
	}
	if bad > 0 {
		fmt.Fprintf(stderr, "maison lint: %d of %d file(s) have problems\n", bad, len(files))
		return 1
	}
	return 0
}

func lintFile(path string) []string {
	f, err := composefile.Load(path)
	if err != nil {
		return []string{"not a readable compose file: " + err.Error()}
	}
	var out []string
	dir := filepath.Dir(path)
	switch a, err := f.App(); {
	case errors.Is(err, xcomposeapp.ErrNoExtension):
		out = append(out, "no x-compose-app (or x-casaos) block")
	case err != nil:
		// On a box this costs the app its whole block: title, URL, folders, secrets, steps.
		out = append(out, "x-compose-app cannot be read, so Maison ignores all of it: "+err.Error())
	default:
		out = append(out, a.Problems...)
		for _, e := range xcomposeapp.ValidateSteps(a.Steps) {
			out = append(out, e.Error())
		}
		for _, e := range xcomposeapp.ValidateRoutes(a.Routes, f.Exposed()) {
			out = append(out, e.Error())
		}
		if len(a.Aliases) > 0 {
			// What a box calls an app is the box's choice: a listing that shipped one
			// would hand every box the same extra name.
			out = append(out, "aliases are an operator's names for the app on one box: they go in its docker-compose.override.yml, never in a listing")
		}
		for _, s := range a.Steps {
			out = append(out, missingFile(dir, "step "+s.Name, s.Script)...)
		}
		out = append(out, lintCredentials(dir, f.XComposeApp, a.Credentials)...)
		out = append(out, lintPublishedPorts(f, a)...)
		out = append(out, lintInputs(path, a)...)
		out = append(out, lintHostPorts(path, f, a)...)
		out = append(out, lintOIDC(f, a)...)
	}
	if d, err := f.Data(); err != nil {
		out = append(out, err.Error())
	} else {
		for _, m := range d.Migrations {
			out = append(out, missingFile(dir, fmt.Sprintf("migration %d", m.ID), m.Script)...)
		}
	}
	return out
}

// oidcVars are the .env keys Maison writes for an app that declares `oidc`.
var oidcVars = []string{"OIDC_ISSUER_URL", "OIDC_DISCOVERY_URL", "OIDC_CLIENT_ID", "OIDC_CLIENT_SECRET"}

// lintOIDC checks an `oidc` block for what Parse cannot see on its own: a client
// with nowhere to redirect to, a back-channel logout path with no container to
// reach, and a listing that declares the variables Maison writes itself.
func lintOIDC(f *composefile.File, a *xcomposeapp.App) []string {
	if a.OIDC == nil {
		return nil
	}
	var out []string
	if len(a.OIDC.Callbacks) == 0 {
		out = append(out, "oidc: no callbacks: a client without a redirect URI cannot sign anyone in")
	}
	if a.OIDC.BackchannelLogout != "" {
		if _, host := f.MainService(a); host == "" {
			out = append(out, "oidc.backchannel_logout: cannot tell which service serves the app: name it on the first route (routes: [{service: …}])")
		}
	}
	for _, k := range oidcVars {
		if _, ok := a.Variables[k]; ok {
			out = append(out, fmt.Sprintf("variables.%s: Maison writes it for an app that declares oidc; drop it from variables", k))
		}
		if _, ok := a.Secrets[k]; ok {
			out = append(out, fmt.Sprintf("secrets.%s: Maison writes it for an app that declares oidc; drop it from secrets", k))
		}
	}
	return out
}

// lintPublishedPorts reports a service that publishes a host port on every address
// while the app does not say it needs a public IP. A published port is a raw TCP/UDP
// listener — an HTTP UI goes through `expose:` and the proxy — and a box behind NAT
// or the mesh tunnel has no address the internet can dial it on. Without
// `requires: [public-ip]` the store offers the app to exactly those boxes.
//
// A port published on one named address (`10.9.0.1:445:445`, a VPN's) is not for
// the internet and is left alone.
func lintPublishedPorts(f *composefile.File, a *xcomposeapp.App) []string {
	if slices.Contains(a.Requires, xcomposeapp.CapPublicIP) {
		return nil
	}
	names := make([]string, 0, len(f.Services))
	for n := range f.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []string
	for _, n := range names {
		var public []string
		for _, p := range f.Services[n].Ports {
			if spec, ok := publicPort(p); ok {
				public = append(public, spec)
			}
		}
		if len(public) > 0 {
			out = append(out, fmt.Sprintf("service %s publishes %s on every address, but requires has no public-ip: add requires: [public-ip], or bind the port to one address", n, strings.Join(public, ", ")))
		}
	}
	return out
}

// publicPort reports whether one `ports:` entry is published on every host
// address, and how to name it.
func publicPort(p any) (string, bool) {
	switch v := p.(type) {
	case map[string]any:
		host := fmt.Sprint(v["host_ip"])
		if v["host_ip"] != nil && !wildcardAddr(host) {
			return "", false
		}
		if v["published"] == nil {
			return "", false // container port only: Docker picks an ephemeral one
		}
		spec := fmt.Sprint(v["published"])
		if proto, _ := v["protocol"].(string); proto != "" {
			spec += "/" + proto
		}
		return spec, true
	case string:
		spec, _, _ := strings.Cut(v, "/")
		parts := strings.Split(spec, ":")
		if len(parts) < 2 {
			return "", false // container port only
		}
		if len(parts) >= 3 && !wildcardAddr(strings.Join(parts[:len(parts)-2], ":")) {
			return "", false
		}
		return v, true
	default:
		s := fmt.Sprint(v)
		return s, s != "" // a bare number: a host port published on every address
	}
}

// wildcardAddr reports whether a host address in a ports entry means "every
// address". A variable counts as every address: its default usually is.
func wildcardAddr(a string) bool {
	a = strings.Trim(strings.TrimSpace(a), "[]")
	return a == "" || a == "0.0.0.0" || a == "::" || strings.HasPrefix(a, "$")
}

// lintCredentials reports a `change` block Maison would drop: on a box the
// credential silently becomes initial-only, so the store is the place to say so.
func lintCredentials(dir string, ext map[string]any, creds []xcomposeapp.Credential) []string {
	raw, _ := ext["credentials"].([]any)
	var out []string
	for i, c := range creds {
		label := fmt.Sprintf("credentials[%d]", i)
		if c.Change != nil {
			out = append(out, missingFile(dir, label+".change", c.Change.Script)...)
			continue
		}
		if i < len(raw) {
			if m, ok := raw[i].(map[string]any); ok && m["change"] != nil {
				out = append(out, label+".change cannot be used, so the credential is initial-only: apply must be env or script, and a script needs a valid script or file")
			}
		}
	}
	return out
}

// lintInputs reports an input nothing reads, and one that is also a generated
// secret. An input is a value only the user can give; if no service interpolates
// it (and none loads the whole .env), asking for it achieves nothing. A secret is
// generated by Maison; declaring the same key as an input asks the user for a value
// Maison would otherwise invent, and leaves it unclear which one the app gets.
func lintInputs(path string, a *xcomposeapp.App) []string {
	if len(a.Inputs) == 0 {
		return nil
	}
	raw, _ := os.ReadFile(path)
	text := string(raw)
	wholeEnv := strings.Contains(text, "env_file")
	var out []string
	for i, in := range a.Inputs {
		if _, gen := a.Secrets[in.Env]; gen {
			out = append(out, fmt.Sprintf("inputs[%d].env: %s is also under secrets; an input is the user's value, a secret is generated — pick one", i, in.Env))
		}
		read := regexp.MustCompile(`\$\{?` + regexp.QuoteMeta(in.Env) + `\b`)
		if !wholeEnv && !read.MatchString(text) {
			out = append(out, fmt.Sprintf("inputs[%d].env: nothing in the compose reads ${%s}, so the value would go nowhere", i, in.Env))
		}
	}
	return out
}

// missingFile reports a script entry's `file:` the store app does not ship next
// to its compose — Maison copies only what is there.
func missingFile(dir, label string, s xcomposeapp.Script) []string {
	if s.File == "" || s.Validate() != nil {
		return nil
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(s.File))); err != nil {
		return []string{fmt.Sprintf("%s: file %s is not in the app's folder", label, s.File)}
	}
	return nil
}

// lintHostPorts checks `host-ports` for what Parse cannot see:
//   - a key also declared as a secret, a variable or an input (one .env line, two owners);
//   - a key the compose never reads: the app has to be told the port it listens on;
//   - with `service`: a service the compose lacks, and the listing publishing the
//     port itself as well (Maison already does, in the override);
//   - a port Maison publishes on every address without `requires: [public-ip]` —
//     unless it is optional, which says the opposite, so `requires` beside it is
//     reported too.
func lintHostPorts(path string, f *composefile.File, a *xcomposeapp.App) []string {
	if len(a.HostPorts) == 0 {
		return nil
	}
	raw, _ := os.ReadFile(path)
	text := string(raw)
	needsIP := slices.Contains(a.Requires, xcomposeapp.CapPublicIP)
	var out []string
	for _, key := range a.HostPortKeys() {
		h := a.HostPorts[key]
		reads := regexp.MustCompile(`\$\{?` + regexp.QuoteMeta(key) + `\b`).MatchString(text)
		publishes := regexp.MustCompile(`\$\{` + regexp.QuoteMeta(key) + `(:-[^}]*)?\}:`).MatchString(text)
		switch {
		case h.Service != "":
			if _, ok := f.Services[h.Service]; !ok {
				out = append(out, fmt.Sprintf("host-ports.%s.service: the compose has no service %q", key, h.Service))
			}
			if publishes {
				out = append(out, fmt.Sprintf("host-ports.%s: Maison publishes it on service %s itself; drop the listing's own ports: entry", key, h.Service))
			}
			if !reads {
				out = append(out, fmt.Sprintf("host-ports.%s: nothing in the compose reads ${%s}; pass it to the app so it listens on that port, e.g. environment: { PEER_PORT: \"${%s:-6881}\" }", key, key, key))
			}
		case !reads:
			out = append(out, fmt.Sprintf("host-ports.%s: nothing in the compose reads ${%s}; publish it, e.g. ports: [\"${%s}:${%s}\"], or set service: and Maison publishes it", key, key, key, key))
		}
		switch {
		case h.Optional && needsIP:
			out = append(out, fmt.Sprintf("host-ports.%s: optional says the app works without a public address, requires: [public-ip] says it does not — drop one", key))
		case !h.Optional && h.Service != "" && !needsIP:
			out = append(out, fmt.Sprintf("host-ports.%s: Maison publishes it on every address, but the app does not declare requires: [public-ip] — add it, or make the port optional", key))
		}
		if _, ok := a.Secrets[key]; ok {
			out = append(out, fmt.Sprintf("host-ports.%s: also under secrets; Maison picks a host port itself — drop one", key))
		}
		if _, ok := a.Variables[key]; ok {
			out = append(out, fmt.Sprintf("host-ports.%s: also under variables; Maison picks a host port itself — drop one", key))
		}
		for i, in := range a.Inputs {
			if in.Env == key {
				out = append(out, fmt.Sprintf("host-ports.%s: also inputs[%d]; Maison picks a host port itself — drop one", key, i))
			}
		}
	}
	return out
}
