package routes

import (
	"strings"
	"testing"

	"github.com/yundera/maison/internal/routing"
)

const torrentBase = `services:
  qbittorrent:
    image: lscr.io/linuxserver/qbittorrent:5.0.3
    environment:
      TORRENTING_PORT: ${BT_PORT:-6881}
    expose: ["8080"]
`

// A host port is published on its service whatever the renderer, kept in the
// manifest, and removed exactly when it is no longer to be published.
func TestHostPortsArePublishedAndWithdrawn(t *testing.T) {
	for _, renderer := range []string{routing.Labels, routing.Ports, routing.External} {
		p := Plan{Renderer: renderer, HostPorts: []HostPortPublish{{Service: "qbittorrent", Key: "BT_PORT", TCP: true, UDP: true}}}
		out, err := Sync([]byte(torrentBase), nil, p, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := string(out)
		for _, want := range []string{`"${BT_PORT}:${BT_PORT}/tcp"`, `"${BT_PORT}:${BT_PORT}/udp"`, "ports:${BT_PORT}:${BT_PORT}/udp"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s: missing %s in:\n%s", renderer, want, got)
			}
		}
		// The box lost its public address: the optional port is not in the plan any
		// more, and nothing of it is left behind.
		p.HostPorts = nil
		after, err := Sync([]byte(torrentBase), out, p, nil)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(after), "BT_PORT") {
			t.Errorf("%s: host port survived its withdrawal:\n%s", renderer, after)
		}
	}
}

func TestHostPortsKeepTheOperatorsOverride(t *testing.T) {
	override := "services:\n  qbittorrent:\n    environment:\n      TZ: Europe/Paris\n    ports:\n      - \"8999:8999\"\n"
	p := Plan{Renderer: routing.Labels, HostPorts: []HostPortPublish{{Service: "qbittorrent", Key: "BT_PORT", UDP: true}}}
	out, err := Sync([]byte(torrentBase), []byte(override), p, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	if !strings.Contains(got, `"${BT_PORT}:${BT_PORT}/udp"`) || strings.Contains(got, "/tcp") {
		t.Errorf("want the udp entry only:\n%s", got)
	}
	back, err := Sync([]byte(torrentBase), out, Plan{Renderer: routing.Labels}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"TZ: Europe/Paris", "8999:8999"} {
		if !strings.Contains(string(back), want) {
			t.Errorf("operator's %s lost:\n%s", want, back)
		}
	}
	if strings.Contains(string(back), "BT_PORT") {
		t.Errorf("host port left behind:\n%s", back)
	}
}

func TestHostPortsSkipAMissingService(t *testing.T) {
	p := Plan{Renderer: routing.Labels, HostPorts: []HostPortPublish{{Service: "nope", Key: "BT_PORT", TCP: true}}}
	out, err := Sync([]byte(torrentBase), nil, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "BT_PORT") {
		t.Errorf("published on a service the compose lacks:\n%s", out)
	}
}
