package usersettings

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestManagedOIDC(t *testing.T) {
	s := newStore(t)
	raw := json.RawMessage(`{"mode":"DCR","registration_endpoint":"http://auth-registrar-dcr:9093/oidc/register","issuer":"https://auth.box.example.com/","token":"${secret:oidc_registration_token}","backchannel":"internal"}`)
	if err := s.Manage("oidc", "mesh", raw, hasAll); err != nil {
		t.Fatal(err)
	}
	got := s.Get().OIDC
	want := OIDC{Mode: OIDCModeDCR, RegistrationEndpoint: "http://auth-registrar-dcr:9093/oidc/register", Issuer: "https://auth.box.example.com", Token: "${secret:oidc_registration_token}", Backchannel: OIDCBackchannelInternal}
	if got == nil || *got != want || !got.Provisions() {
		t.Fatalf("oidc = %+v", got)
	}
	// It survives a reload, still managed.
	re := New(filepath.Join(filepath.Dir(s.path), "settings.json"))
	if r := re.Get(); r.OIDC == nil || *r.OIDC != want || r.Managed["oidc"] != "mesh" {
		t.Fatalf("reloaded = %+v managed %v", r.OIDC, r.Managed)
	}
	// A user edit cannot touch it.
	if err := s.Set(Settings{OIDC: &OIDC{Mode: OIDCModeNone}}); err != nil {
		t.Fatal(err)
	}
	if s.Get().OIDC.Mode != OIDCModeDCR {
		t.Fatal("a user edit changed the managed oidc setting")
	}
	refs, err := s.Release("oidc")
	if err != nil || len(refs) != 1 || refs[0] != "oidc_registration_token" {
		t.Fatalf("release = %v, %v", refs, err)
	}
	if s.Get().OIDC != nil {
		t.Fatal("released value not cleared")
	}
}

func TestManagedOIDCModes(t *testing.T) {
	s := newStore(t)
	none := func(string) bool { return false }
	ok := []string{
		`{"mode":"none"}`,
		`{"mode":"manual","issuer":"https://idp.example.com/realms/home"}`,
		`{"mode":"dcr","registration_endpoint":"https://idp.example.com/reg","issuer":"https://idp.example.com","token":"${secret:t}"}`,
	}
	for _, raw := range ok {
		if err := s.Manage("oidc", "mesh", json.RawMessage(raw), hasAll); err != nil {
			t.Errorf("Manage(%s) = %v", raw, err)
		}
	}
	if b := s.Get().OIDC.Backchannel; b != OIDCBackchannelOff {
		t.Errorf("default backchannel = %q, want off", b)
	}
	bad := []struct {
		raw string
		has func(string) bool
	}{
		{`{"mode":"sometimes"}`, hasAll},
		{`{"mode":"manual"}`, hasAll},
		{`{"mode":"dcr","issuer":"https://idp","token":"t"}`, hasAll},
		{`{"mode":"dcr","registration_endpoint":"https://idp/reg","issuer":"https://idp"}`, hasAll},
		{`{"mode":"dcr","registration_endpoint":"https://idp/reg","issuer":"https://idp","token":"${secret:missing}"}`, none},
		{`{"mode":"manual","issuer":"https://idp","backchannel":"sideways"}`, hasAll},
		{`{"mode":"manual","issuer":"https://idp","client_id":"x"}`, hasAll},
	}
	for _, c := range bad {
		if err := s.Manage("oidc", "mesh", json.RawMessage(c.raw), c.has); err == nil {
			t.Errorf("Manage(%s) accepted", c.raw)
		}
	}
}

