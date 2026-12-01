package idp

import (
	"html/template"
	"log"
	"net/http"
)

// The provider's own pages: setup, sign-in, account, signed out, errors. Served by
// Go, not by the SPA, so they work before the dashboard can be reached and carry no
// script at all.

type page struct {
	Title    string
	Message  string
	Warning  string
	Error    string
	Done     string
	Form     string // "", login, setup, account
	CSRF     string
	Continue string
	Remember bool
	Username string
	Name     string
	Email    string
	Link     string
	LinkText string
}

func (p *IdP) warning() string {
	if p.cfg.Warning == nil {
		return ""
	}
	return p.cfg.Warning()
}

func (p *IdP) render(w http.ResponseWriter, status int, pg page) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	w.WriteHeader(status)
	if err := pageTmpl.Execute(w, pg); err != nil {
		log.Printf("idp: rendering %s: %v", pg.Title, err)
	}
}

func (p *IdP) errorPage(w http.ResponseWriter, status int, title, msg string) {
	p.render(w, status, page{Title: title, Error: msg, Link: "/", LinkText: "Go to the dashboard"})
}

var pageTmpl = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<title>{{.Title}} · Maison</title>
<style>
  :root { color-scheme: light dark; --bg:#f4f4f5; --card:#fff; --fg:#18181b; --muted:#71717a; --line:#e4e4e7; --accent:#2563eb; --err:#b91c1c; --errbg:#fef2f2; --ok:#15803d; --okbg:#f0fdf4; --warn:#92400e; --warnbg:#fffbeb; }
  @media (prefers-color-scheme: dark) { :root { --bg:#09090b; --card:#18181b; --fg:#fafafa; --muted:#a1a1aa; --line:#27272a; --accent:#60a5fa; --err:#fca5a5; --errbg:#450a0a; --ok:#86efac; --okbg:#052e16; --warn:#fcd34d; --warnbg:#451a03; } }
  * { box-sizing: border-box; }
  body { margin:0; min-height:100vh; display:grid; place-items:center; background:var(--bg); color:var(--fg); font:15px/1.5 system-ui, -apple-system, "Segoe UI", Roboto, sans-serif; padding:24px; }
  main { width:100%; max-width:380px; background:var(--card); border:1px solid var(--line); border-radius:14px; padding:28px; }
  h1 { font-size:20px; margin:0 0 4px; }
  h2 { font-size:15px; margin:24px 0 8px; }
  p { margin:0 0 16px; color:var(--muted); }
  label { display:block; font-size:13px; font-weight:600; margin:12px 0 4px; }
  input[type=text], input[type=password], input[type=email] { width:100%; padding:9px 11px; border:1px solid var(--line); border-radius:8px; background:transparent; color:inherit; font:inherit; }
  input:focus { outline:2px solid var(--accent); outline-offset:1px; }
  .check { display:flex; gap:8px; align-items:center; font-weight:400; margin-top:14px; }
  button { margin-top:18px; width:100%; padding:10px; border:0; border-radius:8px; background:var(--accent); color:#fff; font:inherit; font-weight:600; cursor:pointer; }
  .note { padding:10px 12px; border-radius:8px; font-size:14px; margin:0 0 16px; }
  .err { background:var(--errbg); color:var(--err); }
  .ok { background:var(--okbg); color:var(--ok); }
  .warn { background:var(--warnbg); color:var(--warn); }
  .hint { font-size:12px; color:var(--muted); margin-top:4px; }
  a { color:var(--accent); }
  .foot { margin-top:20px; font-size:14px; text-align:center; }
</style>
</head>
<body>
<main>
  <h1>{{.Title}}</h1>
  {{if .Message}}<p>{{.Message}}</p>{{end}}
  {{if .Warning}}<div class="note warn">{{.Warning}}</div>{{end}}
  {{if .Error}}<div class="note err" role="alert">{{.Error}}</div>{{end}}
  {{if .Done}}<div class="note ok" role="status">{{.Done}}</div>{{end}}

  {{if eq .Form "login"}}
  <form method="post" action="/oidc/login">
    <input type="hidden" name="csrf" value="{{.CSRF}}">
    <input type="hidden" name="continue" value="{{.Continue}}">
    <label for="u">Username</label>
    <input id="u" type="text" name="username" autocomplete="username" autocapitalize="off" spellcheck="false" required autofocus>
    <label for="p">Password</label>
    <input id="p" type="password" name="password" autocomplete="current-password" required>
    <label class="check"><input type="checkbox" name="remember" value="1"{{if .Remember}} checked{{end}}> Remember me on this device</label>
    <button type="submit">Sign in</button>
  </form>
  <p class="foot hint">Forgot it? On the server: <code>docker exec -i &lt;maison&gt; maison auth password</code></p>
  {{end}}

  {{if eq .Form "setup"}}
  <form method="post" action="/oidc/setup">
    <input type="hidden" name="csrf" value="{{.CSRF}}">
    <label for="c">Setup code</label>
    <input id="c" type="text" name="setup_code" autocomplete="off" autocapitalize="characters" spellcheck="false" required autofocus>
    <div class="hint">Printed in Maison's log at startup (<code>docker logs &lt;maison&gt;</code>), or run <code>maison auth setup-code</code> in its container.</div>
    <label for="u">Username</label>
    <input id="u" type="text" name="username" value="{{.Username}}" autocomplete="username" autocapitalize="off" spellcheck="false" required>
    <label for="p">Password</label>
    <input id="p" type="password" name="password" autocomplete="new-password" minlength="10" required>
    <div class="hint">At least 10 characters.</div>
    <label for="p2">Password, again</label>
    <input id="p2" type="password" name="password2" autocomplete="new-password" minlength="10" required>
    <button type="submit">Create the account</button>
  </form>
  {{end}}

  {{if eq .Form "account"}}
  <p>Signed in as <strong>{{.Username}}</strong>. This is the only account on this box; for several users or two-factor sign-in, connect an external identity provider in Settings › Single sign-on.</p>
  <form method="post" action="/oidc/account">
    <input type="hidden" name="csrf" value="{{.CSRF}}">
    <input type="hidden" name="action" value="profile">
    <h2>Profile</h2>
    <label for="n">Display name</label>
    <input id="n" type="text" name="name" value="{{.Name}}" autocomplete="name">
    <label for="e">E-mail</label>
    <input id="e" type="email" name="email" value="{{.Email}}" autocomplete="email">
    <div class="hint">Given to apps that ask for it.</div>
    <button type="submit">Save</button>
  </form>
  <form method="post" action="/oidc/account">
    <input type="hidden" name="csrf" value="{{.CSRF}}">
    <input type="hidden" name="action" value="password">
    <h2>Password</h2>
    <label for="cur">Current password</label>
    <input id="cur" type="password" name="current" autocomplete="current-password" required>
    <label for="p">New password</label>
    <input id="p" type="password" name="password" autocomplete="new-password" minlength="10" required>
    <label for="p2">New password, again</label>
    <input id="p2" type="password" name="password2" autocomplete="new-password" minlength="10" required>
    <button type="submit">Change the password</button>
  </form>
  <p class="foot"><a href="/oidc/logout">Sign out</a></p>
  {{end}}

  {{if .Link}}<p class="foot"><a href="{{.Link}}">{{.LinkText}}</a></p>{{end}}
</main>
</body>
</html>
`))
