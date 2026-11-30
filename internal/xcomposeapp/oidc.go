package xcomposeapp

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// OIDC is an app's request for an OpenID Connect client of its own, for an app that
// speaks OIDC natively (Immich, Nextcloud's user_oidc, Grafana…) or sits behind an
// AppShield 5 gate, which is an ordinary OIDC client (docs/app-env.md). Declaring it is what makes Maison provision one: on a box whose
// deployment offers single sign-on (the managed `oidc` setting, docs/config.md),
// every up registers or updates the client and writes the standard OIDC_ISSUER_URL,
// OIDC_CLIENT_ID and OIDC_CLIENT_SECRET into the app's .env. See internal/oidcprov.
//
// It holds PATHS only, never URLs: the app does not know which hosts it is reached
// at, the box does (APP_URLS). Every callback is registered on every one of the
// app's addresses.
//
// Not raising SchemaVersion: an older build ignores the block and the app installs
// without SSO, which is exactly what a box without the feature gives it.
type OIDC struct {
	// Callbacks are the redirect URI paths (`/auth/login`), one registered per
	// address the app is reached at.
	Callbacks []string `yaml:"callbacks,omitempty"`
	// PostLogout are the post-logout redirect paths, registered the same way.
	PostLogout []string `yaml:"post_logout,omitempty"`
	// BackchannelLogout is the path the provider POSTs a logout token to. Where it
	// is reached (the container on the internal network, or the public address) is
	// the deployment's choice, not the app's.
	BackchannelLogout string `yaml:"backchannel_logout,omitempty"`
	// Scopes the client asks for. Empty means `openid email profile`.
	Scopes []string `yaml:"scopes,omitempty"`

	// Problems are the entries UnmarshalYAML refused and dropped; Parse moves them
	// into App.Problems.
	Problems []string `yaml:"-"`
}

// DefaultScopes are what a client that names none asks for.
var DefaultScopes = []string{"openid", "email", "profile"}

// ScopeList is the scopes to register: the declared ones, or DefaultScopes.
func (o *OIDC) ScopeList() []string {
	if o == nil || len(o.Scopes) == 0 {
		return append([]string(nil), DefaultScopes...)
	}
	return append([]string(nil), o.Scopes...)
}

// UnmarshalYAML decodes tolerantly: an entry that is not a valid path is dropped
// and recorded in Problems rather than failing the decode, which would cost the
// app its whole x-compose-app block (see Route). A block that is not a mapping
// decodes as empty, with a problem.
func (o *OIDC) UnmarshalYAML(n *yaml.Node) error {
	*o = OIDC{}
	if n.Kind != yaml.MappingNode {
		o.Problems = append(o.Problems, "oidc: must be a mapping, e.g. oidc: {callbacks: [/auth/callback]}")
		return nil
	}
	var raw struct {
		Callbacks         yaml.Node `yaml:"callbacks"`
		PostLogout        yaml.Node `yaml:"post_logout"`
		BackchannelLogout yaml.Node `yaml:"backchannel_logout"`
		Scopes            yaml.Node `yaml:"scopes"`
	}
	if err := n.Decode(&raw); err != nil {
		o.Problems = append(o.Problems, "oidc: "+err.Error())
		return nil
	}
	o.Callbacks = o.paths("callbacks", &raw.Callbacks)
	o.PostLogout = o.paths("post_logout", &raw.PostLogout)
	if bc := o.paths("backchannel_logout", &raw.BackchannelLogout); len(bc) > 0 {
		o.BackchannelLogout = bc[0]
	}
	o.Scopes = o.scopes(&raw.Scopes)
	return nil
}

// paths reads a list of paths (or, for backchannel_logout, a single one), keeping
// the valid entries in order, without duplicates.
func (o *OIDC) paths(key string, n *yaml.Node) []string {
	var items []*yaml.Node
	switch n.Kind {
	case 0:
		return nil
	case yaml.ScalarNode:
		if key != "backchannel_logout" {
			o.Problems = append(o.Problems, fmt.Sprintf("oidc.%s: must be a list of paths", key))
			return nil
		}
		items = []*yaml.Node{n}
	case yaml.SequenceNode:
		if key == "backchannel_logout" {
			o.Problems = append(o.Problems, "oidc.backchannel_logout: must be a single path")
			return nil
		}
		items = n.Content
	default:
		o.Problems = append(o.Problems, fmt.Sprintf("oidc.%s: must be a list of paths", key))
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for i, it := range items {
		label := fmt.Sprintf("oidc.%s[%d]", key, i)
		if key == "backchannel_logout" {
			label = "oidc.backchannel_logout"
		}
		if it.Kind != yaml.ScalarNode {
			o.Problems = append(o.Problems, label+": must be a path")
			continue
		}
		p := strings.TrimSpace(it.Value)
		if err := ValidOIDCPath(p); err != nil {
			o.Problems = append(o.Problems, fmt.Sprintf("%s: %v", label, err))
			continue
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func (o *OIDC) scopes(n *yaml.Node) []string {
	if n.Kind == 0 {
		return nil
	}
	var items []*yaml.Node
	switch n.Kind {
	case yaml.SequenceNode:
		items = n.Content
	case yaml.ScalarNode:
		// `scopes: openid email` is the OAuth spelling; accept it.
		for _, f := range strings.Fields(n.Value) {
			items = append(items, &yaml.Node{Kind: yaml.ScalarNode, Value: f})
		}
	default:
		o.Problems = append(o.Problems, "oidc.scopes: must be a list of scope names")
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for i, it := range items {
		s := strings.TrimSpace(it.Value)
		if it.Kind != yaml.ScalarNode || !validScope(s) {
			o.Problems = append(o.Problems, fmt.Sprintf("oidc.scopes[%d]: %q is not a scope name", i, it.Value))
			continue
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// ValidOIDCPath checks one path of an oidc block: absolute, no scheme or host, no
// fragment, nothing that could climb out of the app's origin or smuggle a second
// URL into the one Maison builds from it.
func ValidOIDCPath(p string) error {
	switch {
	case p == "":
		return fmt.Errorf("empty path")
	case strings.Contains(p, "://"):
		return fmt.Errorf("%q is a URL, not a path: the address is the box's (APP_URLS)", p)
	case !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//"):
		return fmt.Errorf("%q must start with a single /", p)
	case strings.ContainsAny(p, "#\\ \t\r\n"):
		return fmt.Errorf("%q contains a fragment, a backslash or whitespace", p)
	case strings.Contains(p, "${"):
		return fmt.Errorf("%q contains a variable: paths are literal", p)
	}
	for _, seg := range strings.Split(strings.SplitN(p, "?", 2)[0], "/") {
		if seg == ".." || seg == "." {
			return fmt.Errorf("%q contains a . or .. segment", p)
		}
	}
	return nil
}

// validScope is RFC 6749's scope-token: printable ASCII but space, " and \.
func validScope(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < 0x21 || c > 0x7e || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}
