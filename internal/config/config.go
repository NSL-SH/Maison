// Package config holds runtime configuration derived from the environment and
// the persisted settings file.
package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/yundera/maison/internal/brand"
	"github.com/yundera/maison/internal/feedback"
	"github.com/yundera/maison/internal/incident"
	"github.com/yundera/maison/internal/notify"
	"github.com/yundera/maison/internal/oidcprov"
	"github.com/yundera/maison/internal/routing"
)

// Config is the process-wide runtime configuration.
type Config struct {
	Addr string // listen address, e.g. ":8080"

	// DataRoot is the data folder as seen INSIDE this container (the bind-mount
	// target). Maison reads/writes its own files here (compose projects, store
	// cache, settings).
	DataRoot string

	// DataHostPath is the SAME data folder's path on the Docker host. Because
	// app bind-mount sources are resolved by the host daemon (not inside this
	// container), generated app compose files must reference host paths. Defaults
	// to DataRoot when the container mount point equals the host path.
	DataHostPath string

	// StateDirPath overrides where Maison keeps everything it owns (see StateDir).
	// Empty means the default, ${DataRoot}/AppData/maison. Set STATE_DIR
	// to move it — e.g. onto a different volume, or out of AppData entirely so the
	// dashboard's own folder is not also an app folder.
	StateDirPath string

	// SharedDirPath overrides where cross-tool state lives (see SharedDir). Empty
	// means the default, ${DataRoot}/AppDataShared. Set SHARED_DIR to move it —
	// which is how a test or a local `go run` points the backup engines at a scratch
	// tree instead of the real one.
	SharedDirPath string

	PUID string
	PGID string
	TZ   string

	// AdminSocket is the container-local unix socket the deployment manages settings
	// and secrets through (internal/server/admin.go, the `maison` CLI). Deliberately
	// not on the /DATA mount and not on the network. ADMIN_SOCKET overrides it; the
	// CLI reads the same variable, so the two always agree.
	AdminSocket string

	StoreURLs []string // app-store zip URLs (multi-store)

	// Routing returns the routing setting the box runs on (routing.Effective): how
	// an app's routes are reached — proxy labels, published ports, or an external
	// router. It is a function, not a value, because the operator and the
	// deployment change it at runtime while Config is a value copied once at boot —
	// reading it live is what lets a change reach the next `docker compose up`
	// without a restart.
	//
	// nil means the feature is unwired (a Config built outside the server), and no
	// override is ever touched.
	Routing func() routing.Setting

	// PortsInUse returns the host ports published by containers of every project
	// and the ports host processes listen on (HOST_PROC), less exclude's own
	// — what the ports renderer and host-ports must not hand out. nil means unknown
	// (no Docker), and only the other apps' .env files are consulted.
	PortsInUse func(exclude string) map[int]bool

	// PublicIP is the box's public-ip capability as the store judges it — detection
	// under the owner's override: "yes", "no" or "unknown". It decides whether an
	// optional host port (x-compose-app `host-ports`) is picked and published. nil
	// reads as unknown.
	PublicIP func() string

	// AppEnv returns the deployment's app-facing variables — the contents of
	// .env.app (see internal/appenv), which Maison forwards into every app's .env.
	// It is a function, not a map, for the same reason Routing is: the file belongs
	// to the deployment and is edited while Maison runs, so reading it live is
	// what lets a new domain or IP reach the next `docker compose up` without a
	// restart.
	//
	// nil means the feature is unwired (a Config built outside the server); apps
	// then get only the variables Maison computes for itself.
	AppEnv func() map[string]string

	// OIDC returns the deployment's identity provider for apps with native OpenID
	// Connect — the managed `oidc` setting, its token resolved from the secret
	// store (internal/oidcprov). A function for the reason Routing is one: the
	// deployment sets and releases it while Maison runs.
	//
	// nil means unwired, and no app is ever given a client.
	OIDC func() oidcprov.Provider

	// Report raises an entry in the box's incident register (internal/incident).
	//
	// A closure on Config, like Routing and AppEnv above, and for a related reason:
	// internal/stackup is package-level functions with no receiver to hang a hook on,
	// but every one of them already takes a Config. The alternative was a package-level
	// variable, which is the same coupling with none of the wiring visible.
	//
	// nil means the feature is unwired (a Config built outside the server), and
	// nothing is ever reported.
	Report func(r incident.Report)

	// Resolve clears an entry Report raised, for the reporters that assert a failure
	// on this same Config and so must be able to take it back on a later success.
	// nil means unwired, exactly as for Report.
	Resolve func(id string)

	// Announce queues an activity notice — something that happened, like an app being
	// uninstalled — for the owners who asked to hear about it. See
	// incident.Store.Announce. nil means unwired, exactly as for Report.
	Announce func(r incident.Report)

	// SMTP is the mail transport the deployment provides, read from SMTP_* at boot.
	// It is the layer *below* whatever the box itself has configured — see
	// usersettings.Settings.EffectiveSMTP — and reaches Maison already resolved
	// through ProvisionedSMTP, which is what callers should use.
	//
	// Read once, unlike Routing and AppEnv, because these are process environment
	// rather than a file the deployment rewrites while Maison runs.
	SMTP notify.SMTP

	// Feedback is where the dashboard's "Send feedback" goes, read from FEEDBACK_URL
	// and FEEDBACK_TOKEN at boot. Both empty is the normal state of a stock box: the
	// feature then does not exist, rather than showing a form nothing will read. See
	// internal/feedback and docs/feedback.md.
	Feedback feedback.Sink

	// AssertionSecret is the HS256 key the authenticating gate in front of Maison
	// (AppShield's IDENTITY_ASSERTION_SECRET) signs its X-AppShield-Assertion with.
	// Set, every /api request and the /ws upgrade on a dashboard host must carry a
	// valid assertion for AssertionAudience, or is answered 401: the gate is then
	// the only way in, even for a container on the same network. Empty is the
	// standalone install and a deployment that predates the key: Maison trusts the
	// network, as it always has. See internal/gateauth and docs/config.md.
	AssertionSecret string
	// AssertionAudience is the `aud` the gate stamps on its assertions: AppShield's
	// APP_NAME, which defaults to its hostname. IDENTITY_ASSERTION_AUDIENCE,
	// default "maison".
	AssertionAudience string

	// OSStatusFile is the host's OS-update status, a JSON file the deployment's
	// nightly self-check writes (OS_STATUS_FILE, a path inside this container).
	// Served without a login at /status/os for an uptime monitor; empty, that route
	// does not exist. See internal/server/osstatus.go and docs/config.md.
	OSStatusFile string

	// AppEnvManaged is MAISON_APPENV_MANAGED: the deployment rewrites .env.app
	// itself (the mesh template's self-check does, every night), so an edit made
	// in the dashboard would be lost. The settings page then shows the file
	// read-only and keeps the owner's own variables in .env.app.user, which the
	// deployment never touches. See internal/appenv and docs/app-env.md.
	AppEnvManaged bool

	// Auth is MAISON_AUTH: "builtin" turns on Maison's own sign-in and OpenID
	// Connect provider (internal/idp) for a standalone box, which then needs no gate
	// and no identity provider of its own. Empty keeps the behaviour above (the gate's
	// assertion when its key is set, else the network is trusted). See
	// docs/standalone-oidc-study.md and docs/config.md.
	Auth string
	// PublicURL is MAISON_PUBLIC_URL: the dashboard's https origin, from which the
	// built-in provider's issuer is derived. Optional: unset, the origin the owner
	// first signs in at is recorded.
	PublicURL string
	// InternalURL is MAISON_INTERNAL_URL: where apps reach Maison on the network they
	// share with it, for their back channel to the built-in provider. Default
	// http://<container hostname>:<port of HTTP_ADDR>.
	InternalURL string
}

