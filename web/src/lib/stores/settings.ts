import { writable, derived } from 'svelte/store'
import { api } from '../api/client'
import { locale } from '../i18n'

// A domain apps are published on, in the routing setting's labels renderer. `domain`
// is a host template — `{name}-${APP_DOMAIN}` — with the route's name in place of
// {name}; it stays templated in the app's labels and is resolved by compose, so the
// route follows the box changing IP. `labels` are added to every route on it (TLS
// lives here: `import = gateway_tls`); an empty value deletes that key.
export interface Domain {
  name: string
  domain: string
  labels?: Record<string, string>
}

/** How the box reaches its apps (internal/routing). */
export interface RoutingSetting {
  renderer: string
  bind?: string
  'url-host'?: string
  'port-range'?: [number, number]
  dialect?: string
  /** labels renderer: the first entry is the primary. */
  domains?: Domain[]
  'url-template'?: string
}

/** One route reached through one target, as the server's route table has it. */
export interface RouteEntry {
  name: string
  service: string
  'upstream-port': number
  target: string
  primary: boolean
  host?: string
  'host-port'?: number
  url?: string
}

/** The routing editor's payload. */
export interface RoutingView {
  /** What is stored; null = the box runs on its default. */
  setting: RoutingSetting | null
  /** What the box runs on, defaults filled in. */
  effective: RoutingSetting
  managedBy?: string
  dialects: string[]
  /** The .env.app routing variables a host template may interpolate. */
  vars: Record<string, string>
  /** The address the dashboard was first opened at: ports mode's url-host fallback. */
  seenHost?: string
  /** Ports published on every address of a box with a public IP. */
  publicWarning: boolean
  /** What the setting generates for a sample app, rendered by the real generator. */
  preview: { app: string; override: string; routes: RouteEntry[]; vars: Record<string, string>; error?: string }
}

// Where Maison's outbound mail goes — the backup failure alerts and the
// encryption-key mail. Absent means the box adds nothing to whatever relay the
// deployment provisioned; a host set here carries its own credentials with it,
// while `from` and `to` resolve on their own (see usersettings.EffectiveSMTP).
export interface SmtpConfig {
  host: string
  port: number
  user?: string
  pass?: string
  from: string
  to: string
  security?: string
}

// Operator preferences, persisted server-side via /api/settings so they follow
// the server rather than a single browser.
export interface Settings {
  wallpaper: string
  language: string
  widgets: Record<string, boolean>
  /** Whether the resource-history recorder runs. It is the only thing Maison
   *  measures with nobody watching, so it is the only thing with an off switch —
   *  see the Recording card on the Resources page. */
  metrics_history: boolean
  /** How a tile click opens an app: a new tab (the default) or the current one.
   *  Opening in place is what makes the browser's Back button return to the
   *  dashboard instead of leaving a tab behind per app. */
  open_in_new_tab: boolean
  /** List store apps declaring `audience: technical` (root shells, host-level and
   *  agent tooling) like any other. Off by default: they are hidden the way an app
   *  the box cannot run is — under "Show all", and found by searching for them. */
  show_technical_apps: boolean
  /** List store apps this box cannot run (a missing capability, another
   *  architecture), greyed, instead of only finding them by searching. It used to
   *  be a per-browser checkbox in the store toolbar. */
  show_unsupported_apps: boolean
  /** Run "Update all" by itself after the nightly update check (04:00), once the
   *  nightly backup has finished. Off by default — Settings › Updates. */
  auto_update: boolean
  /** Mail transport. It lived under the backup configuration until it moved here,
   *  because it is a property of the box rather than of the backup schedule. */
  smtp?: SmtpConfig
  /** Settings the deployment owns, by name → owner (e.g. `{ smtp: 'mesh' }`). A
   *  managed setting is read-only here: the server drops any edit of it, and the
   *  deployment re-asserts it on every self-check. */
  managed?: Record<string, string>
}

