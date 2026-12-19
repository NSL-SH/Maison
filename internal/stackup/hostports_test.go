package stackup

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/yundera/maison/internal/config"
	"github.com/yundera/maison/internal/routing"
	"github.com/yundera/maison/internal/xcomposeapp"
)

// installApp writes an app folder under cfg's apps root with a compose declaring
// host-ports, and an optional .env.
func installHostPortApp(t *testing.T, cfg config.Config, name, ports, env string) string {
	t.Helper()
	dir := filepath.Join(cfg.AppsDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	compose := "services:\n  app:\n    image: busybox:1.36\nx-compose-app:\n  title: { en_us: " + name + " }\n"
	if ports != "" {
		compose += "  host-ports:\n" + ports
	}
	if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	if env != "" {
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(env), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func rangeConfig(t *testing.T, lo, hi int) config.Config {
	cfg := testConfig(t)
	cfg.Routing = func() routing.Setting { return routing.Setting{PortRange: [2]int{lo, hi}} }
	return cfg
}

var btPort = map[string]xcomposeapp.HostPort{"BT_PORT": {Protocol: xcomposeapp.ProtoTCPUDP}}

func TestEnsureHostPortsPicksInRangeAndKeeps(t *testing.T) {
	cfg := rangeConfig(t, 30000, 30099)
	dir := installHostPortApp(t, cfg, "torrent", "    BT_PORT: tcp+udp\n", "")

	if _, err := EnsureHostPorts(cfg, "torrent", dir, btPort, nil); err != nil {
		t.Fatal(err)
	}
	first, _ := strconv.Atoi(envVars(t, dir)["BT_PORT"])
	if first < 30000 || first > 30099 {
		t.Fatalf("BT_PORT = %d, want within 30000-30099", first)
	}
	for i := 0; i < 3; i++ {
		if _, err := EnsureHostPorts(cfg, "torrent", dir, btPort, nil); err != nil {
			t.Fatal(err)
		}
		if got, _ := strconv.Atoi(envVars(t, dir)["BT_PORT"]); got != first {
			t.Fatalf("up %d moved the port: %d → %d", i+1, first, got)
		}
	}
}

func TestEnsureHostPortsKeepsAPinnedValue(t *testing.T) {
	cfg := rangeConfig(t, 30000, 30099)
	// Outside the range on purpose: the operator's choice, not Maison's.
	dir := installHostPortApp(t, cfg, "torrent", "    BT_PORT: tcp+udp\n", "BT_PORT=6881\n")
	if _, err := EnsureHostPorts(cfg, "torrent", dir, btPort, nil); err != nil {
		t.Fatal(err)
	}
	if got := envVars(t, dir)["BT_PORT"]; got != "6881" {
		t.Fatalf("BT_PORT = %s, want the pinned 6881", got)
	}
}

func TestEnsureHostPortsAvoidsOtherAppsAndHost(t *testing.T) {
	cfg := rangeConfig(t, 30000, 30003)
	installHostPortApp(t, cfg, "other", "    P2P_PORT: tcp\n", "P2P_PORT=30000\n")
	installHostPortApp(t, cfg, "web", "", "APP_PORT_WEB=30001\n")
	cfg.PortsInUse = func(string) map[int]bool { return map[int]bool{30002: true} } // a host socket
	dir := installHostPortApp(t, cfg, "torrent", "    BT_PORT: tcp+udp\n", "")

	if _, err := EnsureHostPorts(cfg, "torrent", dir, btPort, nil); err != nil {
		t.Fatal(err)
	}
	if got := envVars(t, dir)["BT_PORT"]; got != "30003" {
		t.Fatalf("BT_PORT = %s, want 30003, the only free port", got)
	}
	// The range is now full.
	dir2 := installHostPortApp(t, cfg, "torrent2", "    BT_PORT: tcp+udp\n", "")
	if _, err := EnsureHostPorts(cfg, "torrent2", dir2, btPort, nil); err == nil {
		t.Fatal("want an error when no port is left in the range")
	}
}

func TestEnsureHostPortsMovesOffAConflict(t *testing.T) {
	cfg := rangeConfig(t, 30000, 30001)
	installHostPortApp(t, cfg, "other", "    P2P_PORT: tcp\n", "P2P_PORT=30000\n")
	// Restored from a backup taken on another box: the same port as another app.
	dir := installHostPortApp(t, cfg, "torrent", "    BT_PORT: tcp+udp\n", "BT_PORT=30000\n")
	moved, err := EnsureHostPorts(cfg, "torrent", dir, btPort, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := envVars(t, dir)["BT_PORT"]; got != "30001" || len(moved) != 1 {
		t.Fatalf("BT_PORT = %s (moved %v), want 30001", got, moved)
	}
	// avoid: compose just failed to bind it.
	moved, err = EnsureHostPorts(rangeConfig(t, 30000, 30001), "torrent", dir, btPort, map[int]bool{30001: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := envVars(t, dir)["BT_PORT"]; got != "30000" || len(moved) != 1 {
		t.Fatalf("BT_PORT = %s (moved %v), want 30000 after avoiding 30001", got, moved)
	}
}

func TestEnsureHostPortsTwoKeysDiffer(t *testing.T) {
	cfg := rangeConfig(t, 30000, 30001)
	ports := map[string]xcomposeapp.HostPort{"A_PORT": {Protocol: "tcp"}, "B_PORT": {Protocol: "udp"}}
	dir := installHostPortApp(t, cfg, "game", "    A_PORT: tcp\n    B_PORT: udp\n", "")
	if _, err := EnsureHostPorts(cfg, "game", dir, ports, nil); err != nil {
		t.Fatal(err)
	}
	v := envVars(t, dir)
	if v["A_PORT"] == "" || v["A_PORT"] == v["B_PORT"] {
		t.Fatalf("A_PORT=%s B_PORT=%s, want two distinct ports", v["A_PORT"], v["B_PORT"])
	}
}

func TestHostPortAllocations(t *testing.T) {
	cfg := testConfig(t)
	installHostPortApp(t, cfg, "torrent", "    BT_PORT: { protocol: tcp+udp, label: { en_us: BitTorrent } }\n", "BT_PORT=24242\n")
	installHostPortApp(t, cfg, "plain", "", "")
	got := HostPortAllocations(cfg)
	if len(got) != 1 || got[0].App != "torrent" || got[0].Port != 24242 || got[0].Protocol != "tcp+udp" || got[0].Label.Value() != "BitTorrent" {
		t.Fatalf("allocations = %+v", got)
	}
}