// AuthBuiltin is MAISON_AUTH's value for Maison's own sign-in.
const AuthBuiltin = "builtin"

// BuiltinAuth reports whether Maison signs its users in itself.
func (c Config) BuiltinAuth() bool { return c.Auth == AuthBuiltin }

// ReportIncident is Report, tolerating a Config that never wired it.
func (c Config) ReportIncident(r incident.Report) {
	if c.Report != nil {
		c.Report(r)
	}
}

// AnnounceActivity is Announce, tolerating a Config that never wired it.
func (c Config) AnnounceActivity(r incident.Report) {
	if c.Announce != nil {
		c.Announce(r)
	}
}

// ResolveIncident is Resolve, tolerating a Config that never wired it.
func (c Config) ResolveIncident(id string) {
	if c.Resolve != nil {
		c.Resolve(id)
	}
}

// OIDCProvider is OIDC, tolerating a Config that never wired it: the feature off.
func (c Config) OIDCProvider() oidcprov.Provider {
	if c.OIDC == nil {
		return oidcprov.Provider{Mode: oidcprov.ModeNone}
	}
	return c.OIDC()
}

// appEnv is AppEnv, tolerating a Config that never wired it.
func (c Config) appEnv() map[string]string {
	if c.AppEnv == nil {
		return nil
	}
	return c.AppEnv()
}

