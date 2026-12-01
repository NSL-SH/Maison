package server

// Backups switched off: told at the moment it happens, by whom.
//
// On chris.nsl.sh both destinations were switched off and nobody heard of it until
// the next nightly run failed once per app, and the pre-update backups of four
// automatic updates had already been skipped by then. A settings change that stops
// backups from landing anywhere is the event worth a notice, so it is judged where the
// change is applied: the destinations receiving backups (the set's writers) before and
// after it.
//
// Two incidents (docs/incidents.md):
//   - backup.off — no destination receives backups any more. Critical, open until one
//     does again (here, or on the detector's next pass), or the owner dismisses it.
//   - backup.destination-off:<engine> — one destination stopped while others still
//     receive. A warning that closes after a day: retiring a destination is often
//     deliberate, and a notice that it happened is all it needs.

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/yundera/maison/internal/audit"
	"github.com/yundera/maison/internal/backup"
	"github.com/yundera/maison/internal/incident"
)

const (
	idBackupOff = "backup.off"
	// destinationOffQuiet is how long a backup.destination-off warning stays open.
	destinationOffQuiet = 24 * time.Hour
)

func destinationOffID(engine string) string {
	return incident.KindBackupDestinationOff + ":" + engine
}

// writerIDs is the engines backups go to right now, sorted.
func writerIDs(set *backup.Set) []string {
	if set == nil {
		return nil
	}
	var out []string
	for _, p := range set.Writers() {
		out = append(out, p.ID())
	}
	slices.Sort(out)
	return out
}

// applyBackupChange re-derives where backups go after a user's change to backup.json,
// and reports what that change stopped. ctx carries who made it (audit.With).
func (s *Server) applyBackupChange(ctx context.Context) {
	if s.engines == nil || s.backupConf == nil {
		return
	}
	before := writerIDs(s.engines)
	applyEngineSettings(s.engines, s.backupConf)
	after := writerIDs(s.engines)
	if s.incidents == nil {
		return
	}
	s.reportDestinationsOff(audit.From(ctx), before, after, time.Now())
}

// reportDestinationsOff raises the incidents for writers that went away between before
// and after, and closes the ones a returning writer answers.
func (s *Server) reportDestinationsOff(who audit.Who, before, after []string, now time.Time) {
	for _, id := range after {
		s.incidents.Resolve(destinationOffID(id))
	}
	if len(after) > 0 {
		s.incidents.Resolve(idBackupOff)
	}

	var stopped []string
	for _, id := range before {
		if !slices.Contains(after, id) {
			stopped = append(stopped, id)
		}
	}
	if len(stopped) == 0 {
		return
	}
	who = s.resolveContainer(who)
	by := who.Actor()
	at := now.UTC().Format(time.RFC1123)
	from := who.Source
	if who.Route != "" {
		from += ", " + who.Route
	}
	if who.RemoteAddr != "" {
		from += ", from " + who.RemoteAddr
		if who.Container != "" {
			from += " (" + who.Container + ")"
		}
	}

	if len(after) == 0 {
		s.incidents.Report(incident.Report{
			ID: idBackupOff, Kind: incident.KindBackupOff, Severity: incident.Critical,
			Title: "Backups were switched off",
			Detail: fmt.Sprintf("No destination receives backups any more: %s stopped at %s, changed by %s (%s).\n\n"+
				"Nightly backups, the backup taken before each app update, and the archive kept when an app is "+
				"uninstalled now have nowhere to go. If this was not you, check who can reach this dashboard. "+
				"To turn backups back on, open Settings → Backups and switch a destination back on.",
				strings.Join(stopped, ", "), at, by, from),
			Args: map[string]string{"by": by, "at": at, "engines": strings.Join(stopped, ", ")},
		})
		return
	}
	for _, id := range stopped {
		s.incidents.Report(incident.Report{
			ID: destinationOffID(id), Kind: incident.KindBackupDestinationOff, Severity: incident.Warning,
			Title: fmt.Sprintf("The backup destination %s was switched off", id),
			Detail: fmt.Sprintf("%s stopped receiving backups at %s, changed by %s (%s). Backups still go to %s.\n\n"+
				"If this was not you, open Settings → Backups and switch it back on. This notice closes by itself after a day.",
				id, at, by, from, strings.Join(after, ", ")),
			Args: map[string]string{"engine": id, "by": by, "at": at},
		})
	}
}

// checkBackupOff is the detector's half: it closes what a writer returning by any route
// answers (an engine reinstalled, a rescan), and the destination-off warnings once
// their day is up.
func (s *Server) checkBackupOff(now time.Time) {
	writers := writerIDs(s.engines)
	for _, inc := range s.incidents.Snapshot().Open {
		switch inc.Kind {
		case incident.KindBackupOff:
			if len(writers) > 0 {
				s.incidents.Resolve(inc.ID)
			}
		case incident.KindBackupDestinationOff:
			id := strings.TrimPrefix(inc.ID, incident.KindBackupDestinationOff+":")
			if slices.Contains(writers, id) || now.Sub(inc.Since) >= destinationOffQuiet {
				s.incidents.Resolve(inc.ID)
			}
		}
	}
}

// resolveContainer fills in the name of the container that holds who's remote address,
// when it is not already known and Docker can say. Failures are logged, not returned:
// a missing name never blocks the record or the notice it would have decorated.
//
// The answer is kept for a minute: one save asks twice (its audit entry, then the
// incident it may raise), and an address does not change hands that fast.
func (s *Server) resolveContainer(who audit.Who) audit.Who {
	if who.Container != "" || who.RemoteAddr == "" || s.dx == nil {
		return who
	}
	if name, ok := containerNames.get(who.RemoteAddr); ok {
		who.Container = name
		return who
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	name, err := s.dx.ContainerNameByIP(ctx, who.RemoteAddr)
	if err != nil {
		log.Printf("audit: resolving %s to a container: %v", who.RemoteAddr, err)
		return who
	}
	containerNames.put(who.RemoteAddr, name)
	who.Container = name
	return who
}

// containerNames caches address → container name for resolveContainer.
var containerNames = &nameCache{m: map[string]cachedName{}}

type cachedName struct {
	name string
	at   time.Time
}

type nameCache struct {
	mu sync.Mutex
	m  map[string]cachedName
}

const containerNameTTL = time.Minute

func (c *nameCache) get(ip string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[ip]
	if !ok || time.Since(e.at) > containerNameTTL {
		return "", false
	}
	return e.name, true
}

func (c *nameCache) put(ip, name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.m {
		if time.Since(e.at) > containerNameTTL {
			delete(c.m, k)
		}
	}
	c.m[ip] = cachedName{name: name, at: time.Now()}
}
