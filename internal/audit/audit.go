// Package audit keeps a durable record of who changed Maison's settings.
//
// Why it exists: on a customer box both backup destinations were switched off and
// nobody could say by whom. backup.json had only its mtime, the API logged nothing,
// and `docker logs` went with the container when it was recreated. This file is the
// answer to "who, when, what, from where" that was missing that day.
//
// One JSON object per line in audit.jsonl in Maison's state directory, which survives
// a container recreate. The file is rotated by size, never by age: settings writes are
// rare (a handful a month), so a few MiB is years of history, and an age cut-off is
// exactly what would have lost the evidence on a box nobody looked at for a while.
package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Source is the path a write came in by.
const (
	SourceHTTP    = "http"         // the dashboard API (/api), through the gate or not
	SourceAdmin   = "admin-socket" // the maison CLI, over the admin unix socket
	SourceStartup = "startup"      // Maison itself, while booting (migrations, adoptions)
	SourceSystem  = "system"       // Maison itself, at run time, with no request behind it
)

// Who describes the origin of a write. Everything here is evidence, not
// authentication: only User/Email/Groups/Method with Verified set came from the gate's
// signed assertion. ClaimedUser is a forward-auth header any container on the network
// could have set, kept because "someone claimed to be X" is still worth knowing.
type Who struct {
	Source string `json:"source"`
	// Route is "PUT /api/backup/config", "POST /backup/engines/kopia/approve", or a
	// short name of the startup step.
	Route string `json:"route,omitempty"`

	Verified bool     `json:"verified"`
	User     string   `json:"user,omitempty"`
	Email    string   `json:"email,omitempty"`
	Groups   []string `json:"groups,omitempty"`
	Method   string   `json:"method,omitempty"` // oidc | password | oauth, from the gate
	// ClaimedUser is Remote-User / X-Forwarded-User when no assertion verified it.
	ClaimedUser string `json:"claimed_user,omitempty"`

	// RemoteAddr is the peer's address as Maison saw it: the gate's own container for
	// a request that came through it, the calling container for one that did not.
	RemoteAddr string `json:"remote_addr,omitempty"`
	// Container is the name of the container RemoteAddr belongs to, looked up in
	// Docker when the entry is written. Empty when the lookup failed or the peer is
	// not a container.
	Container string `json:"container,omitempty"`
	// ForwardedFor is X-Forwarded-For as received. Set by the gate for real browsers;
	// unverified, any caller can send one.
	ForwardedFor string `json:"forwarded_for,omitempty"`
	UserAgent    string `json:"user_agent,omitempty"`
	Origin       string `json:"origin,omitempty"`
	Referer      string `json:"referer,omitempty"`
}

// Describe is the one-line "by whom, from where" used in the log line.
func (w Who) Describe() string {
	by := w.Actor()
	if w.Verified && w.Method != "" {
		by += " (" + w.Method + ")"
	}
	from := w.Source
	if w.RemoteAddr != "" {
		from += " " + w.RemoteAddr
	}
	if w.Container != "" {
		from += " (" + w.Container + ")"
	}
	return by + " via " + from
}

// Actor is who made the change, in a few words for a notification: the verified user,
// an unverified claim marked as such, the CLI, or Maison itself.
func (w Who) Actor() string {
	switch {
	case w.Verified && w.User != "":
		return w.User
	case w.ClaimedUser != "":
		return "unverified claim " + w.ClaimedUser
	case w.Source == SourceStartup || w.Source == SourceSystem:
		return "maison"
	case w.Source == SourceAdmin:
		return "the maison CLI"
	}
	if w.Container != "" {
		return "an unauthenticated caller (" + w.Container + ")"
	}
	return "an unauthenticated caller"
}

type ctxKey struct{}

// With returns ctx carrying w.
func With(ctx context.Context, w Who) context.Context {
	return context.WithValue(ctx, ctxKey{}, w)
}

// From returns the Who ctx carries. A context with none is a write nobody attributed:
// reported as SourceSystem with no route, rather than dropped, so a writer someone
// forgot to wire still leaves a trace — and the empty route says which one it was not.
func From(ctx context.Context) Who {
	if ctx != nil {
		if w, ok := ctx.Value(ctxKey{}).(Who); ok {
			return w
		}
	}
	return Who{Source: SourceSystem}
}

// Change is one field that differs, by its dotted JSON path.
type Change struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

// Entry is one line of the file.
type Entry struct {
	At time.Time `json:"at"`
	// Store names the settings document: "backup" (backup.json) today.
	Store   string   `json:"store"`
	Who     Who      `json:"who"`
	Changes []Change `json:"changes"`
}

// Redacted replaces the value of a secret field on both sides of a change, so the
// file records that it changed without recording what to.
const Redacted = "(redacted)"

// Diff compares two documents through their JSON form and returns what differs, sorted
// by path. Going through JSON means a field added to a settings type later is covered
// without anyone remembering this function, and the paths match what the API and the
// file on disk show.
//
// Objects present on both sides are compared field by field. A field or object present
// on only one side is ONE change at that path, carrying its whole value: absent is not
// the same as zero here — an engine's `enabled` is a pointer whose absence means
// "inherit" and whose false means "off", which is exactly the change this trail exists
// to catch. Values under a name that looks secret are redacted, at any depth.
func Diff(before, after any) ([]Change, error) {
	b, err := decode(before)
	if err != nil {
		return nil, err
	}
	a, err := decode(after)
	if err != nil {
		return nil, err
	}
	var out []Change
	diffValue("", b, a, true, true, &out)
	sort.Slice(out, func(i, j int) bool { return out[i].Field < out[j].Field })
	return out, nil
}