// AppDomain is the deployment's base domain (.env.app's APP_DOMAIN). Maison uses
// it for two things of its own: resolving an app's click-through URL
// (xcomposeapp.WebURL) and recognising an app's gateway host in the dashboard's
// host-based dispatch (server/gate.go). Empty when the deployment has no domain,
// in which case apps simply have no reachable web address.
func (c Config) AppDomain() string { return c.appEnv()["APP_DOMAIN"] }

// FromEnv builds a Config from environment variables with sensible defaults.
func FromEnv() Config {
	dataRoot := envOr("DATA_ROOT", "/DATA")
	c := Config{
		Addr:          envOr("HTTP_ADDR", ":8080"),
		DataRoot:      dataRoot,
		DataHostPath:  envOr("DATA_HOST_PATH", dataRoot),
		StateDirPath:  os.Getenv("STATE_DIR"),
		SharedDirPath: os.Getenv("SHARED_DIR"),
		PUID:          envOr("PUID", "1000"),
		PGID:          envOr("PGID", "1000"),
		TZ:            os.Getenv("TZ"),
		AdminSocket:   AdminSocketPath(),
		StoreURLs: splitList(envOr("APPSTORE_URL",
			"https://github.com/Yundera/AppStore/archive/refs/heads/main.zip")),
		SMTP:     smtpFromEnv(),
		Feedback: feedbackFromEnv(),

		AssertionSecret:   strings.TrimSpace(os.Getenv("IDENTITY_ASSERTION_SECRET")),
		AssertionAudience: envOr("IDENTITY_ASSERTION_AUDIENCE", brand.Slug),

		OSStatusFile: strings.TrimSpace(os.Getenv("OS_STATUS_FILE")),

		AppEnvManaged: truthy(os.Getenv("MAISON_APPENV_MANAGED")),

		Auth:        strings.ToLower(strings.TrimSpace(os.Getenv("MAISON_AUTH"))),
		PublicURL:   strings.TrimSpace(os.Getenv("MAISON_PUBLIC_URL")),
		InternalURL: strings.TrimSpace(os.Getenv("MAISON_INTERNAL_URL")),
	}
	if c.InternalURL == "" {
		if host, err := os.Hostname(); err == nil && host != "" {
			port := "8080"
			if i := strings.LastIndex(c.Addr, ":"); i >= 0 && c.Addr[i+1:] != "" {
				port = c.Addr[i+1:]
			}
			c.InternalURL = "http://" + host + ":" + port
		}
	}
	return c
}

// smtpFromEnv reads the deployment's mail transport.
//
// SMTP_HOST is the switch, and it has NO DEFAULT on purpose. A deployment that ships
// a relay names it; one that does not gets no mail, rather than a nightly connection
// refused against a guessed sibling container. Maison also runs as a standalone local
// install, where there is nothing on the other end of such a guess.
//
// An unparseable or out-of-range port falls back to 587 rather than failing the boot:
// a dashboard that will not start is a worse outcome than a mail that goes to the
// submission port.
func smtpFromEnv() notify.SMTP {
	host := os.Getenv("SMTP_HOST")
	if host == "" {
		return notify.SMTP{}
	}
	port, err := strconv.Atoi(os.Getenv("SMTP_PORT"))
	if err != nil || port < 1 || port > 65535 {
		port = 587
	}
	return notify.SMTP{
		Host:     host,
		Port:     port,
		User:     os.Getenv("SMTP_USER"),
		Pass:     os.Getenv("SMTP_PASS"),
		From:     os.Getenv("SMTP_FROM"),
		To:       os.Getenv("SMTP_TO"),
		Security: os.Getenv("SMTP_SECURITY"),
	}
}

