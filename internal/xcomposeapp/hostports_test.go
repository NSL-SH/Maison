package xcomposeapp

import (
	"strings"
	"testing"
)

func TestHostPortsParse(t *testing.T) {
	a, err := Parse(map[string]any{
		"title": map[string]any{"en_us": "T"},
		"host-ports": map[string]any{
			"BT_PORT":    "tcp+udp",
			"DHT_PORT":   map[string]any{"protocol": "UDP", "label": map[string]any{"en_us": "DHT"}},
			"GAME_PORT":  nil,
			"BOTH":       "udp+tcp",
			"lower":      "tcp",
			"APP_PORT_X": "tcp",
			"BAD_PROTO":  "sctp",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"BT_PORT": "tcp+udp", "DHT_PORT": "udp", "GAME_PORT": "tcp", "BOTH": "tcp+udp"}
	if len(a.HostPorts) != len(want) {
		t.Fatalf("HostPorts = %+v, want keys %v", a.HostPorts, want)
	}
	for k, p := range want {
		if a.HostPorts[k].Protocol != p {
			t.Errorf("%s protocol = %q, want %q", k, a.HostPorts[k].Protocol, p)
		}
	}
	if a.HostPorts["DHT_PORT"].Label.Value() != "DHT" {
		t.Errorf("DHT label = %v", a.HostPorts["DHT_PORT"].Label)
	}
	if !a.HostPorts["DHT_PORT"].UDP() || a.HostPorts["DHT_PORT"].TCP() {
		t.Error("udp port reads as tcp")
	}
	joined := strings.Join(a.Problems, "\n")
	for _, k := range []string{"lower", "APP_PORT_X", "BAD_PROTO"} {
		if !strings.Contains(joined, "host-ports."+k) {
			t.Errorf("no problem reported for %s; problems:\n%s", k, joined)
		}
	}
}

func TestHostPortsNotAMapping(t *testing.T) {
	a, err := Parse(map[string]any{"title": map[string]any{"en_us": "T"}, "host-ports": []any{"BT_PORT"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.HostPorts) != 0 || len(a.Problems) != 1 {
		t.Fatalf("HostPorts=%v problems=%v", a.HostPorts, a.Problems)
	}
}
