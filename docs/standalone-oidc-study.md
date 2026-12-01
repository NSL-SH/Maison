# Built-in OIDC provider for a standalone Maison: study

2026-12-01 — Trello 1099 ("Maison OIDC standalone"). Implemented as `internal/idp`; this page
records why, and the decisions taken.

## Answer

A Maison installed on its own, with no mesh template, no Yundera and no identity provider of
the user's, must still be usable and closed. Today it is closed only by accident: gated apps
log in with a per-app password, and the dashboard trusts the network. Both go away:

- `APP_DEFAULT_PASSWORD` is being phased out (app-env.md).
- `APPSHIELD_PASSWORD` will no longer be set by the store either. A gate with neither OIDC
  nor a password generates one into its `/data/password` and prints it to its log
  (AppShield configuration.md › `AUTH_MODE`). That is closed, but the owner's only way into
  each app is `docker logs`.

So a bare box needs an OIDC provider. **Maison becomes one, deliberately small: one account,
a password, the authorization-code flow, logout.** Anything more (several users, MFA, groups,
mail resets) stays the job of an external provider: Dex through the mesh template, or
Keycloak, Authentik, … through the existing `oidc` setting. The built-in provider exists so
that the basic case works, not to compete with them.

## Context

- Maison already hands apps OIDC clients: `internal/oidcprov` registers one per app that
  declares an `oidc` block, at whatever provider the `oidc` setting names (mode `dcr` or
  `manual`), and writes `OIDC_ISSUER_URL`, `OIDC_DISCOVERY_URL`, `OIDC_CLIENT_ID`,
  `OIDC_CLIENT_SECRET` into the app's `.env` on every up. The per-app off / on / resync /
  rotate / remove actions, the `app.oidc:<app>` incident and the settings page sit on top.