// feedbackFromEnv reads the deployment's feedback sink.
//
// Like SMTP_HOST, FEEDBACK_URL has no default: Maison does not know who operates the
// box, so there is nobody to guess. A URL without a token is kept as given, and
// feedback.Sink.Configured refuses it — the boot log says so (cmd/maison) instead of
// the feature silently not appearing.
func feedbackFromEnv() feedback.Sink {
	return feedback.Sink{
		URL:   strings.TrimSpace(os.Getenv("FEEDBACK_URL")),
		Token: strings.TrimSpace(os.Getenv("FEEDBACK_TOKEN")),
	}
}

// ProvisionedSMTP is the deployment's transport with its addresses filled in.
//
// From and To fall back to the deployment's own identity — .env.app's APP_DOMAIN and
// APP_EMAIL — read live rather than at boot, like every other value that comes from
// that file. A box that changes owner or domain must not keep mailing the previous
// one until someone restarts the dashboard.
//
// The fallbacks are why SMTP_FROM and SMTP_TO are optional: on a deployment that
// already declares who owns the box, naming the relay is the only thing left to say.
func (c Config) ProvisionedSMTP() notify.SMTP {
	s := c.SMTP
	if s.Host == "" {
		return notify.SMTP{}
	}
	if s.From == "" {
		if d := c.AppDomain(); d != "" {
			s.From = "noreply@" + d
		}
	}
	if s.To == "" {
		s.To = c.appEnv()["APP_EMAIL"]
	}
	return s
}

// MailIdentity is the deployment's own sender and recipient, from .env.app:
// noreply@APP_DOMAIN and APP_EMAIL, read live. It is what fills a transport's
// From/To when no setting named one — whoever provides the relay, env or a managed
// setting — so a box that changes owner or domain mails the new one.
func (c Config) MailIdentity() (from, to string) {
	if d := c.AppDomain(); d != "" {
		from = "noreply@" + d
	}
	return from, c.appEnv()["APP_EMAIL"]
}

// AppsDir is the flat root that holds one directory per app
// (${DATA_ROOT}/AppData/<app>). Each app directory carries its own
// docker-compose.yml, docker-compose.override.yml, .env, and data — the folder's
// presence is what makes an app appear on the dashboard. See docs/app-model.md.
func (c Config) AppsDir() string {
	return filepath.Join(c.DataRoot, "AppData")
}

// BackupsDir holds every app archive, one sub-directory per app
// (${DATA_ROOT}/AppData/maison/.backups/<app>/<stamp>). Archives land here whether
// they came from an uninstall or from an on-demand backup.
//
// It sits inside AppData rather than beside it so that an archive is always on
// the same filesystem as the app it came from — which is what keeps uninstall's
// archive step, and restore's swap, an instantaneous rename instead of a copy.
//
// Inside Maison's OWN app folder rather than beside the apps, so that AppData's top
// level holds app folders and nothing else. That nesting is what hides it now:
// apps.Registry.managedDirs reads only the top level of AppData and never descends,
// so an archive tree one level down is invisible to the dashboard whatever it is
// called. The leading dot is no longer load-bearing for that — it is kept because
// every lister still rejects a dotted name as an app, and because a stray dot-name
// under a state directory reads as "not yours to touch".
//
// Spelled out against AppData rather than built from StateDir(), deliberately:
// STATE_DIR may point at another volume, and following it would silently move every
// archive off the data disk and turn each uninstall into a full copy.
//
// The consequence is that Maison's own folder contains the archives of every app —
// including its own. That is handled where it matters rather than by a special case:
// apps.Registry.exclusionsFor excludes this tree from the backup of whichever app
// owns it, and Restore refuses an app whose folder contains it (a restore would
// rename that folder into its own subtree, or delete the tree with --delete-extra).
func (c Config) BackupsDir() string {
	return filepath.Join(c.DataRoot, "AppData", brand.Slug, ".backups")
}

// SharedDir holds state that belongs to the deployment rather than to any one app:
// ${DataRoot}/AppDataShared. It sits *beside* AppData, not inside it, so the app
// model never mistakes it for an app folder (managedDirs only reads AppData) and an
// app's backup never sweeps it up.
//
// It is deliberately inside the user-data backup set, so a box running two backup
// engines has each engine's backup carrying the other's configuration — see
// docs/backup.md. The engines' caches and logs are excluded by pattern, at the
// engine's own policy level rather than here.
//
// SHARED_DIR overrides it, exactly as STATE_DIR overrides StateDir. That override is
// what lets a test or a local `go run` point the backup engines at a scratch tree.
func (c Config) SharedDir() string {
	if c.SharedDirPath != "" {
		return c.SharedDirPath
	}
	return filepath.Join(c.DataRoot, "AppDataShared")
}