// On a box nobody manages it on, the owner sets the oidc setting (SetOIDC); a
// managed one is refused, and account_url is validated in every mode.
func TestSetOIDC(t *testing.T) {
	s := newStore(t)
	n, err := NormalizeOIDC(OIDC{Mode: "none", AccountURL: " https://idp.example/account "})
	if err != nil || n.AccountURL != "https://idp.example/account" {
		t.Fatalf("normalize = %+v, %v", n, err)
	}
	if err := s.SetOIDC(&n); err != nil {
		t.Fatal(err)
	}
	if got := s.Get().OIDC; got == nil || got.AccountURL != n.AccountURL {
		t.Fatalf("stored = %+v", got)
	}
	if _, err := NormalizeOIDC(OIDC{Mode: "manual", Issuer: "https://idp", AccountURL: "javascript:alert(1)"}); err == nil {
		t.Fatal("a non-http account_url was accepted")
	}
	if err := s.Manage("oidc", "mesh", json.RawMessage(`{"mode":"none","account_url":"https://acc.example"}`), hasAll); err != nil {
		t.Fatal(err)
	}
	if err := s.SetOIDC(&OIDC{Mode: OIDCModeNone}); err != ErrManaged {
		t.Fatalf("SetOIDC on a managed setting = %v", err)
	}
	if s.Get().OIDC.AccountURL != "https://acc.example" {
		t.Fatalf("managed account_url = %+v", s.Get().OIDC)
	}
}

// sign_out_url is an absolute http(s) URL or a path on the dashboard's origin, in
// every mode, managed or not; anything a browser could read as another host, or
// that is not a link at all, is refused.
func TestOIDCSignOutURL(t *testing.T) {
	for _, ok := range []string{"/AppShield/logout", "/logout?rd=/", "https://auth.box.example/logout", "http://10.0.0.2/signout"} {
		n, err := NormalizeOIDC(OIDC{Mode: "none", SignOutURL: " " + ok + " "})
		if err != nil || n.SignOutURL != ok {
			t.Errorf("%q: %+v, %v", ok, n, err)
		}
	}
	for _, bad := range []string{"//evil.example/logout", "/\\evil.example", "javascript:alert(1)", "logout", "ftp://x/y", "/log out", "https://", "/a\nb"} {
		if _, err := NormalizeOIDC(OIDC{Mode: "none", SignOutURL: bad}); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	// Kept in every mode, and through Manage.
	n, err := NormalizeOIDC(OIDC{Mode: "manual", Issuer: "https://idp.example", SignOutURL: "/AppShield/logout"})
	if err != nil || n.SignOutURL != "/AppShield/logout" {
		t.Fatalf("manual: %+v, %v", n, err)
	}
	s := newStore(t)
	if err := s.Manage("oidc", "mesh", json.RawMessage(`{"mode":"none","sign_out_url":"/AppShield/logout"}`), hasAll); err != nil {
		t.Fatal(err)
	}
	if got := s.Get().OIDC; got == nil || got.SignOutURL != "/AppShield/logout" {
		t.Fatalf("managed = %+v", got)
	}
	if err := s.Manage("oidc", "mesh", json.RawMessage(`{"mode":"none","sign_out_url":"//evil.example"}`), hasAll); err == nil {
		t.Fatal("Manage accepted a protocol-relative sign_out_url")
	}
}

func TestManagedOIDCInternalIssuer(t *testing.T) {
	s := newStore(t)
	raw := json.RawMessage(`{"mode":"dcr","registration_endpoint":"http://auth-registrar-dcr:9093/oidc/register","issuer":"https://auth.box.example.com","internal_issuer":" http://dex:5556/ ","token":"${secret:t}"}`)
	if err := s.Manage("oidc", "mesh", raw, hasAll); err != nil {
		t.Fatal(err)
	}
	if got := s.Get().OIDC.InternalIssuer; got != "http://dex:5556" {
		t.Fatalf("internal_issuer = %q", got)
	}
	bad := json.RawMessage(`{"mode":"manual","issuer":"https://idp.example.com","internal_issuer":"dex:5556"}`)
	if err := s.Manage("oidc", "mesh", bad, hasAll); err == nil {
		t.Fatal("a non-URL internal_issuer was accepted")
	}
	if err := s.Manage("oidc", "mesh", json.RawMessage(`{"mode":"none","internal_issuer":"http://dex:5556"}`), hasAll); err != nil {
		t.Fatal(err)
	}
	if got := s.Get().OIDC.InternalIssuer; got != "" {
		t.Fatalf("mode none kept internal_issuer %q", got)
	}
}
