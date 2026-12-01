package stackup

import (
	"context"
	"log"
	"path/filepath"
	"sort"
	"strings"

	"github.com/yundera/maison/internal/appenv"
	"github.com/yundera/maison/internal/composefile"
	"github.com/yundera/maison/internal/config"
	"github.com/yundera/maison/internal/envinject"
	"github.com/yundera/maison/internal/incident"
	"github.com/yundera/maison/internal/oidcprov"
	"github.com/yundera/maison/internal/xcomposeapp"
)

// ensureOIDC gives an app that declares `oidc` its client at the deployment's
// identity provider, and writes OIDC_* into its .env (internal/oidcprov).
//
// It runs on every up, after `variables` and before the setup steps, the seed tree
// and `files`, so everything rendered from the .env sees the values; and it writes
// them on every up, not only when they change: appenv.Sync ran earlier in this same
// up and may have put a deployment-wide OIDC_* from .env.app there, which is a
// gate's, not this app's.
//
// A failure never fails the up. The app comes up with the values it had before
// (prior, the .env as this up found it), and an incident says single sign-on is
// not set up; the next up that succeeds resolves it.
func ensureOIDC(ctx context.Context, cfg config.Config, project, dir string, spec Spec, prior map[string]string) {
	id := oidcIncidentID(project)
	p := cfg.OIDCProvider()
	if spec.OIDC == nil {
		cfg.ResolveIncident(id)
		return
	}
	if oidcprov.IsOff(dir) {
		// The owner turned single sign-on off for this app (the SSO settings page,
		// `maison oidc off`): no client, and no OIDC_* at all — not even the
		// deployment-wide ones appenv.Sync just copied from .env.app, which would
		// sign the app (or its gate) in through a shared client or a registrar.
		stripOIDC(cfg, project, filepath.Join(dir, ".env"))
		cfg.ResolveIncident(id)
		return
	}
	if !p.Enabled() {
		cfg.ResolveIncident(id)
		return
	}
	envPath := filepath.Join(dir, ".env")
	env := envinject.EnvFileVars(readEnvFile(dir))
	prevSecret := prior[oidcprov.VarClientSecret]
	if prevSecret == "" {
		prevSecret = env[oidcprov.VarClientSecret]
	}
	prev, err := oidcprov.LoadState(dir)
	if err != nil {
		// Unreadable: register anew rather than never again.
		log.Printf("%s: oidc: %v — registering a new client", project, err)
		prev = nil
	}
	app := oidcprov.App{
		ID:    project,
		URLs:  oidcprov.SplitURLs(env["APP_URLS"]),
		Host:  spec.MainHost,
		Hosts: spec.Hosts,
		Spec:  spec.OIDC,
	}
	r, err := oidcprov.Ensure(ctx, p, app, prev, prevSecret)
	if err == nil && r.State != nil && (r.Changed || prev == nil) {
		// The registration before the .env: a state that lags the .env names a
		// client whose secret is gone, which Ensure detects (the secret's hash) and
		// repairs; the other way round it would not.
		err = oidcprov.SaveState(dir, r.State)
	}
	if err == nil {
		vars := r.Vars
		if p.Mode == oidcprov.ModeManual {
			// The client id and secret are the operator's, typed in the env editor:
			// put them back over anything appenv.Sync wrote in their place.
			for _, k := range []string{oidcprov.VarClientID, oidcprov.VarClientSecret} {
				if v := prior[k]; v != "" {
					vars[k] = v
				}
			}
		}
		err = envinject.EnsureVars(envPath, vars)
	}
	if err == nil && p.InternalIssuer == "" && env[oidcprov.VarInternalIssuer] != "" &&
		appenv.Load(cfg)[oidcprov.VarInternalIssuer] == "" {
		// The provider has no internal address (any more): one left from before
		// would send the app's back channel to a provider it no longer uses. One the
		// deployment hands every app through .env.app is not Maison's to remove.
		err = envinject.RemoveVars(envPath, oidcprov.VarInternalIssuer)
	}
	if err != nil {
		log.Printf("%s: oidc: %v", project, err)
		cfg.ReportIncident(oidcIncident(project, err))
		restorePriorOIDC(envPath, prior)
		return
	}
	cfg.ResolveIncident(id)
}

