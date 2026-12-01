package server

// The audit trail of settings writes: who changed what, when, and from where.
//
// Born of a box whose backups were switched off with no way to tell by whom. Every
// write to backup.json, from every route, goes through backupconfig.Store, which hands
// the before and after documents and the writer's context to auditBackupWrite here.
// The context carries an audit.Who, attached once per request by requireGate (/api)
// or adminWho (the admin socket), and by the startup steps themselves.

import (
	"context"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/yundera/maison/internal/audit"
	"github.com/yundera/maison/internal/backupconfig"
	"github.com/yundera/maison/internal/gateauth"
)

// httpWho describes an /api request. id is the gate's verified identity, nil when the
// gate's key is not configured — then only an unverified forward-auth header is left,
// recorded as a claim.
func httpWho(r *http.Request, id *gateauth.Identity) audit.Who {
	w := audit.Who{
		Source:       audit.SourceHTTP,
		Route:        r.Method + " " + r.URL.Path,
		RemoteAddr:   remoteIP(r.RemoteAddr),
		ForwardedFor: r.Header.Get("X-Forwarded-For"),
		UserAgent:    r.Header.Get("User-Agent"),
		Origin:       r.Header.Get("Origin"),
		Referer:      r.Header.Get("Referer"),
	}
	if id != nil {
		w.Verified = true
		w.User, w.Email, w.Groups, w.Method = id.User, id.Email, id.Groups, id.Method
		return w
	}
	for _, h := range []string{"Remote-User", "X-Forwarded-User"} {
		if v := strings.TrimSpace(r.Header.Get(h)); v != "" {
			w.ClaimedUser = v
			break
		}
	}
	return w
}

// adminWho marks every admin-socket request as the maison CLI's. The socket is a 0600
// unix socket inside Maison's container: whoever reached it has a root shell on the
// box, and there is no peer address to record.
func (s *Server) adminWho(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who := audit.Who{Source: audit.SourceAdmin, Route: r.Method + " " + r.URL.Path}
		next.ServeHTTP(w, r.WithContext(audit.With(r.Context(), who)))
	})
}

// remoteIP strips the port from a RemoteAddr.
func remoteIP(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

// auditBackupWrite is backupconfig.Store's observer. A write that changed nothing (the
// page saving what it loaded) is not recorded: the trail is for changes.
//
// It runs under the store's lock, and resolving the caller's container is a Docker
// call — bounded to two seconds, and settings writes are rare.
func (s *Server) auditBackupWrite(ctx context.Context, before, after backupconfig.Config) {
	s.recordSettingsChange(ctx, "backup", before, after)
}

// recordSettingsChange diffs, attributes, logs and appends one change to store.
func (s *Server) recordSettingsChange(ctx context.Context, store string, before, after any) {
	changes, err := audit.Diff(before, after)
	if err != nil {
		log.Printf("audit: %s: diff: %v", store, err)
		return
	}
	if len(changes) == 0 {
		return
	}
	who := s.resolveContainer(audit.From(ctx))
	log.Printf("audit: %s settings changed by %s: %s", store, who.Describe(), audit.Summary(changes))
	if err := s.audit.Append(audit.Entry{At: time.Now().UTC(), Store: store, Who: who, Changes: changes}); err != nil {
		log.Printf("audit: could not record the change in %s: %v", s.audit.Path(), err)
	}
}

// resolveContainer fills in the name of the container that holds who's remote address,
// when it is not already known and Docker can say. Failures are logged, not returned:
// a missing name never blocks the record it would have decorated.
//
// The answer is kept for a minute: the settings page saves on every click, the write
// waits on this under the store's lock, and an address does not change hands that fast.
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
