package server

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// GET /status/os: the host's OS-update state, for an uptime monitor.
//
// The deployment's nightly self-check writes it (mesh-router-template-root,
// ensure-os-up-to-date.sh) to the file OS_STATUS_FILE names: whether Docker has
// shipped a major newer than the one the template holds, whether the box is
// behind on a patch of its own major, whether Debian has a new stable. Maison
// only relays it. An operator watches one box with a plain HTTP JSON check
// (Uptime Kuma: state == "ok") and hears about a stale pin before the fleet
// falls out of Docker's security support. Yundera Trello #1122.
//
// No login: the monitor has none, so the gate lets this one path through
// (ALLOWED_PATHS=status/os). That is why the answer is two fields and nothing
// else: a word from a fixed list and a timestamp. No versions, no hostnames, no
// free text from the file — every box answers on this path, and the template it
// runs is public anyway.
//
// The answer is always 200 with a JSON body, so the monitor's message is the state
// itself ("stale", "new-major,patch-lag") rather than an HTTP error.

const osStatusMaxAge = 36 * time.Hour

// osStatusWords are the states the self-check writes. "ok" alone means nothing to
// do; any other word is a reason to look. A file naming anything else is reported
// as "unknown" rather than relayed.
var osStatusWords = map[string]bool{
	"ok":         true,
	"new-major":  true, // Docker (engine or compose) has a major newer than the pin
	"patch-lag":  true, // a patch of the pinned major is out and still not installed
	"new-debian": true, // Debian stable is a newer release than the host's
	"off":        true, // MESH_OS_UPDATES=off: the owner patches the box
	"unmanaged":  true, // not Debian: updates are left to the distro
}

// osStatusNow is the clock, swapped in tests.
var osStatusNow = time.Now

type osStatus struct {
	State     string `json:"state"`
	CheckedAt string `json:"checked_at,omitempty"`
}

func (s *Server) handleOSStatus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, readOSStatus(s.cfg.OSStatusFile, osStatusNow()))
}

// readOSStatus turns the self-check's file into the public answer:
//   - "unknown": no file, unreadable, not JSON, or a state off the list;
//   - "stale": the last check is older than osStatusMaxAge (or has no valid time),
//     so the nightly run has stopped on this box — itself worth an alert;
//   - otherwise the file's state, re-joined from the words it is allowed to say.
func readOSStatus(path string, now time.Time) osStatus {
	f, err := os.Open(path)
	if err != nil {
		return osStatus{State: "unknown"}
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return osStatus{State: "unknown"}
	}
	var in struct {
		State     string `json:"state"`
		CheckedAt string `json:"checked_at"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return osStatus{State: "unknown"}
	}

	var words []string
	for _, w := range strings.Split(in.State, ",") {
		w = strings.TrimSpace(w)
		if !osStatusWords[w] {
			return osStatus{State: "unknown"}
		}
		words = append(words, w)
	}

	at, err := time.Parse(time.RFC3339, strings.TrimSpace(in.CheckedAt))
	if err != nil {
		return osStatus{State: "stale"}
	}
	out := osStatus{CheckedAt: at.UTC().Format(time.RFC3339)}
	if now.Sub(at) > osStatusMaxAge {
		out.State = "stale"
		return out
	}
	out.State = strings.Join(words, ",")
	return out
}