/** A password or token the server holds for us: the API returns `${secret:name}`
 *  (or a mask) in its place, and sending it back unchanged keeps it. */
export const isStoredSecret = (v?: string) => !!v && (/^\$\{secret:[a-z][a-z0-9_]*\}$/.test(v) || v === '********')

const DEFAULTS: Settings = {
  wallpaper: '/wallpapers/default_wallpaper.jpg',
  language: 'en_us',
  widgets: { clock: true, system: true, storage: true },
  metrics_history: true,
  open_in_new_tab: true,
  show_technical_apps: false,
  show_unsupported_apps: false,
  auto_update: false,
}

export const settings = writable<Settings>({ ...DEFAULTS })

let loaded = false
let saveTimer: number | undefined

/** Load persisted settings from the server (call once on startup). */
export async function loadSettings(): Promise<void> {
  try {
    const s = await api.get<Settings>('/api/settings')
    settings.set({ ...DEFAULTS, ...s })
  } catch {
    /* keep defaults */
  } finally {
    loaded = true
  }
}

// Keep the active locale in sync, and persist changes (debounced) after load.
settings.subscribe((s) => {
  locale.set(s.language)
  if (!loaded) return
  clearTimeout(saveTimer)
  saveTimer = window.setTimeout(() => {
    api.put('/api/settings', s).catch(() => {})
  }, 400)
})

export const loadRouting = () => api.get<RoutingView>('/api/settings/routing')

/** Render the preview for a setting being edited, without saving it. */
export const previewRouting = (s: RoutingSetting) => api.post<RoutingView>('/api/settings/routing/preview', s)

/**
 * Replace the routing setting — null goes back to the box's default.
 *
 * Routing has its own endpoint rather than riding the debounced save above: the
 * server rewrites every app's override and recreates its containers to pick it up,
 * which is not something to fire off between keystrokes — which is also why the
 * editor batches an editing session behind an explicit apply. Resolves once the
 * setting is saved; the republish continues in the background, and the tiles show it.
 */
export const saveRouting = (s: RoutingSetting | null) => api.put<RoutingView>('/api/settings/routing', s)

export const wallpaper = derived(settings, ($s) => $s.wallpaper)

/**
 * Settings › App environment: what every app receives (internal/server/settings.go
 * appEnvView). `box` is the deployment's .env.app, `owner` the owner's own list
 * (.env.app.user), `derived` what Maison sets per app. Secret-looking values come
 * back `masked` with no value; echoing an owner row back blank keeps it.
 */
export interface AppEnvRow {
  key: string
  value: string
  masked?: boolean
  /** An owner row the box's file has since started to set: the box's value wins. */
  overridden?: boolean
}

export interface AppEnvView {
  /** The deployment rewrites .env.app itself: shown read-only, `text` not sent. */
  managed: boolean
  box: AppEnvRow[]
  owner: AppEnvRow[]
  derived: string[]
  /** The effective APP_DOMAIN, empty when apps have no web address. */
  domain: string
  /** Where the files live inside the server container (they follow STATE_DIR). */
  path: string
  owner_path: string
  /** .env.app verbatim, for the raw editor; only when not `managed`. */
  text?: string
  /** Keys `text` sets that Maison computes per app anyway. */
  ignored: string[]
}

export const loadAppEnv = () => api.get<AppEnvView>('/api/settings/appenv')

/**
 * Replace the owner's own variables. Rejects (400) a key the box or Maison sets, a
 * shared password, a sign-on variable, a bad name, a duplicate or an empty value.
 * Nothing restarts: each app gets the change on its next start.
 */
export const saveOwnerEnv = (vars: { key: string; value: string }[]) =>
  api.put<AppEnvView>('/api/settings/appenv/vars', { vars })

/**
 * Replace .env.app as text — only where the deployment does not rewrite it (409
 * otherwise). Rejects (400) text Maison would read back differently.
 */
