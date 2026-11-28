package apps

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/yundera/maison/internal/envinject"
	"github.com/yundera/maison/internal/oidcprov"
	"github.com/yundera/maison/internal/stackup"
)

// THE SSO SETTINGS PAGE'S OPERATIONS
//
// An up keeps an app's OIDC client current on its own (stackup.ensureOIDC). These
// are the owner's levers for when that is not enough — a provider that lost the
// client, a secret that leaked, a client to retire — run on one app, now, with the
// same code an up uses (internal/oidcprov), the same state file and the same
// app.oidc incident.

// ErrOIDCMode is an operation the box's oidc mode does not allow: a re-sync or a
// rotation with no registration endpoint (manual, none), a client id typed in on a
// box that registers its own (dcr).
var ErrOIDCMode = errors.New("not available in the box's single sign-on mode")

// ErrOIDCInput is a client id or secret the operator typed that cannot be stored.
var ErrOIDCInput = errors.New("invalid client id or secret")

type oidcInputError string

func (e oidcInputError) Error() string { return string(e) }
func (oidcInputError) Is(t error) bool { return t == ErrOIDCInput }

// OIDCApp is one row of the SSO page's apps table: an installed app that declares
// an oidc block, and what is known of its client. Nothing secret.
type OIDCApp struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// ClientID is the client id in the app's .env.
	ClientID string `json:"client_id,omitempty"`
	// RedirectURIs is how many redirect URIs the app's metadata has.
	RedirectURIs int `json:"redirect_uris"`
	// Registered says Maison holds a registration for it (<appDir>/.oidc.json).
	Registered bool `json:"registered"`
	// LastSync is when the provider last accepted the client's registration: the
	// state file is written only then.
	LastSync *time.Time `json:"last_sync,omitempty"`
	// HasSecret says the app's .env holds a client secret (never the secret).
	HasSecret bool `json:"has_secret"`
	// Problem says why there is no metadata to register (no address, no callback).
	Problem string `json:"problem,omitempty"`
}

// OIDCOutcome is what an operation did, for the page to report.
type OIDCOutcome struct {
	Action   string `json:"action"`
	ClientID string `json:"client_id,omitempty"`
	// NewClient says the provider issued a new client (a POST), not an update.
	NewClient bool `json:"new_client,omitempty"`
	// SecretChanged says the app's client secret is a new one.
	SecretChanged bool `json:"secret_changed,omitempty"`
	// Restarted says the app was brought up again to pick up its new variables.
	Restarted bool `json:"restarted,omitempty"`
	// RedirectURIs are the redirect URIs the provider holds for the client.
	RedirectURIs []string `json:"redirect_uris,omitempty"`
}

// oidcTarget is an installed app that declares an oidc block, read the way an up
// reads it: its merged compose files, its .env, its remembered registration.
type oidcTarget struct {
	dir   string
	name  string
	app   oidcprov.App
	env   map[string]string
	state *oidcprov.State
}

func (r *Registry) oidcTarget(id string) (*oidcTarget, error) {
	if !projectRe.MatchString(id) || !r.isManaged(id) {
		return nil, os.ErrNotExist
	}
	dir := filepath.Join(r.cfg.AppsDir(), id)
	spec := stackup.Load(r.composeFiles(dir))
	if spec.OIDC == nil {
		return nil, os.ErrNotExist
	}
	raw, _ := os.ReadFile(filepath.Join(dir, ".env"))
	env := envinject.EnvFileVars(raw)
	st, err := oidcprov.LoadState(dir)
	if err != nil {
		log.Printf("%s: oidc: %v", id, err)
		st = nil
	}
	name := id
	if _, ca, err := r.mergedApp(id); err == nil && ca != nil {
		if t := ca.Title.Value(); t != "" {
			name = t
		}
	}
	return &oidcTarget{
		dir:  dir,
		name: name,
		app: oidcprov.App{
			ID:   id,
			URLs: oidcprov.SplitURLs(env["APP_URLS"]),
			Host: spec.MainHost,
			Spec: spec.OIDC,
		},
		env:   env,
		state: st,
	}, nil
}

