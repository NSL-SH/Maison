package server

import "testing"

// A healthcheck probe or an engine verb is an exec inside a running container: nothing
// the app list shows moves. Everything else — a container starting, dying, being
// removed, changing health, running out of memory — may.
func TestOnlyEventsThatCanChangeAnAppRebuildTheList(t *testing.T) {
	for action, want := range map[string]bool{
		"exec_create: /bin/sh -c curl -fs localhost/health": false,
		"exec_start: /bin/sh -c curl -fs localhost/health":  false,
		"exec_die":                 false,
		"start":                    true,
		"die":                      true,
		"stop":                     true,
		"destroy":                  true,
		"create":                   true,
		"oom":                      true,
		"health_status: unhealthy": true,
		"health_status: healthy":   true,
		"rename":                   true,
		"update":                   true,
	} {
		if got := changesApps(action); got != want {
			t.Errorf("changesApps(%q) = %v, want %v", action, got, want)
		}
	}
}
