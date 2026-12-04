# `.env.app` — what an app receives

CasaOS keeps the variables it needs to run and the variables it hands to the apps it
manages in **one environment**. You cannot tell, looking at a CasaOS container's env,
which half is which — and the two drift into each other.

Maison separates them:

| | Lives in | Owned by | Example |
|---|---|---|---|
| **What Maison needs to run** | Maison's own environment (`docker-compose.yml`) | Maison | `DATA_ROOT`, `APPSTORE_URL`, `HTTP_ADDR` |
| **What an app receives** | `.env.app` | the **deployment** | `APP_NET`, `APP_DOMAIN`, `APP_PUBLIC_IP_DASH`, `APP_DEFAULT_PASSWORD` |

Nothing is in both, so there is never a question of which one wins.

## The file

```
${DATA_ROOT}/AppData/maison/.env.app
```

`AppData/maison/` is Maison's own app directory — the same folder a deployment
installs the dashboard's compose stack into, and where Maison keeps its settings and
store cache. Everything Maison owns is in that one place, with no hidden sibling.

It is a plain `KEY=VALUE` file, and it belongs to the **deployment**, not to Maison:
on a Yundera PCS the orchestrator writes it at provisioning; on a plain install it is
the operator's to edit. Maison creates it once, with a documented default, and
**never overwrites it** — an upgrade that silently reverted the deployment's domain,
network and credentials would be a bad day.

An empty value means *the deployment does not have this*, and the key is skipped
rather than written blank: an app is better off with an unresolved `${APP_DOMAIN}` —
which `docker compose` reports — than a blank one, which silently routes it at
nothing.

## How it reaches an app

On install, and again on **every start**, Maison reads `.env.app` and ensures each
key in the app's own `.env`:

- a key already there is **set** to the current value, in the line it already occupies;
- a key that is missing is **appended**;
- **everything else is left alone** — a variable the operator added to an app's `.env`
  is theirs, and survives.

Keys are ensured one at a time, so neither file's ordering matters.

**Except the passwords.** `APP_DEFAULT_PASSWORD` and `DefaultPassword` are written into
an app's `.env` only when it has no value for them, and never refreshed. A domain
describes where the app runs; a password is something the app consumed once — its
admin account, its database — and is part of its data from then on. Refreshing it
would change nothing inside the app and break whatever connects to it. So an edit to
these in `.env.app` applies to apps installed **afterwards**; an installed app keeps
the one it has (change it in its own `.env`, knowingly, if you must).