// OIDCApps lists the installed apps that declare an oidc block, by id.
func (r *Registry) OIDCApps() []OIDCApp {
	p := r.cfg.OIDCProvider()
	var out []OIDCApp
	for _, id := range r.managedDirs() {
		t, err := r.oidcTarget(id)
		if err != nil {
			continue
		}
		row := OIDCApp{
			ID:        id,
			Name:      t.name,
			ClientID:  t.env[oidcprov.VarClientID],
			HasSecret: t.env[oidcprov.VarClientSecret] != "",
		}
		if t.state != nil {
			row.Registered = true
			if fi, err := os.Stat(filepath.Join(t.dir, oidcprov.StateFile)); err == nil {
				at := fi.ModTime().UTC()
				row.LastSync = &at
			}
		}
		if m, err := oidcprov.BuildMetadata(p, t.app); err != nil {
			row.Problem = err.Error()
		} else {
			row.RedirectURIs = len(m.RedirectURIs)
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// OIDCResync brings the app's client at the provider in line now: an RFC 7592 PUT
// of its metadata even when nothing changed, or a new registration when the
// provider lost the client (401/404), the app lost its secret, or there was none.
// The app is brought up again only when its variables changed and it is running.
func (r *Registry) OIDCResync(ctx context.Context, id string) (OIDCOutcome, error) {
	p := r.cfg.OIDCProvider()
	if p.Mode != oidcprov.ModeDCR {
		return OIDCOutcome{}, ErrOIDCMode
	}
	t, err := r.oidcTarget(id)
	if err != nil {
		return OIDCOutcome{}, err
	}
	r.enter(id)
	defer r.leave(id)
	var forced *oidcprov.State
	if t.state != nil {
		c := *t.state
		c.MetadataHash = "" // a change as far as Ensure can tell: it sends the PUT
		forced = &c
	}
	res, err := oidcprov.Ensure(ctx, p, t.app, forced, t.env[oidcprov.VarClientSecret])
	if err != nil {
		return OIDCOutcome{}, r.oidcFailed(id, err)
	}
	out := OIDCOutcome{
		Action:       "resync",
		ClientID:     res.State.ClientID,
		NewClient:    t.state == nil || t.state.ClientID != res.State.ClientID || t.state.RegistrationClientURI != res.State.RegistrationClientURI,
		RedirectURIs: res.RedirectURIs,
	}
	return r.oidcCommit(ctx, id, t, res, out)
}

// OIDCRotate gives the app a new client secret: a new registration, its secret
// written to the app's .env, the app brought up again, and the old client deleted.
//
// The new client is registered before the old one goes, so a provider that refuses
// the registration leaves the app signing in as before. A provider that refuses it
// as a conflict (409: one client per name) gets the old client deleted first.
func (r *Registry) OIDCRotate(ctx context.Context, id string) (OIDCOutcome, error) {
	p := r.cfg.OIDCProvider()
	if p.Mode != oidcprov.ModeDCR {
		return OIDCOutcome{}, ErrOIDCMode
	}
	t, err := r.oidcTarget(id)
	if err != nil {
		return OIDCOutcome{}, err
	}
	r.enter(id)
	defer r.leave(id)
	deleted := false
	res, err := oidcprov.Ensure(ctx, p, t.app, nil, "")
	var pe *oidcprov.Error
	if errors.As(err, &pe) && pe.Status == 409 && t.state != nil {
		if derr := oidcprov.Delete(ctx, t.state); derr != nil {
			return OIDCOutcome{}, r.oidcFailed(id, derr)
		}
		deleted = true
		res, err = oidcprov.Ensure(ctx, p, t.app, nil, "")
	}
	if err != nil {
		return OIDCOutcome{}, r.oidcFailed(id, err)
	}
	old := t.state
	sameClient := old != nil && old.ClientID == res.State.ClientID && old.RegistrationClientURI == res.State.RegistrationClientURI
	out := OIDCOutcome{
		Action:       "rotate",
		ClientID:     res.State.ClientID,
		NewClient:    !sameClient,
		RedirectURIs: res.RedirectURIs,
	}
	out, err = r.oidcCommit(ctx, id, t, res, out)
	if err != nil {
		return out, err
	}
	// The old client goes last, and only when it is another one: a provider that
	// re-issues the same client_id for the same name answered the POST with it.
	if old != nil && !deleted && !sameClient {
		if derr := oidcprov.Delete(ctx, old); derr != nil {
			log.Printf("%s: oidc: deleting the previous client: %v", id, derr)
		}
	}
	return out, nil
}

// OIDCRemove deletes the app's client at the provider (RFC 7592 DELETE) and forgets
// it: the state file goes, and the client id and secret are blanked in the app's
// .env. The app is not restarted — it keeps signing in until its next up, and that
// up, while the box still provisions clients, registers a new one.
func (r *Registry) OIDCRemove(ctx context.Context, id string) (OIDCOutcome, error) {
	t, err := r.oidcTarget(id)
	if err != nil {
		return OIDCOutcome{}, err
	}
	r.enter(id)
	defer r.leave(id)
	out := OIDCOutcome{Action: "remove"}
	if t.state != nil {
		if err := oidcprov.Delete(ctx, t.state); err != nil {
			return out, err
		}
		out.ClientID = t.state.ClientID
		if err := os.Remove(filepath.Join(t.dir, oidcprov.StateFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return out, err
		}
	}
	if r.cfg.OIDCProvider().Mode != oidcprov.ModeManual {
		// In mode manual the id and secret are the operator's, typed in: removing a
		// client Maison never registered must not erase them.
		blank := map[string]string{}
		for _, k := range []string{oidcprov.VarClientID, oidcprov.VarClientSecret} {
			if t.env[k] != "" {
				blank[k] = ""
			}
		}
		if len(blank) > 0 {
			if err := envinject.EnsureVars(filepath.Join(t.dir, ".env"), blank); err != nil {
				return out, err
			}
		}
	}
	r.cfg.ResolveIncident(stackup.OIDCIncidentID(id))
	return out, nil
}

// OIDCSetManual stores the client id and secret the operator registered by hand at
// a provider without RFC 7591 (mode manual) in the app's .env — where an up keeps
// them, masked and owner-only like a declared secret — and brings the app up again
// when it is running. An empty secret keeps the one already stored.
func (r *Registry) OIDCSetManual(ctx context.Context, id, clientID, secret string) (OIDCOutcome, error) {
	if r.cfg.OIDCProvider().Mode != oidcprov.ModeManual {
		return OIDCOutcome{}, ErrOIDCMode
	}
	clientID, secret = strings.TrimSpace(clientID), strings.TrimSpace(secret)
	if clientID == "" {
		return OIDCOutcome{}, oidcInputError("the client id is required")
	}
	if strings.ContainsAny(clientID+secret, "\r\n") {
		return OIDCOutcome{}, oidcInputError("the client id and secret must be single lines")
	}
	t, err := r.oidcTarget(id)
	if err != nil {
		return OIDCOutcome{}, err
	}
	if secret == "" {
		secret = t.env[oidcprov.VarClientSecret]
		if secret == "" {
			return OIDCOutcome{}, oidcInputError("the client secret is required")
		}
	}
	r.enter(id)
	defer r.leave(id)
	vars := map[string]string{oidcprov.VarClientID: clientID, oidcprov.VarClientSecret: secret}
	out := OIDCOutcome{Action: "manual", ClientID: clientID, SecretChanged: secret != t.env[oidcprov.VarClientSecret]}
	changed := clientID != t.env[oidcprov.VarClientID] || out.SecretChanged
	if err := envinject.EnsureVars(filepath.Join(t.dir, ".env"), vars); err != nil {
		return out, err
	}
	if changed {
		restarted, err := r.restartIfRunning(ctx, id)
		out.Restarted = restarted
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// oidcCommit persists what Ensure settled on — the registration before the .env,
// as an up does — clears the incident, and brings the app up again when its
// variables changed.
func (r *Registry) oidcCommit(ctx context.Context, id string, t *oidcTarget, res oidcprov.Result, out OIDCOutcome) (OIDCOutcome, error) {
	if err := oidcprov.SaveState(t.dir, res.State); err != nil {
		return out, r.oidcFailed(id, err)
	}
	changed := false
	for k, v := range res.Vars {
		if t.env[k] != v {
			changed = true
		}
	}
	out.SecretChanged = res.Vars[oidcprov.VarClientSecret] != t.env[oidcprov.VarClientSecret]
	if err := envinject.EnsureVars(filepath.Join(t.dir, ".env"), res.Vars); err != nil {
		return out, r.oidcFailed(id, err)
	}
	r.cfg.ResolveIncident(stackup.OIDCIncidentID(id))
	if changed {
		restarted, err := r.restartIfRunning(ctx, id)
		out.Restarted = restarted
		if err != nil {
			return out, fmt.Errorf("the client was updated, but bringing %s up again failed: %w", id, err)
		}
	}
	return out, nil
}

// oidcFailed raises the app's single sign-on incident, as a failed up would, and
// returns err.
func (r *Registry) oidcFailed(id string, err error) error {
	log.Printf("%s: oidc: %v", id, err)
	r.cfg.ReportIncident(stackup.OIDCIncident(id, err))
	return err
}

// restartIfRunning brings a running app up again (stackup.Up: its files rendered
// from the new .env, its containers recreated where the env changed). A stopped
// app is left stopped: it picks the variables up when it is next started.
func (r *Registry) restartIfRunning(ctx context.Context, id string) (bool, error) {
	if r.dx == nil {
		return false, nil
	}
	conts, err := r.containers.get(ctx)
	if err != nil {
		return false, nil
	}
	running := false
	for _, c := range conts {
		if c.Project == id && c.State == "running" {
			running = true
			break
		}
	}
	if !running {
		return false, nil
	}
	if err := r.EnsureStarted(ctx, id); err != nil {
		return false, err
	}
	r.containers.invalidate()
	return true, nil
}
