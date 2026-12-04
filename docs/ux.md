# UX: the owner first, the details second

Maison is built for people who are not technical. The owner of a box should be
able to use every page without knowing what an issuer, a client ID or a compose
project is. The technical facts still matter, both to the person who helps that
owner and to an owner who does know, so they stay in the page. They come
second.

This applies to every Maison page. Pages are being moved to it one by one; Settings ›
Single sign-on (`web/src/lib/components/settings/SsoSection.svelte`) is the first
one built this way and is the model to copy.

## Two layers

**Layer 1: what the owner looks for.** It is visible as soon as the page opens.

- **Is it working?** One status line: a coloured dot, a short sentence in plain
  words and, when needed, a second sentence that says what this means for the
  owner ("Apps may not let you sign in"). Green when it works, amber when it works
  but something needs a look, red when it is broken, grey when it is off.
- **What is it about?** The things the owner knows by name: their apps, with the
  app's icon and name, never a project id or a container name.
- **What can I do?** The few actions an owner actually takes: an On/Off switch, Sign
  out, Manage accounts. As buttons, not links in a table.

**Layer 2: how it works.** One click away, folded by default.

- Per item, a chevron on its row opens its details: IDs, URLs, timestamps and
  the repair actions (re-sync, rotate, remove).
- Per page, an **Advanced** section at the bottom (`<details>`) holds the
  connection details, live probe results and the configuration form.

Nothing is removed by moving it into layer 2. Everything the page could do before
it still does: the change is order and visibility, never function.

## When layer 2 opens without a click

Folding hides things, so the page must never hide what the owner has to act on.
A fold opens without a click when:

- **Something is wrong with an item.** An app with an open incident, a stale client
  or a configuration problem opens its row. The page's status line also says how
  many items need a look.
- **The fix is in it.** Nothing is set up yet, or the configuration is broken (on
  the SSO page: no provider, or a token that does not resolve), so Advanced opens.
- **It holds unsaved edits.** A form with changes stays open, so closing it cannot
  hide them.

A fold the owner opened or closed by hand stays as they left it while the page is
open.

## Writing for layer 1

- Say what the owner sees, not what the system does: "Can't reach the sign-in
  service", not "Discovery does not answer".
- No protocol names, RFC numbers or field names. Those belong in layer 2, where
  they are useful.
- One sentence, two at most. If it needs a paragraph, the paragraph goes in layer 2.
- Status words are short and the same everywhere: *Connected*, *Problem*, *Off*,
  *Not connected yet*.

## Building it

- Status line: a `section.card.status` with a tone class (`ok` / `warn` / `bad` /
  `muted`) that sets `--tone`, which colours both the dot and the card's left
  border. Use `--dot-ok`, `--progress-backup` (amber), `--red` and `--grey-600`.
- Item row: icon (from the `apps` store by app id, with the initial as a
  fallback when there is none), name, a status pill, the switch, a chevron. The
  details render under the row, indented to the name.
- The confirmation an action asks for and its result stay in layer 1, under the
  row: the owner turned the switch, so they must see what it asked and what it did,
  even with the row folded.
- Advanced: a native `<details>` bound to a state, so the page can open it
  (`bind:open`).
- Use the theme tokens (`--text`, `--text-muted`, `--border`, `--surface-*`) rather
  than literal colours, so the page reads in both themes.
