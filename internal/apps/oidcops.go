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

// ErrOIDCOff is an operation on an app whose single sign-on the owner turned off
// (oidcprov.OffFile): there is no client to re-sync, rotate or type in until it is
// turned on again.
var ErrOIDCOff = errors.New("single sign-on is off for this app: turn it on first")

// ErrOIDCLive is a removal of the client an app is signing in with right now. That
// is what "off" is for; a bare removal would leave the app pointing at a dead
// client until its next up registered a new one anyway.
var ErrOIDCLive = errors.New("this is the client the app signs in with: turn single sign-on off for the app instead")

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
	// Off says the owner turned single sign-on off for the app: it gets no client
	// and no OIDC_* until it is turned on again.
	Off bool `json:"sso_off"`
	// Stale says Maison holds a registration the app does not sign in with: one
	// left by an off switch whose DELETE the provider did not take, or one at a
	// provider the setting no longer names. Remove client retries its deletion.
	Stale bool `json:"stale_client,omitempty"`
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
	// Warning is something that did not go as it should without failing the
	// operation: the provider refusing the DELETE of a client being retired.
	Warning string `json:"warning,omitempty"`
}

// oidcTarget is an installed app that declares an oidc block, read the way an up
// reads it: its merged compose files, its .env, its remembered registration.
type oidcTarget struct {
	dir   string
	name  string
	app   oidcprov.App
	env   map[string]string
	state *oidcprov.State
	off   bool
}