// ownedVars are the variables Maison writes for an oidc block: the four every
// provisioned app gets (oidcprov.Vars), and the provider's internal issuer when it
// has one.
var ownedVars = append(append([]string(nil), oidcprov.Vars...), oidcprov.VarInternalIssuer)

// stripOIDC removes the single sign-on variables from the app's .env (OIDCOffKeys).
func stripOIDC(cfg config.Config, project, envPath string) {
	if err := envinject.RemoveVars(envPath, OIDCOffKeys(cfg)...); err != nil {
		log.Printf("%s: oidc: removing the variables of an app with single sign-on off: %v", project, err)
	}
}

// OIDCOffKeys are the variables an app whose single sign-on is off does not get:
// the ones Maison writes for an oidc block (ownedVars), and every OIDC_* the
// deployment's .env.app hands every app (a shared client, a registrar's address),
// which appenv.Sync copies in on each up. An OIDC_* the operator wrote into the
// app's own .env by hand, and that .env.app does not set, is theirs and stays.
func OIDCOffKeys(cfg config.Config) []string {
	keys := append([]string(nil), ownedVars...)
	seen := map[string]bool{}
	for _, k := range keys {
		seen[k] = true
	}
	var shared []string
	for k := range appenv.Load(cfg) {
		if strings.HasPrefix(k, "OIDC_") && !seen[k] {
			shared = append(shared, k)
		}
	}
	sort.Strings(shared)
	return append(keys, shared...)
}

// restorePriorOIDC puts back the OIDC_* values the app had before this up, over
// whatever appenv.Sync wrote in their place.
func restorePriorOIDC(envPath string, prior map[string]string) {
	keep := map[string]string{}
	for _, k := range ownedVars {
		if v := prior[k]; v != "" {
			keep[k] = v
		}
	}
	if len(keep) == 0 {
		return
	}
	if err := envinject.EnsureVars(envPath, keep); err != nil {
		log.Printf("oidc: restoring the previous values: %v", err)
	}
}

func oidcIncidentID(project string) string { return incident.KindAppOIDC + ":" + project }

// oidcIncident is single sign-on that could not be set up for an app that asks for
// it. A warning: the app runs, and its own login still works.
func oidcIncident(project string, err error) incident.Report {
	return incident.Report{
		ID:       oidcIncidentID(project),
		Kind:     incident.KindAppOIDC,
		Severity: incident.Warning,
		Title:    "Single sign-on is not set up for " + project,
		Detail: project + " is running, but its client at the box's identity provider could not be registered or updated:\n" +
			err.Error() + "\n\nThe app keeps its previous sign-on settings, if it had any. Restarting it tries again.",
		Args: map[string]string{"app": project},
	}
}

// mainHost is the host name the app's main service is reached at on its networks:
// its container_name as the last compose file to set one says, else its service
// name. "" when the files do not say which service is the main one. hosts are the
// names every service is reached at, merged the same way.
func mainHost(fs []*composefile.File, ca *xcomposeapp.App) (host string, hosts []string) {
	if len(fs) == 0 {
		return "", nil
	}
	merged := &composefile.File{Services: map[string]composefile.Service{}}
	for _, f := range fs {
		for name, svc := range f.Services {
			cur := merged.Services[name]
			if svc.ContainerName != "" {
				cur.ContainerName = svc.ContainerName
			}
			merged.Services[name] = cur
		}
	}
	_, host = merged.MainService(ca)
	return host, merged.Hosts()
}

// OIDCIncidentID is the id of the app's single sign-on incident, for the SSO
// settings page's actions, which raise and clear the same one an up does.
func OIDCIncidentID(project string) string { return oidcIncidentID(project) }

// OIDCIncident is the incident an up raises when the app's client could not be
// registered or updated.
func OIDCIncident(project string, err error) incident.Report { return oidcIncident(project, err) }
