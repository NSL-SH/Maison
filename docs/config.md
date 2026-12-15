# Configuration

Where Maison's configuration lives, who owns each part, and how a deployment manages
it. Companions: [`app-env.md`](./app-env.md) (what apps receive), [`feedback.md`](./feedback.md),
[`incidents.md`](./incidents.md) and [`backup.md`](./backup.md) (mail).

## The rule

- **The environment is plumbing only**: what Maison needs before it can read a file
  (`HTTP_ADDR`, `DATA_ROOT`, `DATA_HOST_PATH`, `STATE_DIR`, `PUID`/`PGID`, `TZ`,
  `HOST_PROC`, `ADMIN_SOCKET`, `IDENTITY_ASSERTION_SECRET`/`_AUDIENCE`, and
  `MAISON_AUTH` / `MAISON_PUBLIC_URL` / `MAISON_INTERNAL_URL` for
  [Maison's own sign-in](#maisons-own-sign-in-maison_authbuiltin), and
  `MAISON_APPENV_MANAGED`, which says the deployment rewrites `.env.app` itself, see
  [`app-env.md`](./app-env.md#editing-it-from-the-dashboard)).
- **Every behavioural setting lives in `settings.json`**, and has exactly one home:
  never one value in the environment and another in the file.
- **Some settings can be managed by the deployment.** A managed setting is read-only in
  the dashboard, shows who owns it, and is re-asserted by the deployment on every
  self-check. When the deployment stops offering the feature it *releases* the setting:
  the value is cleared and the setting is the user's again.
- **Secrets are never in a setting.** A setting holds a reference, `${secret:<name>}`;
  the value lives in `secrets.env`.

## Files in `STATE_DIR`

| File | Mode | Written by |
|---|---|---|
| `settings.json` | 0600 | Maison only — the dashboard, or the deployment through the admin socket |
| `secrets.env` | 0600 | Maison only — same two paths |
| `.env.app` | 0600 | the deployment ([`app-env.md`](./app-env.md)) |
| `.env.app.user` | 0600 | Maison only: the owner's own variables, from Settings › App environment ([`app-env.md`](./app-env.md#editing-it-from-the-dashboard)) |
| `app-env-forwarded.json` | 0600 | Maison only: every value it forwarded from `.env.app.user`, so a removed variable can be taken back out of the apps |
| `idp/state.json`, `idp/sessions.json`, `idp/signing.key` | 0600 | Maison only, with `MAISON_AUTH=builtin` ([below](#maisons-own-sign-in-maison_authbuiltin)) |

The Maison-owned files are written atomically (temp file + rename).

## Managed settings

| Setting | Value | Notes |
|---|---|---|
| `smtp` | `{host, port, user, pass, from, to, security}` | `pass` may be a secret reference. Empty `from`/`to` fall back to `noreply@APP_DOMAIN` / `APP_EMAIL`. |
| `routing` | `{renderer, bind, url-host, port-range, dialect, domains, url-template}` | How apps are reached: see [`routing.md`](./routing.md). Same validation as the dashboard's editor. A change republishes every app. |
| `feedback` | `{url, token}` | `token` should be a secret reference. Never user-editable. |
| `capabilities` | `{"public-ip": "yes", …}` | What the box offers apps, overriding detection: capability name (`public-ip`, `gpu-nvidia`, `gpu-dri`) → `auto` \| `yes` \| `no`; absent is `auto`. The store hides apps that require a capability the box effectively lacks. See [Capabilities](#capabilities). |
| `onboarding` | `{check_url, token}` | While set, every browser navigation asks `check_url` whether setup is owed, and is redirected to the deployment's setup page when it is. `token` is optional and may be a secret reference. Never user-editable. See [The onboarding check](#the-onboarding-check). |
| `oidc` | `{mode, registration_endpoint, issuer, internal_issuer, token, backchannel, account_url, sign_out_url}` | The identity provider apps with native OIDC get a client at. `mode` is `dcr`, `manual` or `none`; `token` should be a secret reference. Unmanaged, the owner edits it on Settings › Single sign-on (`PUT /api/settings/oidc`), never through `PUT /api/settings`. See [Single sign-on for native OIDC apps](#single-sign-on-for-native-oidc-apps). |

On disk each of these is wrapped:

```json
"smtp": { "managed": true, "owner": "mesh", "value": { "host": "smtp", "port": 587 } }
```

Only a managed value is wrapped. An unmanaged one keeps its plain shape (a plain `smtp`
object, a plain `routing` object), which is what Maison before 1.1.50 reads, so a box rolled
back to an older image keeps the user's settings. (1.1.50 also wrapped unmanaged values,
with `"managed": false`; those still read, and are written back plain.)

Over the HTTP API settings stay flat, plus `"managed": {"<setting>": "<owner>"}`.
`PUT /api/settings` silently drops a managed field (the dashboard sends its whole settings
object on every change), and never sets `feedback`, `onboarding` or `oidc` at all.
`PUT /api/settings/routing` and `PUT /api/settings/capabilities` answer 409 while their setting
is managed, and `PUT /api/settings` never sets `capabilities`. (Before the routing
setting, `domains` was the managed name for its list of additional domains; a stored one
is migrated into `routing` on the first start, keeping its owner.)

A value of the shape before 1.1.64 (`"onboarding": {"url": …}`) still reads from disk, with
an empty `check_url`, and that means off. `settings set onboarding` refuses it.

Stores are not managed: they are the user's list. A deployment only makes sure its own
store is on it (`maison stores ensure`).

## Capabilities

What the box offers apps, for the store's requirement checks (an app's `requires`,
`resources` and `architectures` — see [`x-compose-app.md`](./x-compose-app.md#requirements)).
`GET /api/settings/capabilities` (`?refresh=1` probes again) returns the architecture, core
count, total memory and free disk on the data volume, and for every capability what was
detected and why, the override, and the effective value:

| Capability | Detected as *yes* when |
|---|---|
| `public-ip` | the address in `APP_PUBLIC_IPV4` / `_IPV6` / `APP_PUBLIC_IP` is on a host interface (needs `HOST_PROC`). Not on one means NAT or the tunnel: *no*. No address or no host `/proc`: unknown |
| `gpu-nvidia` | the Docker daemon has the `nvidia` runtime |
| `gpu-dri` | `/sys/class/drm` lists a `renderD*` node (sysfs shows the host's devices) |

Unknown never hides an app. Detection is cached for a minute.

A deployment that knows the answer manages the setting —
`echo '{"public-ip":"yes"}' | maison settings set capabilities --owner yundera` — and the
card in Settings › App stores becomes read-only.

## The onboarding check

What "setup is owed" means is the deployment's business, so Maison asks it on every
browser navigation instead of remembering an answer:

```
GET <check_url>
Authorization: Bearer <token>      (only when a token is set)
Accept: application/json

200 {"show": true,  "url": "https://admin-box.example/"}
200 {"show": false}
```

- Only a **navigation** is checked: a GET or HEAD whose `Accept` asks for `text/html`.
  That test runs first, so the API, the WebSocket, the SPA's assets and the PWA files
  (`/sw.js`, `/manifest.webmanifest`, `/offline.html`) never cause a request.
- `show: true` with an absolute `http(s)` `url` answers the navigation with a
  **303** to `url`, with `return=<origin the browser used>/` added to its query, and
  `Cache-Control: no-store`.
- **Fail open.** Anything else — no setting, a token that does not resolve, a timeout
  (1.5 s), a non-2xx answer, a redirect (not followed), a body that is not that JSON,
  `show: true` without a valid absolute URL — serves the dashboard.
- Never cached, in either direction: the next navigation asks again.
- **The far side must validate `return`** before redirecting to it. It is taken from the
  request (`X-Forwarded-Proto`/`X-Forwarded-Host`, else the connection), because a box
  answers on several hostnames and only the browser knows which one is in use; an
  unchecked `return` on an internet-facing host is an open redirect.
- Whether the owner may put setup off is the far side's call: it answers `show: false`
  until it wants to ask again. Maison has no "skip".

```sh
docker exec -i maison-app maison secret set onboarding_token <<<"$ONBOARDING_CHECK_TOKEN"
docker exec -i maison-app maison settings set onboarding --owner yundera \
  <<<'{"check_url":"http://admin-app/api/onboarding/check","token":"${secret:onboarding_token}"}'
```

## Single sign-on for native OIDC apps

An app that declares an [`oidc` block](./x-compose-app.md#oidc) gets an OpenID Connect
client of its own at the provider this setting names: a native OIDC app, and an app behind
an AppShield 5 gate alike ([`app-env.md`](./app-env.md#single-sign-on-for-gated-apps)). Maison speaks only standards, so
any provider fits: Keycloak, Zitadel, or a front for Dex such as mesh-auth's.

| Field | Meaning |
|---|---|
| `mode` | `dcr`: register with **RFC 7591** (Dynamic Client Registration), update and delete with **RFC 7592**. `manual`: write only the issuer; the operator registers the client by hand and types its id and secret into the app's Env section. `none` (the default, and no setting at all): off. |
| `registration_endpoint` | `dcr` only, required: the RFC 7591 endpoint Maison POSTs to. |
| `issuer` | Required in `dcr` and `manual`: written as the app's `OIDC_ISSUER_URL` (a trailing `/` is dropped). |
| `internal_issuer` | Optional, `dcr` and `manual`: the issuer as apps reach it on the network they share with the provider (`http://dex:5556` on a Yundera box), written as the app's `OIDC_INTERNAL_ISSUER_URL`. An AppShield gate then fetches discovery, keys and tokens there and still sends the browser to `issuer`, so signing in works on a box that cannot reach its own public address (no hairpin NAT, a tunnel-only box). Unset, apps reach the provider at `issuer`; dropped from the setting, Maison removes the variable it wrote on each app's next up, unless `.env.app` sets one. |
| `token` | `dcr` only, required: the initial access token, sent as `Authorization: Bearer`. A secret reference. |
| `account_url` | Optional, any mode: where the box's user accounts are managed (the provider's console, the deployment's account page). Settings › Single sign-on links to it. |
| `sign_out_url` | Optional, any mode: where a user signs out of the box: an absolute `http(s)` URL, or a path on the dashboard's own origin starting with a single `/` (`/logout`, a gate's logout path). `//host`, a backslash, spaces and other schemes are refused. When set, the dashboard's menu and Settings › Single sign-on offer **Sign out**, a plain top-level link to it; unset, nothing is shown. Maison keeps no session of its own, so the URL is whatever ends the sign-in in front of it. |
| `backchannel` | Where the provider reaches an app's `backchannel_logout` path: `internal` (`http://<container_name><path>`: the container named after the app when it has one, else its main service; the provider shares a network with the apps), `public` (`https://<APP_URL host><path>`) or `off` (the default; none registered). |

In mode `dcr`, on an app's up:

- **No registration yet** (or another `registration_endpoint`): `POST` the metadata —
  `client_name` (the app id), `redirect_uris`, `post_logout_redirect_uris`,
  `backchannel_logout_uri`, `scope`. The answer's `client_id`, `client_secret`,
  `registration_client_uri` and `registration_access_token` are kept: the secret in the
  app's `.env`, the rest in `<appDir>/.oidc.json`.
- **Metadata changed** (an address added, a callback in a new listing): `PUT` it, with
  `client_id`, on `registration_client_uri` with the registration access token. The token
  the answer carries replaces the old one (Keycloak and Zitadel rotate it on every PUT). A
  `401` or `404` means the provider lost the client: Maison registers again. A provider
  that gave no `registration_client_uri` (no RFC 7592) gets a new `POST`.
- **Nothing changed:** no call.
- **Uninstall:** `DELETE` on `registration_client_uri`, best-effort.

A provider error (RFC 7591's `{error, error_description}`, a `503` with `Retry-After` while
it is not up) never fails the up: the app starts with its previous values and an
`app.oidc:<app>` incident is raised, cleared by the next up that succeeds. A `token` that
does not resolve switches the feature off.

```sh
docker exec -i maison-app maison secret set oidc_registration_token <<<"$OIDC_REGISTRATION_TOKEN"
docker exec -i maison-app maison settings set oidc --owner mesh <<'EOF'
{"mode":"dcr","registration_endpoint":"http://auth-registrar-dcr:9093/oidc/register","issuer":"https://auth.example.com","internal_issuer":"http://dex:5556","token":"${secret:oidc_registration_token}","backchannel":"internal","account_url":"https://auth.example.com/account","sign_out_url":"/logout"}
EOF
```

The dashboard reads the sign-out target from `GET /api/session` (`{"sign_out_url": …}`, or
`{}` when there is none).

A changed setting reaches each app on its next up (start, restart, update).

### The SSO settings page

Settings › Single sign-on shows the setting (its mode, "Managed by <owner>" when it is
managed), checks from the box that the issuer's discovery document answers and names the
issuer, and that the registration endpoint answers a token-less `GET` (any answer but a
404 or 5xx counts; nothing is registered). It lists every installed app that declares an
`oidc` block, with its client id, redirect URI count, last sync (when the provider last
accepted the registration) and its open `app.oidc` incident. Per app, each confirmed in
the page:

- **Single sign-on: On / Off**, the per-app switch. **Off** is durable: Maison writes
  `<appDir>/.oidc-off` first, deletes the client at the provider (RFC 7592 `DELETE`,
  best effort), removes `OIDC_ISSUER_URL`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`,
  `OIDC_DISCOVERY_URL` from the app's `.env`, and brings the app up again when it is
  running, so it restarts without single sign-on: people signed in through it are
  signed out (what the app does then, its own login, a gate's password, is the app's).
  While the marker exists every up skips provisioning and strips the same variables,
  plus every `OIDC_*` that [`.env.app`](./app-env.md) hands all apps (a shared client, a
  registrar's address), which `appenv.Sync` would otherwise copy back in on that up.
  So with a shared client in `.env.app`, off means the app gets none of it either: no
  single sign-on for that app at all. An `OIDC_*` typed into the app's own `.env` that
  `.env.app` does not set is left alone. In mode `manual`, the typed client id and
  secret go too and must be entered again after turning it on. A provider that refuses
  the `DELETE` leaves the app off all the same; its registration stays, listed as a
  stale client. **On** removes the marker and does now what an up would: a new
  registration in `dcr` (a stale client deleted first), the issuer in `manual`, nothing
  in `none`; then the app is brought up again when running. The marker lives in the app
  folder: it survives restarts, updates and a
  restore of the app from a backup of its folder; an uninstall removes it with the
  folder, so a fresh install of the same app starts with single sign-on on. The row
  says **SSO off for this app**, distinct from **No client yet**.

- **Re-sync** (`dcr`, not while off): a `PUT` even when nothing changed, or a `POST` when the provider
  lost the client (401/404), the `.env` lost the secret, or there was none. The app is
  brought up again only when its variables changed and it is running.
- **Rotate secret** (`dcr`, not while off): a new `POST`; its secret goes into the `.env`, the app is
  brought up again, and the old client is deleted afterwards. A provider that answers the
  `POST` with 409 gets the old client deleted first.
- **Remove client**, only for a **stale** client: one an off switch could not delete,
  or one registered at a provider the setting no longer names (another mode or
  `registration_endpoint`). It retries the RFC 7592 `DELETE`, then `.oidc.json` goes and,
  outside mode `manual`, the `.env`'s client id and secret are blanked when they are that
  client's. The client an app signs in with right now is refused (409): removing it
  alone left the app on a dead client until its next up registered another, which is
  why the switch replaced it.
- **Client ID and secret** (`manual`): the redirect URIs to register by hand, and a form
  that stores the id and secret in the app's `.env` (masked, like a declared secret), then
  brings the app up again. A blank secret keeps the stored one.

A failed action raises the same `app.oidc:<app>` incident an up would. The API:

| | |
|---|---|
| `GET /api/settings/oidc` | The setting (the token only as `token_set`), `effective_mode`, and the apps. |
| `GET /api/settings/oidc/check` | `{discovery, registration}`: `{url, ok, status, detail}` each. |
| `PUT /api/settings/oidc` | `{mode, registration_endpoint, issuer, internal_issuer, token, backchannel, account_url, sign_out_url}`, unmanaged only (409 otherwise). A typed `token` is stored as the secret `oidc_registration_token_user`; blank keeps it. |
| `POST /api/settings/oidc/apps/{id}/{off\|on\|resync\|rotate\|remove}` | `{outcome, view}`; 409 in a mode that does not allow it, for re-sync, rotate or the manual form while the app is off, and for removing a live client; 502 when the provider refuses. An app row carries `sso_off` and `stale_client`; an outcome may carry a `warning` (an off whose `DELETE` the provider refused). |
| `GET /api/session` | `{sign_out_url}` when the setting has one, `{}` otherwise. |
| `PUT /api/settings/oidc/apps/{id}/manual` | `{client_id, client_secret}`, mode `manual` only. |

The same read-outs and levers are on the admin socket, for a shell on the box:
`maison oidc status`, `maison oidc check`, `maison oidc off|on <app>`,
`maison oidc resync|rotate <app>`, `maison oidc remove <app>`.

## Secrets

- `secrets.env`: one `name=value` per line, names `[a-z][a-z0-9_]*`, single-line values.
  Comments are kept on rewrite.
- A reference is a **whole value**: the string `${secret:smtp_pass}` resolves; a longer
  string containing it does not. A real password containing `${` is never misread.
- References are resolved at use, never stored resolved.
- **The API never returns a secret value.** It returns the reference itself, which is
  its own mask, or `********` for a password a box still carries literally. A client
  that sends either back unchanged keeps the stored secret; an empty value deletes it.
- A password typed into *Settings → Notifications* is stored as `smtp_pass` and the
  setting saves the reference. At boot, a literal password left in `settings.json` from
  an older version is moved into `secrets.env` the same way.
- Releasing a managed setting deletes the secrets its value referenced.

## The admin socket and the `maison` CLI

The deployment manages settings through a unix socket inside the container
(`ADMIN_SOCKET`, default `/run/maison/admin.sock`, mode 0600), never over HTTP. The HTTP
API is answered to whoever the gate in front lets in (and, without the gate's assertion
key, to every app on the shared network), so it must not be able to change who owns a
setting or write a secret. The socket is neither on the network nor on the `/DATA`
mount, and it never asks for the gate's assertion.

Its boundary is "can run code in this container". App scripts also run in this container,
but they already have the Docker socket, which means root on the host, so the socket
gives them nothing new.

`maison` with no command is the server, not the CLI. Typed into `docker exec maison-app`,
it stops at once on the HTTP port the running Maison holds, before it touches anything.
The server binds that port before it reads or writes any state. A server that does
start leaves alone an admin socket another Maison still answers on, and replaces only
a leftover file nobody answers on. Before 1.1.149 a stray `maison` replaced the live
socket and then exited, which left the running server unreachable from the CLI until
a restart.

```sh
docker exec -i maison-app maison secret set feedback_token <<<"$FEEDBACK_TOKEN"
docker exec -i maison-app maison settings set feedback --owner yundera \
  <<<'{"url":"http://admin-app/api/feedback/ingest","token":"${secret:feedback_token}"}'
docker exec maison-app maison settings release feedback
docker exec maison-app maison stores ensure https://github.com/Yundera/AppStore/archive/refs/heads/main.zip
docker exec maison-app maison settings get
```

| Command | Effect |
|---|---|
| `settings get` | The settings as the API shows them (secrets masked, owners named). |
| `settings set <name> --owner <o>` | Manage a setting. Value is JSON on stdin, decoded strictly: an unknown field, an invalid value or a reference to a missing secret is refused. |
| `settings release <name>` | Clear the value, unmanage it, delete its secrets. **A no-op if the setting is not managed**, so a deployment can call it every night while its feature is off without touching a user's value. |
| `secret set <name>` / `secret rm <name>` | Store (value on stdin, one trailing newline dropped) / delete a secret. |
| `stores ensure <url>` | Add the store unless it is already listed; the catalog refreshes in the background. |
| `apps list` | The JSON `GET /api/apps` returns: every tile, with `installing` and `install_error`. |
| `apps install <ref>` | Install a store app exactly as the dashboard's Install button does. `<ref>` is the store deep link's grammar: `Guide`, `Apps/Guide` or `<store-url>/-/Apps/Guide`. Answers `{"id":"<project>"}` once Maison accepted the install, which then runs in the background (watch it with `apps list`). How template-root's first install preinstalls the box's default apps: over HTTP the install needs the gate's assertion, which a host script cannot mint. |
| `backup approve <engine>` | Approve a backup engine the deployment provisioned, without the container check the dashboard's Enable button makes. Idempotent. See backup.md › "The adapter image is provisioned, and approved before it runs". |
| `backup status` | The JSON `GET /api/backup/status` returns: every engine with `needs_secret`, `needs_recovery`, `connected`, … |
| `backup init <engine>` | Create the engine's repository with the password on stdin (one line, the line ending dropped), on storage that is waiting for one (`needs_secret`). The same rules as the dashboard's form: at least 16 characters, not mailed, recorded as held by the owner. See backup.md › "Choosing the password". |
| `backup recover <engine>` | Reattach to the repository the storage already holds, with its key on stdin (`needs_recovery`). |
| `incident set <id> --kind <k> [--severity warning\|critical] [--title …] [--detail …] [--action-url …] [--action-label …]` | Open or refresh a notification, as `POST /api/incidents` (incidents.md › "The inbound API"). The detail may come on stdin instead of `--detail`; nothing is read from a terminal. Idempotent: re-asserting an open incident is silent. How a host script reports — the mesh template's `auth.local-account`. |
| `incident clear <id>` | Resolve it, as `DELETE /api/incidents/{id}`. A no-op when it is not open, so a reporter can clear every night. |
| `auth status` | Maison's own sign-in: issuer, internal issuer, owner, pending setup, session and client counts. 409 without `MAISON_AUTH=builtin`. |
| `auth setup-code` | The code the setup page of a box without an owner asks for. |
| `auth password [<username>]` | Set the owner's password, on stdin; with a username on a box without an owner, create it. Every session ends, apps included (back-channel logout). The recovery path: there is no mail reset. |
| `auth issuer <origin>` | Change the issuer to `<origin>/oidc` and re-sync every app with single sign-on. |
| `auth sign-out` | End every session, apps included. |

Every command waits up to 30 s for the socket (a self-check runs right after
redeploying the container) and exits non-zero with the server's reason on any failure,
on stderr. The backup routes also answer a machine-readable code, which the CLI prints
in brackets — `maison: that key does not open these backups [wrong_key]`. The codes are
`wrong_key`, `too_short`, `not_confirmed`, `not_awaiting_secret` (the engine is not
waiting for a password or key — set up already, or in the other state),
`repository_exists` (init found a repository after all: recover it instead),
`not_supported`, `unknown_engine`, `invalid_body` and `engine_failed`. `backup init` and
`backup recover` wait for the engine verb to finish (up to 4 and 16 minutes).
An image that does not know a setting therefore fails visibly in the self-check log,
which the old `SMTP_*`/`FEEDBACK_*` variables never did: an older image ignored them.

Owner names are letters, digits and `-`, starting with a letter, and are shown to the
user ("Managed by Yundera").

## The gate's identity assertion

Maison authenticates no one: the gate in front of it is the boundary. But a gate is
not the only thing that can reach Maison's port when Maison shares a network with the
apps it installs. On a Yundera box every app is on `pcs`, beside `maison-app:8080`. A
forward-auth header such as `Remote-User` is something any of them can send, and so
is a dashboard `Host`.

`IDENTITY_ASSERTION_SECRET` closes that. It is the key an AppShield gate signs its
`X-AppShield-Assertion` with (AppShield's variable of the same name). When it is set,
every `/api` request and the `/ws` upgrade on a dashboard host need a valid assertion,
and anything else gets a 401. A valid assertion is HS256 under that key, `iss`
`appshield`, `aud` equal to `IDENTITY_ASSERTION_AUDIENCE` (default `maison`, the
gate's `APP_NAME`, which is its hostname), unexpired, with a `method`. The gate mints
a fresh one on every request it lets through, with a 60-second lifetime.

These do not ask for it:

- `/ping`, the SPA's files and the PWA surface. They carry no state, and the gate
  passes the manifest and icons without a session anyway.
- `/status/os`, when `OS_STATUS_FILE` is set ([below](#the-hosts-os-update-state-os_status_file)).
- The launch page, its probe and its start button on a stopped app's own host (the
  launch gate). The visitor there has not reached the dashboard. This is what a
  stopped app shows before any login.
- The `maison` CLI, which is on the admin socket and not HTTP.

When the key is unset, Maison trusts the network. That covers a standalone install
behind your own authenticating proxy, and a deployment that does not hand Maison the key
yet. A standalone install with no such proxy sets `MAISON_AUTH=builtin` instead
([below](#maisons-own-sign-in-maison_authbuiltin)). Maison says which mode it is in when it
boots.

## Maison's own sign-in (`MAISON_AUTH=builtin`)

For a box with no gate, no mesh template and no identity provider: Maison signs its owner
in itself and is the OpenID Connect provider of the apps it installs. One account, a
password, the authorization-code flow, RP-initiated and back-channel logout. For several
users or two-factor sign-in, connect an external provider in the `oidc` setting. Design and
decisions: [`standalone-oidc-study.md`](./standalone-oidc-study.md).

| Variable | |
|---|---|
| `MAISON_AUTH` | `builtin` turns it on. Unset: the behaviour above. |
| `MAISON_PUBLIC_URL` | The dashboard's https origin. Optional: unset, the origin the owner first signs in at becomes the issuer's. |
| `MAISON_INTERNAL_URL` | Where apps reach Maison on their shared network. Default `http://<container hostname>:8080`. |

- **First run.** The dashboard opens on `/oidc/setup`, which asks for a setup code: it is in
  Maison's log at boot and in `maison auth setup-code`. Nothing provisions apps until the
  owner exists; then every app with an `oidc` block is re-synced.
- **The dashboard** requires the session on every route but `/oidc/*`, `/ping`, `/assets/*`
  and the PWA files. The gate's assertion is not checked, even with its key set.
- **The apps** get their client from the built-in provider (issuer `<origin>/oidc`) unless
  the `oidc` setting provisions (`dcr` or `manual`). Clients are registered in process; no
  registration endpoint is on the network. Apps also receive `OIDC_INTERNAL_ISSUER_URL`.
- **The issuer is recorded once** and changed only by `maison auth issuer`, because relying
  parties refuse an issuer that moves.
- **Account:** `/oidc/account` (password, name, e-mail), linked from Settings › Single
  sign-on; `/api/session` returns it with the user and `sign_out_url: /oidc/logout`.
- **No domain** (ports mode): the apps share the dashboard's host, so browsers send them its
  session cookie. Allowed, with the standing incident `auth.shared-cookies` until the box gets
  a domain or an external provider.

## The host's OS-update state (`OS_STATUS_FILE`)

For an operator's uptime monitor. The deployment's nightly self-check writes a small JSON
file about the host's updates (the mesh template: `ensure-os-up-to-date.sh`, to
`/DATA/AppData/mesh/data/os-updates/status.json`), and `OS_STATUS_FILE` tells Maison where
it is. Maison then answers `GET /status/os` with no login, always 200:

```json
{"state": "ok", "checked_at": "2026-12-03T03:04:11Z"}
```

`state` is `ok` or a comma-separated list of reasons: `new-major` (Docker shipped a major
newer than the one the template holds), `patch-lag` (a patch of the held major is out and
still not installed), `new-debian` (Debian stable is newer than the host), `off`
(`MESH_OS_UPDATES=off`), `unmanaged` (no apt to compare with; an Ubuntu host reports the
Docker-major check alone). Maison adds `stale` when the last check
is over 36 hours old (the nightly run has stopped) and `unknown` when the file is missing,
unreadable or says anything off that list. Nothing else from the file is relayed: every box
answers on this path, so the answer carries no versions and no free text.

A monitor checks `state == "ok"`. The gate in front of Maison has to let the path through
(`ALLOWED_PATHS=status/os`; `health` is reserved by AppShield). Unset, the route does not
exist.

## The `X-Maison-Auth` response header

When a dashboard request arrives with the gate's identity, the response carries
`X-Maison-Auth: 1`. With `IDENTITY_ASSERTION_SECRET` set, that identity is a valid
assertion and nothing else. Without the key, it is the proxy's forward-auth header
(`Remote-User` or `X-Forwarded-User`, as AppShield, Authelia, oauth2-proxy and
Authentik send it). It names no user and changes nothing in Maison; it
lets whatever sits in front tell signed-in traffic apart, for instance a log reader that
keeps an intrusion detector from banning the user's own address.

Without the key it is only as trustworthy as the proxy. A deployment that lets a client
reach Maison without the proxy (which Maison never supports) lets the client claim an
identity too. App
hosts that Maison answers for while the app is down (the launch gate) never get it.

## Transition

These still work, and go away once every deployment manages the settings instead:

- `SMTP_*`: while `smtp` is **not managed**, the env transport is still the base layer
  under a user's `smtp` value (`EffectiveSMTP`). A managed `smtp` ignores it.
- `FEEDBACK_URL`/`FEEDBACK_TOKEN`: used while no `feedback` setting exists.
- `APPSTORE_URL`: the boot default for the store list, until `stores ensure` replaces it.