// stale reports whether the remembered registration is not the client the app
// signs in with: the app is off, or the box no longer registers at the provider
// that issued it.
func (t *oidcTarget) stale(p oidcprov.Provider) bool {
	if t.state == nil {
		return false
	}
	return t.off || p.Mode != oidcprov.ModeDCR || (t.state.Endpoint != "" && t.state.Endpoint != p.RegistrationEndpoint)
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
			ID:    id,
			URLs:  oidcprov.SplitURLs(env["APP_URLS"]),
			Host:  spec.MainHost,
			Hosts: spec.Hosts,
			Spec:  spec.OIDC,
		},
		env:   env,
		state: st,
		off:   oidcprov.IsOff(dir),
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
			Off:       t.off,
			Stale:     t.stale(p),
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
	if t.off {
		return OIDCOutcome{}, ErrOIDCOff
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
	if t.off {
		return OIDCOutcome{}, ErrOIDCOff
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

// OIDCRemove retries the deletion of a stale client (OIDCApp.Stale): an off
// switch whose DELETE the provider did not take, or a registration at a provider
// the setting no longer names. It sends the RFC 7592 DELETE and forgets the
// registration, and blanks the client id and secret in the app's .env when they are
// that client's. The client an app signs in with right now is refused
// (ErrOIDCLive): turning single sign-on off is how that one goes.
func (r *Registry) OIDCRemove(ctx context.Context, id string) (OIDCOutcome, error) {
	t, err := r.oidcTarget(id)
	if err != nil {
		return OIDCOutcome{}, err
	}
	out := OIDCOutcome{Action: "remove"}
	if t.state == nil {
		return out, nil
	}
	p := r.cfg.OIDCProvider()
	if !t.stale(p) {
		return out, ErrOIDCLive
	}
	r.enter(id)
	defer r.leave(id)
	if err := oidcprov.Delete(ctx, t.state); err != nil {
		return out, err
	}
	out.ClientID = t.state.ClientID
	if err := os.Remove(filepath.Join(t.dir, oidcprov.StateFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return out, err
	}
	if p.Mode != oidcprov.ModeManual && t.env[oidcprov.VarClientID] == t.state.ClientID {
		// Only the deleted client's: in mode manual the id and secret are the
		// operator's, typed in, and another id is another client.
		if err := envinject.EnsureVars(filepath.Join(t.dir, ".env"), map[string]string{oidcprov.VarClientID: "", oidcprov.VarClientSecret: ""}); err != nil {
			return out, err
		}
	}
	r.cfg.ResolveIncident(stackup.OIDCIncidentID(id))
	return out, nil
}

// OIDCOff turns single sign-on off for the app, durably: the opt-out is written
// first (oidcprov.OffFile: every later up leaves the app without a client), the
// client is deleted at the provider (RFC 7592, best effort: a refusal keeps the
// registration, listed as a stale client whose removal can be retried), every
// OIDC_* leaves the app's .env, and a running app is brought up again so it
// restarts without them. What a signed-in user sees then is the app's: its own
// login, or its gate's password, the sessions opened through single sign-on gone.
//
// Deployment-wide OIDC_* in .env.app (a shared client, a gate's) are withheld from
// the app too, on this up and every later one: off means no single sign-on for the
// app at all, not only no client of its own.
func (r *Registry) OIDCOff(ctx context.Context, id string) (OIDCOutcome, error) {
	t, err := r.oidcTarget(id)
	if err != nil {
		return OIDCOutcome{}, err
	}
	r.enter(id)
	defer r.leave(id)
	out := OIDCOutcome{Action: "off"}
	if err := oidcprov.SetOff(t.dir, true); err != nil {
		return out, err
	}
	if t.state != nil {
		out.ClientID = t.state.ClientID
		if err := oidcprov.Delete(ctx, t.state); err != nil {
			log.Printf("%s: oidc: deleting the client of an app turned off: %v", id, err)
			out.Warning = "the provider did not delete the client (" + err.Error() + "); it stays listed as stale, and Remove client tries again"
		} else if err := os.Remove(filepath.Join(t.dir, oidcprov.StateFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return out, err
		}
	}
	keys := stackup.OIDCOffKeys(r.cfg)
	changed := false
	for _, k := range keys {
		if _, ok := t.env[k]; ok {
			changed = true
		}
	}
	if err := envinject.RemoveVars(filepath.Join(t.dir, ".env"), keys...); err != nil {
		return out, err
	}
	r.cfg.ResolveIncident(stackup.OIDCIncidentID(id))
	if changed {
		restarted, err := r.restartIfRunning(ctx, id)
		out.Restarted = restarted
		if err != nil {
			return out, fmt.Errorf("single sign-on is off, but bringing %s up again failed: %w", id, err)
		}
	}
	return out, nil
}

// OIDCOn turns single sign-on back on for the app: the opt-out goes, and the app
// gets its client and variables now, as an up would give them (a new registration
// in mode dcr, a stale one left by the off switch deleted first; the issuer in mode
// manual), and is brought up again when running. In mode none there is nothing to
// register: the opt-out goes, and a running app is brought up again so whatever
// .env.app gives every app reaches it again.
//
// A registration the provider refuses leaves the app on, with the incident an up
// raises; its next up tries again.
func (r *Registry) OIDCOn(ctx context.Context, id string) (OIDCOutcome, error) {
	t, err := r.oidcTarget(id)
	if err != nil {
		return OIDCOutcome{}, err
	}
	r.enter(id)
	defer r.leave(id)
	out := OIDCOutcome{Action: "on"}
	if err := oidcprov.SetOff(t.dir, false); err != nil {
		return out, err
	}
	p := r.cfg.OIDCProvider()
	if !p.Enabled() {
		restarted, err := r.restartIfRunning(ctx, id)
		out.Restarted = restarted
		return out, err
	}
	var prev *oidcprov.State
	if t.state != nil {
		if t.stale(p) {
			if err := oidcprov.Delete(ctx, t.state); err != nil {
				log.Printf("%s: oidc: deleting a stale client: %v", id, err)
			}
			if err := os.Remove(filepath.Join(t.dir, oidcprov.StateFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return out, err
			}
		} else {
			prev = t.state
		}
	}
	res, err := oidcprov.Ensure(ctx, p, t.app, prev, t.env[oidcprov.VarClientSecret])
	if err != nil {
		return out, r.oidcFailed(id, err)
	}
	out.RedirectURIs = res.RedirectURIs
	if res.State == nil {
		// Mode manual: the issuer only. The operator's client id and secret, which
		// the off switch removed, are typed in again on the page.
		return r.oidcCommitVars(ctx, id, t, res.Vars, out)
	}
	out.ClientID = res.State.ClientID
	out.NewClient = prev == nil || prev.ClientID != res.State.ClientID
	return r.oidcCommit(ctx, id, t, res, out)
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
	if t.off {
		return OIDCOutcome{}, ErrOIDCOff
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
	return r.oidcCommitVars(ctx, id, t, res.Vars, out)
}

// oidcCommitVars writes the app's OIDC_*, clears the incident, and brings the app
// up again when they changed.
func (r *Registry) oidcCommitVars(ctx context.Context, id string, t *oidcTarget, vars map[string]string, out OIDCOutcome) (OIDCOutcome, error) {
	changed := false
	for k, v := range vars {
		if cur, ok := t.env[k]; !ok || cur != v {
			changed = true
		}
	}
	out.SecretChanged = vars[oidcprov.VarClientSecret] != t.env[oidcprov.VarClientSecret]
	if err := envinject.EnsureVars(filepath.Join(t.dir, ".env"), vars); err != nil {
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
	if r.restartHook != nil {
		return r.restartHook(ctx, id)
	}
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
