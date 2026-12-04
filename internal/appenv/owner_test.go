package appenv

import (
	"os"
	"strings"
	"testing"

	"github.com/yundera/maison/internal/envinject"
)

const managedBox = "APP_NET=pcs\nAPP_DOMAIN=alice.nsl.sh\nAPP_EMAIL=\nOIDC_CLIENT_SECRET=shh\n"

// The owner's variables reach every app, under the deployment's.
func TestOwnerVarsAreForwarded(t *testing.T) {
	cfg := newCfg(t, managedBox)
	if err := WriteOwner(cfg, []envinject.Var{{Key: "MY_FLAG", Value: "on"}}); err != nil {
		t.Fatal(err)
	}
	got := Load(cfg)
	if got["MY_FLAG"] != "on" || got["APP_DOMAIN"] != "alice.nsl.sh" {
		t.Fatalf("Load = %v", got)
	}
	if KeySources(cfg)["MY_FLAG"] != SourceOwner || KeySources(cfg)["APP_NET"] != SourceDeployment {
		t.Fatalf("KeySources = %v", KeySources(cfg))
	}
	dir := appDir(t, cfg, "")
	if err := Sync(cfg, "psitransfer", dir); err != nil {
		t.Fatal(err)
	}
	if readEnv(t, dir)["MY_FLAG"] != "on" {
		t.Fatalf("app .env lacks MY_FLAG: %v", readEnv(t, dir))
	}
}

// A key the box states (even blank), one Maison derives, a shared password or a
// sign-on variable cannot be the owner's.
func TestOwnerKeyRefusals(t *testing.T) {
	cfg := newCfg(t, managedBox)
	for _, k := range []string{"APP_DOMAIN", "APP_EMAIL", "PUID", "APP_DEFAULT_PASSWORD", "OIDC_ISSUER_URL"} {
		if err := WriteOwner(cfg, []envinject.Var{{Key: k, Value: "x"}}); err == nil {
			t.Errorf("%s accepted", k)
		}
	}
	if err := WriteOwner(cfg, []envinject.Var{{Key: "EMPTY", Value: ""}}); err == nil {
		t.Error("empty value accepted")
	}
	if err := WriteOwner(cfg, []envinject.Var{{Key: "A", Value: "1"}, {Key: "A", Value: "2"}}); err == nil {
		t.Error("duplicate accepted")
	}
	if _, err := os.Stat(OwnerPath(cfg)); !os.IsNotExist(err) {
		t.Errorf("a refused save wrote the file: %v", err)
	}
}

// A secret-looking row echoed back blank keeps its value.
func TestOwnerMaskedRowKeepsValue(t *testing.T) {
	cfg := newCfg(t, managedBox)
	if err := WriteOwner(cfg, []envinject.Var{{Key: "S3_SECRET", Value: "hunter2hunter2"}}); err != nil {
		t.Fatal(err)
	}
	if err := WriteOwner(cfg, []envinject.Var{{Key: "S3_SECRET", Value: ""}, {Key: "B", Value: "1"}}); err != nil {
		t.Fatal(err)
	}
	if Load(cfg)["S3_SECRET"] != "hunter2hunter2" {
		t.Fatalf("Load = %v", Load(cfg))
	}
	raw, _ := os.ReadFile(OwnerPath(cfg))
	if !strings.HasPrefix(string(raw), "#") {
		t.Errorf("owner file has no header: %q", raw)
	}
}

// A variable the owner drops comes out of an app that still holds a forwarded
// value; one the operator retyped in the app's own .env stays.
func TestOwnerVarRemovedFromApps(t *testing.T) {
	cfg := newCfg(t, managedBox)
	kept := appDir(t, cfg, "")
	if err := WriteOwner(cfg, []envinject.Var{{Key: "MY_FLAG", Value: "a"}, {Key: "OTHER", Value: "x"}}); err != nil {
		t.Fatal(err)
	}
	if err := Sync(cfg, "psitransfer", kept); err != nil {
		t.Fatal(err)
	}
	// A value change, then a removal, before the app starts again.
	if err := WriteOwner(cfg, []envinject.Var{{Key: "MY_FLAG", Value: "b"}, {Key: "OTHER", Value: "x"}}); err != nil {
		t.Fatal(err)
	}
	if err := WriteOwner(cfg, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(OwnerPath(cfg)); !os.IsNotExist(err) {
		t.Errorf("an empty list left the file: %v", err)
	}
	// The operator retyped OTHER by hand in this app.
	raw, _ := os.ReadFile(kept + "/.env")
	if err := os.WriteFile(kept+"/.env", []byte(strings.Replace(string(raw), "OTHER=x", "OTHER=mine", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Sync(cfg, "psitransfer", kept); err != nil {
		t.Fatal(err)
	}
	env := readEnv(t, kept)
	if _, ok := env["MY_FLAG"]; ok {
		t.Errorf("MY_FLAG survived its removal: %v", env)
	}
	if env["OTHER"] != "mine" {
		t.Errorf("the operator's own OTHER was touched: %v", env)
	}
	if env["APP_DOMAIN"] != "alice.nsl.sh" {
		t.Errorf("box vars lost: %v", env)
	}
}

// A key the box starts stating takes over from the owner's.
func TestBoxOverridesOwner(t *testing.T) {
	cfg := newCfg(t, managedBox)
	if err := WriteOwner(cfg, []envinject.Var{{Key: "LATER", Value: "owner"}}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(cfg), []byte(managedBox+"LATER=box\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if Load(cfg)["LATER"] != "box" || KeySources(cfg)["LATER"] != SourceDeployment {
		t.Fatalf("Load = %v", Load(cfg))
	}
	// The overridden row does not block the owner's next save.
	if err := WriteOwner(cfg, []envinject.Var{{Key: "LATER", Value: "owner"}, {Key: "NEW", Value: "1"}}); err != nil {
		t.Fatalf("save with an overridden row: %v", err)
	}
	if Load(cfg)["LATER"] != "box" || Load(cfg)["NEW"] != "1" {
		t.Fatalf("Load = %v", Load(cfg))
	}
}