// BackupEngineDir is where one backup engine keeps its repository config, its
// password, its cache and its logs.
//
// One directory per engine rather than one shared directory, because the engine is
// a user-flippable choice and a box that has switched must still be able to read
// what the previous engine wrote — listing and restore dispatch on where a backup
// actually is, never on which engine is currently selected.
//
// Maison does not create or write this directory: a self-check script on the host
// renders the credentials into it, and Maison only reads. An absent directory is the
// normal "not configured" state, not an error.
//
// IT IS THE ONE Config METHOD THAT TOUCHES THE DISK, and that is the whole point of
// it. The engine directory is moving out of AppDataShared and into the engine's own
// app folder (EngineDir), and the two halves of that move ship as separate releases:
// this build can meet either layout, for as long as it takes the host side to catch
// up. Resolving per call rather than once at load is what makes a box flip over the
// moment the host script moves the files, with no Maison restart — and every caller
// already goes through a per-call dir() method, so the stat costs one syscall per
// engine command rather than one per request.
//
// Phase 3 deletes the legacy arm and this comment with it; see docs/backup.md.
func (c Config) BackupEngineDir(engine string) string {
	if dir := c.EngineDir(engine); dirExists(dir) {
		return dir
	}
	if legacy := c.LegacyBackupEngineDir(engine); dirExists(legacy) {
		return legacy
	}
	// Neither is present: the ordinary "not configured" state. Answer with the
	// layout this build prefers, so a box that has never been provisioned reports
	// the path the host side is going to create rather than the one being retired.
	return c.EngineDir(engine)
}

// EngineDir is the current layout: the engine's state lives inside the engine's own
// app folder, ${DataRoot}/AppData/<engine>/engine, like any other app's data.
//
// THE ENGINE ID IS THE APP ID. That was already half-true — adapter.Discover requires
// a descriptor's engineId to match the directory it sits in — and this layout makes it
// load-bearing: it is what keeps one engine's configuration from being read into
// another engine's provider. An engine whose app folder is named something else is not
// discoverable, by design.
//
// `engine` is dotless because Maison's dot-namespace inside an app folder is reserved
// (.env, .seed/, .icon.*, .init/ — see docs/app-model.md).
func (c Config) EngineDir(engine string) string {
	return filepath.Join(c.AppsDir(), engine, "engine")
}

// LegacyBackupEngineDir is the layout being retired: ${SharedDir}/backup/<engine>.
// Read-only, and read only when the current layout is absent.
func (c Config) LegacyBackupEngineDir(engine string) string {
	return filepath.Join(c.SharedDir(), "backup", engine)
}

func dirExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// StateDir is where everything Maison owns lives: its settings, its store cache,
// and the deployment's .env.app. It defaults to Maison's own app directory —
// ${DataRoot}/AppData/maison — the same folder a deployment installs the dashboard's
// compose stack into, so there is one place to look for anything Maison, and no
// hidden sibling.
//
// The default name carries no dot, so the app model's "a dot in the name hides it"
// rule does NOT hide it: when a deployment puts a docker-compose.yml here, Maison
// tiles itself, which is intended. On a standalone install there is no compose file
// here and the folder holds state alone — isManaged requires a docker-compose.yml, so
// it stays off the dashboard rather than rendering an empty tile.
//
// STATE_DIR overrides it. It is a path INSIDE this container, like DataRoot:
// point it outside AppData and the state stops sharing a folder with an app; point it
// at another volume and it moves off the data disk entirely. A deployment that sets it
// must put .env.app there too — that is where Maison will look.
func (c Config) StateDir() string {
	if c.StateDirPath != "" {
		return c.StateDirPath
	}
	return filepath.Join(c.DataRoot, "AppData", brand.Slug)
}

// DefaultAdminSocket is where the admin socket lives when ADMIN_SOCKET is unset.
const DefaultAdminSocket = "/run/maison/admin.sock"

// AdminSocketPath is the admin socket's path, for the server and the CLI alike.
func AdminSocketPath() string { return envOr("ADMIN_SOCKET", DefaultAdminSocket) }

// truthy reads a boolean environment variable: 1, true, yes or on, any case.
func truthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
