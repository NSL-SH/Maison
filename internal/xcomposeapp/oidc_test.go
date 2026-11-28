package xcomposeapp

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseOIDC(t *testing.T) {
	a := parseBlock(t, `
title: {en_us: Immich}
oidc:
  callbacks: [/auth/login, /user-settings, /api/oauth/mobile-redirect, /auth/login]
  post_logout: [/]
  backchannel_logout: /api/oauth/backchannel-logout
  scopes: [openid, email, profile]
`)
	if len(a.Problems) != 0 {
		t.Fatalf("problems: %v", a.Problems)
	}
	want := &OIDC{
		Callbacks:         []string{"/auth/login", "/user-settings", "/api/oauth/mobile-redirect"},
		PostLogout:        []string{"/"},
		BackchannelLogout: "/api/oauth/backchannel-logout",
		Scopes:            []string{"openid", "email", "profile"},
	}
	if !reflect.DeepEqual(a.OIDC, want) {
		t.Fatalf("OIDC = %+v, want %+v", a.OIDC, want)
	}
}

func TestParseOIDCAbsent(t *testing.T) {
	if a := parseBlock(t, `title: {en_us: X}`); a.OIDC != nil {
		t.Fatalf("OIDC = %+v, want nil", a.OIDC)
	}
}

func TestParseOIDCDropsBadPaths(t *testing.T) {
	a := parseBlock(t, `
title: {en_us: X}
webui-host: x
oidc:
  callbacks: [/ok, "https://evil.example/cb", relative, "//host/cb", "/a/../b", "/x#frag", "/${APP_URL}", 42]
  post_logout: /not-a-list
  backchannel_logout: [/a, /b]
  scopes: "openid email bad\"scope"
`)
	if a.WebUIHost != "x" {
		t.Fatal("the rest of the block was lost")
	}
	if got := a.OIDC.Callbacks; !reflect.DeepEqual(got, []string{"/ok"}) {
		t.Fatalf("Callbacks = %v", got)
	}
	if a.OIDC.PostLogout != nil || a.OIDC.BackchannelLogout != "" {
		t.Fatalf("PostLogout = %v, BackchannelLogout = %q", a.OIDC.PostLogout, a.OIDC.BackchannelLogout)
	}
	if got := a.OIDC.Scopes; !reflect.DeepEqual(got, []string{"openid", "email"}) {
		t.Fatalf("Scopes = %v", got)
	}
	joined := strings.Join(a.Problems, "\n")
	for _, want := range []string{
		"oidc.callbacks[1]", "oidc.callbacks[2]", "oidc.callbacks[3]", "oidc.callbacks[4]",
		"oidc.callbacks[5]", "oidc.callbacks[6]", "oidc.callbacks[7]",
		"oidc.post_logout", "oidc.backchannel_logout", "oidc.scopes[2]",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("no problem for %s in:\n%s", want, joined)
		}
	}
	if a.OIDC.Problems != nil {
		t.Error("problems left on the OIDC block instead of the App")
	}
}

func TestParseOIDCNotAMapping(t *testing.T) {
	a := parseBlock(t, "title: {en_us: X}\noidc: yes\n")
	if a.OIDC == nil || len(a.OIDC.Callbacks) != 0 {
		t.Fatalf("OIDC = %+v", a.OIDC)
	}
	if len(a.Problems) != 1 || !strings.Contains(a.Problems[0], "oidc: must be a mapping") {
		t.Fatalf("problems = %v", a.Problems)
	}
}

func TestOIDCScopeListDefault(t *testing.T) {
	if got := (&OIDC{}).ScopeList(); !reflect.DeepEqual(got, DefaultScopes) {
		t.Fatalf("ScopeList = %v", got)
	}
}