**And only to an app that uses them.** The two are the box's *shared* password, so a
fresh install gets them only when something it ships still reads them: its compose,
its override, its seed tree or its scripts reference `$APP_DEFAULT_PASSWORD` /
`${DefaultPassword…}` other than as a [seed](./x-compose-app.md#seeded-secrets--moving-an-installed-app-off-a-shared-value).
A listing that moved to its own secrets names the old value only as a seed, and a
seed reads the app's *prior* `.env` — an installed app already has the key and keeps
it, a fresh install has none and generates its own. Handing that fresh install the
shared value anyway would serve nothing but to put it where every reader of
`AppData` finds it. The check is a plain text scan that errs wide: a comment naming
the variable counts, so the worst a false positive costs is what every app paid
before.

Also written on every start are the app's **own address** — `APP_URL`, `APP_HOST`,
`ROUTE_<NAME>_URL` / `_HOST`, the lists of every address `APP_URLS` / `APP_HOSTS` /
`ROUTE_<NAME>_URLS` / `_HOSTS` and `APP_HOST_SUFFIXES` (read by AppShield 4.x gates), and in ports mode
`APP_BIND` / `APP_PORT_<NAME>` —
computed from its routes and the box's routing setting; see
[`routing.md`](./routing.md#the-apps-own-address).

Merged in alongside are the few variables Maison computes per app and per install,
which a deployment cannot state: `AppID`, `PUID`, `PGID`, `TZ`, `DATA_ROOT`,
`DATA_HOST_PATH`. Setting those in `.env.app` has no effect.

## Why it is re-applied on every start

Because an app is installed against one deployment and started against whatever that
deployment has since **become** — a new app network, a new data root, a new domain,
a new public IP. None of that invalidates the app's own configuration, so none of it
should stop the app from starting.

This is why a store app's compose refers to its surroundings only through
`${APP_NET}`, `${DATA_ROOT}`, `${APP_DOMAIN}` … and **never** through a resolved
literal. The literal is the bug: it freezes the app to the deployment it happened to
be installed on, and moving the box leaves every app unstartable with reinstall as
the only way out.

**The references are the store's to write, not Maison's to insert.** Maison used to
rewrite each app's `docker-compose.yml` — swapping `/DATA` for `${DATA_ROOT}` and
replacing the network the app declared with one of its own — before every up. That
made the file on disk differ from the file the store shipped, made a hand-run
`docker compose up` differ from an install, and, because the rewrite re-attached only
the main service, silently dropped every other service the app had put on the shared
network. It no longer happens: `docker-compose.yml` is the store's bytes, and Maison
writes only the override and this `.env`.

So a store app writes `${APP_NET:-pcs}` and `${DATA_ROOT:-/DATA}` itself — the
default keeping a bare `docker compose up` working outside Maison — `.env.app` says
what they currently are, and every start resolves the two afresh.

## Who can read it

Every `.env` Maison writes — each app's, and `.env.app` — is **`0600`, owned by
Maison's user** (root on a PCS). They hold secrets in plain text, and `AppData` is
reachable by more than Maison: an app that mounts the whole data root, a file share
running as `PUID`. Owner-only means the file is read and changed through Maison or
as root, nothing else.

Writes go through a temp file and a rename, so the new file is root's whoever
owned the old one. A file Maison did not write — created by hand, restored from a
backup with its old mode — is brought to `0600` on the app's next up (even when
nothing in it changed), and every app's at Maison's boot, so a stopped app is
reached too. A symlink is left alone.

A hand-run `docker compose up -d` in the app folder still works, with `sudo` —
which the Docker socket already amounts to.

## Why the values are written into the app's `.env`

Maison could just pass them to `docker compose` in its own process environment —
it already runs the command. But then the app folder would only work when *Maison*
brought it up.

Writing them into the `.env` is the point: a `docker compose up -d` you run by hand
in `AppData/<app>/` must bring the app up **exactly** as Maison does. The folder
stands on its own. That is the promise of the app model (see
[`app-model.md`](./app-model.md)), and it is also what makes an app debuggable
without the dashboard in the loop.

## Adding a variable

On a deployment that owns `.env.app` by hand, add a line to it. That is the whole
procedure: no rebuild, no code change. It reaches every app on its next start.

On a box whose deployment rewrites `.env.app` (a box running the mesh template, whose
self-check regenerates it every night), a line added there is gone the next morning.
The owner adds their variables on the dashboard instead, into `.env.app.user`, below.

## Editing it from the dashboard

**Settings › App environment** is built like every owner-first page
([`ux.md`](./ux.md)): what the owner looks for first, how it works in a fold.

- **First layer.** A status line saying apps get the box's settings by themselves (the
  domain they open under, and how many variables of the owner's own they also get),
  then **Your variables**: a list of name and value rows the owner can add to, change
  and remove. Those live in `.env.app.user`, in Maison's state directory beside
  `.env.app`. Only Maison writes that file; the deployment never touches it.
- **Advanced.** The box's variables from `.env.app`, read-only; the ones Maison sets
  per app (`AppID`, `PUID`, `PGID`, `TZ`, `DATA_ROOT`, `DATA_HOST_PATH`); the two
  files' paths; and, only where the deployment does not rewrite `.env.app`, the file
  itself in a text box, as before.

**Which box rewrites the file.** `MAISON_APPENV_MANAGED=1` in Maison's environment says
the deployment owns `.env.app` (the mesh template sets it). The page then shows the
file read-only, does not send its text, and `PUT /api/settings/appenv` answers 409.
Unset, the text box stays, for a plain install where the operator owns the file.

**The two files never set the same key.** `.env.app.user` refuses:

- a key `.env.app` states, even blank (the box's);
- a key Maison computes per app (it would be overwritten anyway);
- `APP_DEFAULT_PASSWORD` and `DefaultPassword` (the shared password apps no longer get);
- any `OIDC_*` (single sign-on writes those per app).

The form says so beside the row before the save; the server refuses it on the save
too (`appenv.CheckOwnerKey`). If the box later starts stating a key the owner already
had, the box's value is forwarded, and the row stays on the page marked as overridden.
`appenv.Load` merges the two files that way, and `KeySources` reports the owner's
keys as `owner`, locked in each app's Env tab like the box's.

**Removing a variable removes it from the apps.** `Sync` never deletes a key from an
app's `.env` on its own, so Maison records every value it ever forwarded from
`.env.app.user` (`app-env-forwarded.json`, owner-only, the last 20 per key). On an
app's next start, a variable no longer forwarded is taken out of its `.env` when the
app still holds one of those values. A value someone typed into the app's own `.env`
is different, so it stays.

**Secrets stay on the server.** A value whose name reads like a credential
(`PASSWORD`, `SECRET`, `TOKEN`, `_KEY`, …, `appenv.LooksSecret`) is not sent to
the page, in either list. An owner row of that kind comes back blank, and a save with
it still blank keeps the value on disk.

**Nothing restarts.** The variables land in each app's `.env` on that app's next
start, per the section above. Unlike the routing setting, which rewrites every app's
override and so must recreate containers to mean anything, there is nothing here that
recreating every container on the box would buy.

The raw editor, where it is offered, saves nothing it cannot read back: a line that is
not `KEY=VALUE`, a name that is not a shell identifier, a duplicated key are rejected
with the line number, and the file on disk is left untouched. A key Maison computes
per app is reported as having no effect rather than rejected.

An app's own `.env` (its settings window, Config › Env) is stricter. There the
password is the one the app was **installed with**, not a value you might still edit, so
`APP_DEFAULT_PASSWORD`, `DefaultPassword` and the app's declared
[`secrets`](./x-compose-app.md#secrets-and-variables) are shown as `••••` and locked.
Variables Maison or the box sets are locked as well, and the server enforces this on
every save, not just the UI.

`APP_DEFAULT_PASSWORD` is being phased out. Its successor is an app-declared
[`credentials`](./x-compose-app.md#credentials) block backed by a per-app secret, which
Maison shows the operator when the app is first opened. A listing moves an installed
app over with a [seeded secret](./x-compose-app.md#seeded-secrets--moving-an-installed-app-off-a-shared-value)
(`${APP_DEFAULT_PASSWORD}|alnum:32`), which keeps the value the app was set up with.

## Single sign-on for gated apps

Store apps that put an [AppShield](https://github.com/NSL-SH/AppShield) gate in front of
their backend never hardcode their SSO. From AppShield 5 a gate is an ordinary OIDC client,
so its listing declares the gate's paths in an [`oidc` block](./x-compose-app.md#oidc),
exactly as a native OIDC app does, and passes the variables through to the gate:

```yaml
services:
  myapp:                                     # the gate: container_name = the app id
    environment:
      OIDC_ISSUER_URL: "${OIDC_ISSUER_URL:-}"
      OIDC_CLIENT_ID: "${OIDC_CLIENT_ID:-}"
      OIDC_CLIENT_SECRET: "${OIDC_CLIENT_SECRET:-}"
      OIDC_INTERNAL_ISSUER_URL: "${OIDC_INTERNAL_ISSUER_URL:-}"
      OIDC_SCOPES: "openid,profile,email,groups"
      PASSWORD: "${APPSHIELD_PASSWORD:-}"    # a per-app Maison secret
      PUBLIC_URL: "${APP_URLS:-}"            # every address the app is served at
x-compose-app:
  oidc:
    callbacks: [/AppShield/sso/callback]
    post_logout: [/AppShield/logged-out]
    backchannel_logout: /AppShield/sso/backchannel-logout
    scopes: [openid, profile, email, groups]
```

So what the box offers decides how every gated app signs in:

| The box has | Gated apps get |
|---|---|
| the managed `oidc` setting ([`config.md`](./config.md#single-sign-on-for-native-oidc-apps)), as the mesh template's `auth` stack sets it | **A client per app**, registered by Maison and written into the app's `.env` on every up, with `OIDC_INTERNAL_ISSUER_URL` when the setting names Dex's internal address, so the gate's token exchange stays on the box. The password becomes a break-glass fallback, and the per-app off switch works as for any app with an `oidc` block. |
| no managed setting, and `OIDC_ISSUER_URL`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET` in `.env.app` | SSO with your own provider (Keycloak, Authentik, …) through **one client shared by every app**. Register each app's `https://<host>/AppShield/sso/callback` at the provider, for every address in its `APP_URLS`. |
| Maison's own sign-in (`MAISON_AUTH=builtin`, a standalone install; [`config.md`](./config.md#maisons-own-sign-in-maison_authbuiltin)) | **A client per app at Maison itself**, exactly as with the managed setting: the owner's one account signs in to every gated app. |
| neither (a bare Maison install without `MAISON_AUTH=builtin`) | **A password per app**, generated by Maison and shown when the tile is first opened (and in its menu's Credentials afterwards). Nothing runs open. This row is going away with `APPSHIELD_PASSWORD`: a gate then generates its own password into its log, so a box like this should run `MAISON_AUTH=builtin`. |

With both, the app's own client wins: Maison writes it after copying `.env.app` in. After
an edit of `.env.app`, stop and start the gated apps (a restart does not re-read the env).

Back-channel logout is POSTed to the container named after the app (`http://<app id><path>`)
when the app has one, else to its main service (the service of its first web-UI route).
The store names the gate after the app, so that is the gate even when an app router sits
in front of it and is the main service. The order matters with the mesh registrar: it
accepts no other internal host than the client id, so registering `http://<app>-router/…`
was refused and the app came up without SSO.

`OIDC_REGISTRAR_URL` (`http://auth-registrar:9092`) is the AppShield 4.x way: the gate asked
the mesh template's registrar for a client on its first login. AppShield 5 removed that mode
and refuses to boot with it set, so a 5.x listing does not pass it through. Maison still
copies it from `.env.app` for listings not yet migrated, and still counts it as "this box has
single sign-on" for [`prompt: false` credentials](./x-compose-app.md#credentials).

Known limit of the shared client: back-channel logout (one sign-out ending every app)
works for one app only, and every app's callbacks must be registered at the provider by
hand. See the [AppShield genericity study](https://github.com/NSL-SH/AppShield/blob/main/docs/study/genericity-and-platform-coupling.md).
Gates from AppShield 4.2 also keep separate sessions on a box without a domain, where
every app shares the box's IP (4.1 gates signed each other out).

### Native OIDC apps

An app that speaks OIDC itself (Immich, …) does not read its SSO from this file. It
declares an [`oidc` block](./x-compose-app.md#oidc), and **Maison** gives it a client of
its own at the deployment's identity provider, configured by the managed `oidc` setting
([`config.md`](./config.md#single-sign-on-for-native-oidc-apps)), not by `.env.app`:

| | Gated apps (AppShield 5) | Native OIDC apps |
|---|---|---|
| Declares | an AppShield service passing `OIDC_*: ${OIDC_*:-}` through, and `x-compose-app.oidc` (the gate's paths) | `x-compose-app.oidc` (callback paths) |
| Configured by | the managed `oidc` setting, else a shared client in `.env.app` | the managed `oidc` setting |
| Client | one per app, registered by Maison (or the one shared client) | one per app, registered by Maison |
| Variables | written per app, as for a native app; else from `.env.app` | written per app: `OIDC_ISSUER_URL`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`, `OIDC_DISCOVERY_URL` |
| Per-app off switch | Settings › Single sign-on, `maison oidc off\|on <app>`: the gate falls back to its password | Settings › Single sign-on, `maison oidc off\|on <app>`: while off the app gets none of its own `OIDC_*` **and none of this file's `OIDC_*`** either |

When the owner turns single sign-on off for an app with an `oidc` block, Maison removes the
`OIDC_*` this file sets from that app's `.env` on every up, after syncing the rest of
the file, so a deployment-wide client (or registrar address) set here does not sign that
app in either. Every other app keeps receiving them. See
[`config.md`](./config.md#the-sso-settings-page).

The per-app values are written on every up after this file is applied, so a
deployment-wide `OIDC_ISSUER_URL` here is replaced in every app that declares `oidc` and
got a client of its own.

## The default

```sh
APP_NET=mesh                 # the external network apps are attached to
APP_DOMAIN=                  # the deployment's base domain
APP_PUBLIC_IP=               # …and its public IP, in the spellings the store uses
APP_PUBLIC_IP_DASH=
APP_PUBLIC_IPV4=
APP_PUBLIC_IPV4_DASH=
APP_PUBLIC_IPV6=
APP_PUBLIC_IPV6_DASH=
domain=                      # lowercase alias: some x-compose-app webui-host use it
APP_EMAIL=
APP_DEFAULT_PASSWORD=changeme-please
DefaultUserName=admin
DefaultPassword=changeme-please
```

That default describes a standalone local install: apps on Maison's own `mesh`
network, no domain, so no reachable web address. The password is a placeholder, the
same on every plain install, and 12+ characters because apps that enforce a minimum
are the norm (FileBrowser refuses anything shorter). Change it before installing
anything you expose. A PCS overwrites it with
`APP_NET=pcs` and its real domain and IP; `dev/docker-compose.yml` does the same
through its `appenv` init container.

## A note on `REF_*`

CasaOS used `REF_SCHEME` / `REF_PORT` / `REF_DOMAIN` / `REF_SEPARATOR` to *synthesize*
an app's web-UI URL as `scheme://<app><sep><domain>:<port>` (`casa-img`,
`route/v2/appstore_pcs.go`). Maison replaced that mechanism entirely with
`x-compose-app`'s `webui-host` / `webui-scheme` / `webui-port` (see
[`x-compose-app.md`](./x-compose-app.md)), so those variables have no consumer here
and are gone. `REF_NET` and `REF_DOMAIN` were duplicates of `APP_NET` and
`APP_DOMAIN`, which a PCS already sets; they are gone too.

A `REF_*` line left over in an old app's `.env` is inert — nothing interpolates it —
and Maison leaves it alone rather than deleting a line it no longer owns.