func decode(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// diffValue appends the changes between bv and av at path; bok/aok say whether each
// side has the value at all.
func diffValue(path string, bv, av any, bok, aok bool, out *[]Change) {
	bm, bIsMap := bv.(map[string]any)
	am, aIsMap := av.(map[string]any)
	if bok && aok && bIsMap && aIsMap {
		keys := make(map[string]struct{}, len(bm)+len(am))
		for k := range bm {
			keys[k] = struct{}{}
		}
		for k := range am {
			keys[k] = struct{}{}
		}
		for k := range keys {
			p := k
			if path != "" {
				p = path + "." + k
			}
			bvk, bk := bm[k]
			avk, ak := am[k]
			diffValue(p, bvk, avk, bk, ak, out)
		}
		return
	}
	if bok && aok && jsonEqual(bv, av) {
		return
	}
	c := Change{Field: path}
	if bok {
		c.Before = redact(path, bv)
	}
	if aok {
		c.After = redact(path, av)
	}
	*out = append(*out, c)
}

// redact returns v with every secret-looking value replaced, v itself included when
// path names a secret.
func redact(path string, v any) any {
	if path != "" && secretField(path) {
		return Redacted
	}
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	cp := make(map[string]any, len(m))
	for k, x := range m {
		p := k
		if path != "" {
			p = path + "." + k
		}
		cp[k] = redact(p, x)
	}
	return cp
}

func jsonEqual(a, b any) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}

// secretField reports whether the last segment of path names a secret. By name, so it
// errs on the side of redacting: a missed secret in a file kept for years is worse
// than a redacted value someone has to look up.
func secretField(path string) bool {
	last := strings.ToLower(path[strings.LastIndex(path, ".")+1:])
	for _, s := range []string{"password", "passwd", "secret", "token", "passphrase", "private", "credential"} {
		if strings.Contains(last, s) {
			return true
		}
	}
	return last == "key" || strings.HasSuffix(last, "_key") || strings.HasSuffix(last, "apikey")
}

// Defaults for the file's size. 4 MiB × (1 + 4 rotated) is about 20 MiB at most, and
// at a typical entry of under 1 KiB, tens of thousands of changes.
const (
	DefaultMaxBytes = 4 << 20
	DefaultKeep     = 4
)

// Log appends entries to one file, rotating it by size.
type Log struct {
	path     string
	maxBytes int64
	keep     int
	mu       sync.Mutex
}

// Open returns a log at path (audit.jsonl, rotated to audit.jsonl.1 … .keep).
// Nothing is opened until the first write: a box that never changes a setting has no
// file, and an unwritable state directory fails that write, not the boot.
func Open(path string) *Log {
	return &Log{path: path, maxBytes: DefaultMaxBytes, keep: DefaultKeep}
}

// Path is the current file.
func (l *Log) Path() string { return l.path }

// Append writes e as one line. A failure is returned for the caller to log; it never
// blocks the write it describes — losing the record is bad, refusing the user's change
// because the record could not be written would be worse.
func (l *Log) Append(e Entry) error {
	if l == nil {
		return nil
	}
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
		return err
	}
	if fi, err := os.Stat(l.path); err == nil && fi.Size()+int64(len(line)) > l.maxBytes {
		l.rotate()
	}
	// 0600: the file names users and their addresses.
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(line)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

// rotate shifts audit.jsonl → .1 → .2 …, dropping the oldest. The caller holds l.mu.
func (l *Log) rotate() {
	_ = os.Remove(fmt.Sprintf("%s.%d", l.path, l.keep))
	for i := l.keep - 1; i >= 1; i-- {
		_ = os.Rename(fmt.Sprintf("%s.%d", l.path, i), fmt.Sprintf("%s.%d", l.path, i+1))
	}
	if err := os.Rename(l.path, l.path+".1"); err != nil {
		log.Printf("audit: rotating %s: %v", l.path, err)
	}
}

// Read returns the newest entries first, up to limit (all when limit <= 0), for store
// when non-empty. It reads the current file and the rotated ones in order, so history
// does not look shorter just after a rotation.
func (l *Log) Read(store string, limit int) ([]Entry, error) {
	if l == nil {
		return nil, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Entry
	files := []string{l.path}
	for i := 1; i <= l.keep; i++ {
		files = append(files, fmt.Sprintf("%s.%d", l.path, i))
	}
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return out, err
		}
		lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			if lines[i] == "" {
				continue
			}
			var e Entry
			if json.Unmarshal([]byte(lines[i]), &e) != nil {
				continue // a torn last line from a crash; the rest is still good
			}
			if store != "" && e.Store != store {
				continue
			}
			out = append(out, e)
			if limit > 0 && len(out) >= limit {
				return out, nil
			}
		}
	}
	return out, nil
}

// Summary renders changes as "a: x→y, b: x→y" for the log line.
func Summary(changes []Change) string {
	parts := make([]string, 0, len(changes))
	for _, c := range changes {
		parts = append(parts, fmt.Sprintf("%s %s→%s", c.Field, short(c.Before), short(c.After)))
	}
	return strings.Join(parts, ", ")
}

func short(v any) string {
	if v == nil {
		return "∅"
	}
	b, _ := json.Marshal(v)
	s := string(b)
	if len(s) > 60 {
		s = s[:57] + "..."
	}
	return s
}