export const saveAppEnv = (text: string) => api.put<AppEnvView>('/api/settings/appenv', { text })

// ── Single sign-on (Settings › SSO) ─────────────────────────────────────────────
// The box's oidc setting, a live check of its identity provider, and every app that
// declares x-compose-app `oidc` with the owner's levers on its client. See
// internal/server/oidc.go.

export type OIDCMode = 'dcr' | 'manual' | 'none' | 'builtin'

export interface OIDCIncident {
  id: string
  title: string
  detail: string
  since: string
}

export interface OIDCAppRow {
  id: string
  name: string
  client_id?: string
  /** How many redirect URIs the app's metadata has. */
  redirect_uris: number
  /** Maison holds a registration for it. */
  registered: boolean
  last_sync?: string
  has_secret: boolean
  /** Why there is nothing to register (no address, no callback). */
  problem?: string
  /** The owner turned single sign-on off for this app: no client, no OIDC_*. */
  sso_off: boolean
  /** A registration the app does not sign in with (off, or an old provider's),
   *  whose deletion Remove client retries. */
  stale_client?: boolean
  incident?: OIDCIncident
}

export interface OIDCView {
  mode: OIDCMode
  /** What apps get right now: none when a dcr token does not resolve. */
  effective_mode: OIDCMode
  managed_by?: string
  issuer?: string
  discovery_url?: string
  registration_endpoint?: string
  backchannel?: string
  /** A registration token is configured. The token itself never travels. */
  token_set: boolean
  account_url?: string
  /** Where "Sign out" goes: an absolute URL or a path on this origin. */
  sign_out_url?: string
  apps: OIDCAppRow[]
}

export interface OIDCProbe {
  url: string
  ok: boolean
  status?: number
  detail?: string
}

export interface OIDCCheck {
  discovery?: OIDCProbe
  registration?: OIDCProbe
}

export interface OIDCSettingEdit {
  mode: OIDCMode
  registration_endpoint: string
  issuer: string
  /** Plain token; empty keeps the stored one. */
  token: string
  backchannel: string
  account_url: string
  sign_out_url: string
}

export type OIDCAction = 'off' | 'on' | 'resync' | 'rotate' | 'remove'

export interface OIDCOutcome {
  action: string
  client_id?: string
  new_client?: boolean
  secret_changed?: boolean
  restarted?: boolean
  redirect_uris?: string[]
  /** What did not go as it should without failing the action. */
  warning?: string
}

export interface OIDCActionResult {
  outcome: OIDCOutcome
  view: OIDCView
}

export const loadOIDC = () => api.get<OIDCView>('/api/settings/oidc')
export const checkOIDC = () => api.get<OIDCCheck>('/api/settings/oidc/check')
export const saveOIDC = (s: OIDCSettingEdit) => api.put<OIDCView>('/api/settings/oidc', s)
export const oidcAppAction = (id: string, action: OIDCAction) =>
  api.post<OIDCActionResult>(`/api/settings/oidc/apps/${encodeURIComponent(id)}/${action}`)
export const saveOIDCManual = (id: string, client_id: string, client_secret: string) =>
  api.put<OIDCActionResult>(`/api/settings/oidc/apps/${encodeURIComponent(id)}/manual`, { client_id, client_secret })

// ── Sign out ──────────────────────────────────────────────────────────────────────
// Maison keeps no session of its own. When the deployment (or the owner) says where
// its sign-in's sign-out is (the oidc setting's sign_out_url), the menu offers
// "Sign out" as a plain link there; otherwise nothing.

export const signOutURL = writable<string>('')

/** Asked once per page load; a failure is no sign-out to offer. */
export async function loadSession() {
  try {
    const r = await api.get<{ sign_out_url?: string }>('/api/session')
    signOutURL.set(r.sign_out_url ?? '')
  } catch {
    signOutURL.set('')
  }
}