- Maison authenticates no one (config.md › The gate's identity assertion). With
  `IDENTITY_ASSERTION_SECRET` set it requires the gate's signed assertion; unset, it trusts
  the network.
- `gateauth` verifies the gate's HS256 assertion by hand rather than through a JOSE
  library. The same stance applies here: the provider only needs to sign RS256 tokens and
  publish one key.

## Scope

**In:**

| Area | What |
|---|---|
| Account | Exactly one: the owner. Username + bcrypt password (cost 12), optional display name and e-mail. |
| Flow | Authorization code. PKCE S256 checked when the client sends a challenge. Clients authenticate with `client_secret_basic` or `client_secret_post`. `prompt=none`, `prompt=login` and `max_age` honoured. |
| Tokens | ID token and access token as RS256 JWTs, 10 minutes. No refresh tokens: a client that needs a new token sends the user back to `/authorize`, which answers silently while the provider session lives. |
| Endpoints | discovery, `jwks`, `authorize`, `token`, `userinfo`, `logout` (RP-initiated logout). |
| Logout | RP-initiated logout to a registered `post_logout_redirect_uri`, and **back-channel logout** (OpenID Connect Back-Channel Logout 1.0): ending a session POSTs a `logout+jwt` with the session's `sid` to every app that session signed into. |
| Claims | `sub` (random, generated with the owner), `sid`, `auth_time`, `nonce`; `preferred_username` and `name` (scope `profile`), `email` (scope `email`, when set), `groups: ["admin"]` (scope `groups`). The groups claim is there so gates with `OIDC_REQUIRED_GROUPS` and the default `openid profile email groups` scopes work unchanged. |
| Clients | Registered by `oidcprov` through RFC 7591 / 7592 served **in process only**. No registration endpoint on the network. |
| Dashboard | Maison's own dashboard uses the same session: `/api` and `/ws` require it. |

**Out (use an external provider):** several accounts, TOTP / passkeys, groups beyond
`admin`, consent screens, password reset by mail, refresh tokens, key rotation, public
dynamic client registration.

## Design

### Switching it on

`MAISON_AUTH=builtin` in Maison's environment. **Opt-in, not a default.** The first draft
made it the default whenever the `oidc` setting named nothing; that would have put a setup
page in front of every existing deployment whose gate does not yet hand Maison
`IDENTITY_ASSERTION_SECRET`, and raced the mesh template's first self-check on a fresh
Yundera box (the setting is managed only once that runs). The standalone `docker-compose.yml`
sets it instead; any other deployment is unchanged.

With it on:

- **The dashboard** is guarded by the owner's session. The gate's assertion is not checked,
  even when its key is also set (logged at boot).
- **The apps** get their clients here unless the `oidc` setting provisions (`dcr` or
  `manual`, managed or the owner's): then that provider serves the apps and the dashboard
  keeps the built-in sign-in. Setting the mode back to *none* on the SSO page returns the
  apps to the built-in provider. Switching either way makes every app sign in again, and the
  account does not carry over. Decided 2026-12-01: acceptable.

### Issuer and hosts

- **Issuer:** `<dashboard origin>/oidc`, one URL; discovery at
  `/oidc/.well-known/openid-configuration` (path-based issuers are standard OIDC).
- **Where the origin comes from:** `MAISON_PUBLIC_URL` when set, else the origin the owner
  first signs in at (setup counts). The scheme follows `X-Forwarded-Proto`, since Maison
  listens in plain http behind the user's proxy.
- **The issuer never moves on its own.** Most relying parties refuse an issuer that changes,
  so it is recorded in `state.json` and not re-derived. A domain change is an explicit
  `maison auth issuer https://new-origin`, which re-syncs every app: same client, new
  `OIDC_ISSUER_URL`, app brought up again.
- **Nothing provisions before the owner exists and the issuer is known.** Apps installed
  before then come up without a client; the moment setup completes, every app with an
  `oidc` block is re-synced (`OnReady`).
- **Back channel:** apps reach Maison over the network they share with it, not through
  the public host. `oidcprov` also writes
  `OIDC_INTERNAL_ISSUER_URL=<MAISON_INTERNAL_URL>/oidc` for the built-in provider (default
  `http://<container hostname>:8080`; the standalone compose sets `hostname: maison`).
  AppShield honours that variable. An app moved to another provider loses it on its next up
  (only that exact value is removed), and turning SSO off for an app strips it with the
  rest.
- **Open paths:** `/oidc/*`, `/ping`, `/assets/*` and the PWA files need no session. Every
  other dashboard request without one is sent to `/oidc/setup` (no owner yet) or
  `/oidc/login?continue=…` (a navigation), or answered 401 with `sign_in` (API and
  websocket); the dashboard follows that on a 401.

### Clients

`oidcprov`'s HTTP client hands requests for the host `maison-idp.internal` to the provider's
registration handler in process (`oidcprov.SetLocal`). To `oidcprov` and to the SSO page,
the built-in provider is a `dcr` provider at `http://maison-idp.internal/oidc/register`
whose initial access token is a random value kept in `state.json`. So off, on, re-sync,
rotate and remove work unchanged, and **no listing changes**: the app sees the same
variables as with Dex, plus `OIDC_INTERNAL_ISSUER_URL`. Client secrets and registration
access tokens are stored as SHA-256 hashes only.

### The account

- **First run.** Until an owner exists, every dashboard request goes to `/oidc/setup`. Setup
  asks for a **setup code** plus username and password (10 to 72 bytes). The code is
  generated at boot, printed to Maison's log and readable with `maison auth setup-code`.
  This prevents whoever reaches a fresh box first from claiming it, which a bare "first
  visitor wins" flow (Portainer's) would allow on an HTTPS box exposed from minute one.
- **Reset:** `maison auth password` (the password on stdin, one line) over the admin socket.
  No mail: shell access to the host is the recovery path. The same command creates the owner
  on a box that has none (`maison auth password <username>`).
- **Change:** `/oidc/account`, after re-entering the current password; also name and e-mail.
  Linked from Settings › Single sign-on and returned by `/api/session`.
- **Any password change ends every session**, with back-channel logout to the apps; the
  browser that changed it gets a fresh session.

### Sessions

- One cookie on the dashboard host: `maison_session`, `HttpOnly; SameSite=Lax; Path=/`, and
  `Secure` when the request came in over https. Its value is random and the server stores
  only its hash (`sessions.json`), so a leaked state file does not hand out sessions.
- "Remember me" (ticked by default): 30 days sliding, persistent cookie. Unticked: 12 hours
  sliding and a browser-session cookie. Either way, at most 90 days.
- `/oidc/logout` ends the session, sends the back-channel logout tokens, and goes to the
  app's registered `post_logout_redirect_uri` when asked for (checked against the client named
  by `client_id` or by the `id_token_hint`'s audience), else to `/oidc/logged-out`. It is the
  dashboard's Sign out (`/api/session`'s `sign_out_url`). `maison auth sign-out` ends every
  session.

### Login hardening

- A dummy bcrypt runs when the username is wrong, so timing does not tell which part failed.
- Throttle per source (the right-most `X-Forwarded-For`, which the proxy in front adds and
  the client cannot forge, else the peer): from the 5th failure an exponential delay from 1
  second, capped at 15 minutes. A burst across all sources (30 a minute) slows every attempt
  by a second. No permanent lockout: with one account, an attacker could otherwise lock the
  owner out. The setup code and the account page's current-password check use the same
  throttle.
- `authorize` validates `redirect_uri` by exact match before anything else, and never
  redirects to an unregistered address (an error page instead).
- CSRF on every form (double-submit cookie scoped to `/oidc`, `SameSite=Strict`). The pages
  carry no script, under `default-src 'none'` and `frame-ancestors 'none'`.

### Keys

One RSA-2048 key, generated at first start into `signing.key` (PKCS#8, 0600), published in
`jwks` with a `kid`. No rotation in v1; the JWKS format allows a second key later without any
client change.

### Ports mode: allowed, with a warning

Browsers do not scope cookies by port. On a box without a domain, every app on
`host:<port>` therefore receives `maison_session`, and a malicious or compromised app could
replay the owner's session against the dashboard. Decided 2026-12-01: the built-in sign-in
**still runs in ports mode**, because refusing would leave a domainless box with no way in.
The risk is stated instead of hidden:

- A standing incident, `auth.shared-cookies`, is raised while the built-in sign-in is on and
  routing is in ports mode, and cleared when either changes (checked every minute).
- The same text appears on the setup and account pages, and once in the boot log.
- The session cookie is `HttpOnly`, so an app's page script cannot read it (only its backend
  can).

## Code shape

| Where | What |
|---|---|
| `internal/idp` | The provider: `idp.go` (state, issuer), `account.go` (owner, sessions, CSRF), `clients.go` (in-process RFC 7591/7592, back-channel logout), `handlers.go` (endpoints and pages), `jwt.go` (RS256, JWKS), `throttle.go`, `pages.go`. State in `${STATE_DIR}/idp/`: `state.json`, `sessions.json`, `signing.key`, all 0600. |
| `internal/oidcprov` | `SetLocal` (the in-process transport), `Provider.InternalIssuer` / `Builtin`, `OIDC_INTERNAL_ISSUER_URL`. |
| `internal/server/builtin.go` | Opening the provider, the dashboard guard, the provider as `oidcprov` sees it, re-sync on ready, the ports-mode incident, the admin-socket routes. |
| `cmd/maison` | `maison auth status`, `setup-code`, `password [<username>]`, `issuer <url>`, `sign-out`. |
| `web/` | The SSO page shows "Maison's own sign-in"; a 401 with `sign_in` sends the browser there. |

Tests: `internal/idp/idp_test.go` runs setup, registration through `oidcprov`, authorize
with PKCE, token (wrong verifier, code reuse), userinfo, `prompt=login`, logout with
back-channel and `prompt=none` after it, plus redirect-URI refusal, the registration
token, throttling and password resets.

## Tested live (2026-12-01, wisera)

A throwaway standalone Maison (`MAISON_AUTH=builtin`, its own data root and domain, beside
the box's own stack) and an AppShield 5.1.1 gate in front of `whoami`, declared like a store
listing. Passed: setup with the code, the dashboard guard (401 on `/api` and `/ws`), the
app's client registered on its first start, silent SSO into the app with PKCE and the
`iss` parameter (`Remote-User: owner`, `Remote-Groups: admin`), Maison's sign-out ending the
gate's session over the back channel, the gate's own sign-out through `end_session` back to
its registered page (which also ends the dashboard session), sign-in through the form from
the app's redirect, and SSO off / on / rotate from the dashboard API.

Two bugs found and fixed there, both invisible to the unit tests:

- **Registration inside one of Maison's own requests.** The in-process registration router
  inherited chi's routing context from the request that triggered it (an app's start, the
  off switch) and routed by that request's path and method: 404 on registration, 405 on the
  DELETE inside a POST. The handler now starts from a clean routing context
  (`TestRegistrationInsideAnotherChiRequest`).
- **The internal issuer address.** A gate fetches discovery, keys and tokens at
  `MAISON_INTERNAL_URL`, a host that is neither the dashboard's nor an app's, so the launch
  page answered. That host now reaches the provider's server-to-server endpoints only
  (`BackchannelHandler`); the browser pages stay on the public origin.

## Still open

1. **Release note** for the standalone image: `MAISON_AUTH=builtin` puts a setup page in
   front of an install that used to trust the network.
