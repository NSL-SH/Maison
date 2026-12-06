# UX: the owner first, the details second

Maison is built for people who are not technical. The owner of a box should be
able to use every page without knowing what an issuer, a client ID or a compose
project is. The technical facts still matter, both to the person who helps that
owner and to an owner who does know, so they stay in the page. They come
second.

This applies to every Maison page. Pages are being moved to it one by one. Built this
way so far, and the models to copy:

- Settings › Single sign-on (`web/src/lib/components/settings/SsoSection.svelte`): a
  list of items with a switch each, and a configuration form.
- Settings › Backups (`web/src/lib/components/settings/BackupsSection.svelte`): a
  status with several sources (one row per destination), owner tasks that block
  everything else, and settings per tab.
- Settings › Routing (`web/src/lib/components/settings/RoutingSection.svelte`): a page
  that was nothing but a configuration form. It had no first layer to move up, so one
  was written: what the setting results in for the owner (whether apps can be opened,
  from where, amber when they are open to the internet behind their own login only)
  and each app's address as a link. The form moved, whole, into the fold.
- Settings › Notifications (`web/src/lib/components/settings/NotificationsSection.svelte`):
  the status line answers two questions at once, is anything wrong and will the owner
  hear about it away from the dashboard. It counts every open problem, including ones
  already marked seen. Marking a problem seen does not fix it. The one field an owner
  fills in (the address alerts go to) and the test button stay up front. The mail
  server and the per-kind list of what is emailed go in the fold. A missing mail
  server keeps its warning up front. The fold opens by itself only when the owner is
  the one who can set a server up.

- Settings › App environment (`web/src/lib/components/settings/AppEnvSection.svelte`):
  a status line (apps get the box's settings by themselves, at which domain), then
  the one list the owner edits, their own variables. The box's variables, the ones
  Maison sets per app and the raw file go in the fold.

A page that is only settings still has a first layer: the effect of those settings,
said in the owner's words and shown on their own things.

## Two layers

**Layer 1: what the owner looks for.** It is visible as soon as the page opens.

- **Is it working?** One status line: a coloured dot, a short sentence in plain
  words and, when needed, a second sentence that says what this means for the
  owner ("Apps may not let you sign in"). Green when it works, amber when it works
  but something needs a look, red when it is broken, grey when it is off.
  Amber also covers a risk that is not a failure: backups that succeed but can only
  be read with a key no copy of which has left the box are not green.
- **What is it about?** The things the owner knows by name: their apps, with the
  app's icon and name, never a project id or a container name.
- **What can I do?** The few actions an owner actually takes: an On/Off switch, Sign
  out, Manage accounts, Back up now, Restore. As buttons, not links in a table.
- **What must I do?** A step only the owner can take, without which nothing works
  (enter the backup key on a rebuilt box, choose a password, approve an engine, save
  a key that exists nowhere else), gets its own card at the top of the section it
  belongs to, with an amber left edge, above the section's content. It is not left
  in a settings fold for the owner to find.

**Layer 2: how it works.** One click away, folded by default.

- Per item, a chevron on its row opens its details: IDs, URLs, timestamps and
  the repair actions (re-sync, rotate, remove).
- Per page, an **Advanced** section at the bottom (`<details>`) holds the
  connection details, live probe results and the configuration form.

**Long lists fold too.** A box can have forty apps, so a list that gets one row per
app (a backup run's report, what a destination holds) is folded behind a summary
line by default. That line says what the rows would have said ("36 of 36 saved", "10
backups · 8 GB"). What the owner must see stays outside the fold: the item running
now and every item that failed. Things the owner thinks of as the same kind get the
same row: on the Backups page "Your files" is one more folded row above the apps, not
a section of its own. Past about eight items the list also gets a filter by the name
the owner knows and a sort (by name to find one, by size to see what fills the disk).

A figure the system does not know is left out, not shown as zero: an engine that does
not report a backup's size gets no size, not "0 B".

Nothing is removed by moving it into layer 2. Everything the page could do before
it still does: the change is order and visibility, never function.

## When layer 2 opens without a click

Folding hides things, so the page must never hide what the owner has to act on.
A fold opens without a click when:

- **Something is wrong with an item.** An app with an open incident, a stale client
  or a configuration problem opens its row. The page's status line also says how
  many items need a look. A failed target in a backup run's report shows with the
  report folded; an interrupted restore opens "Your files".
- **A filter is typed.** A match hidden in a fold is no match, so the folded block it
  is in (Uninstalled apps on the Backups page) opens.
- **The fix is in it.** Nothing is set up yet, or the configuration is broken (on
  the SSO page: no provider, or a token that does not resolve), so Advanced opens.
- **It holds unsaved edits.** A form with changes stays open, so closing it cannot
  hide them.

A fold the owner opened or closed by hand stays as they left it while the page is
open.

The other way round, a block that the owner's own action would move back into
layer 2 stays where it is for the rest of the visit. Mailing the backup key ends the
risk that put the key card up front; moving the card into the fold at that moment
would take the "sent to …" receipt with it.

## Writing for layer 1

- Say what the owner sees, not what the system does: "Can't reach the sign-in
  service", not "Discovery does not answer".
- No protocol names, RFC numbers or field names. Those belong in layer 2, where
  they are useful.
- One sentence, two at most. If it needs a paragraph, the paragraph goes in layer 2,
  or in an `InfoTip` beside the heading it explains (how the nightly run works, what
  a backup is and is not).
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
  (`bind:open`). Style its own summary as `.advanced > summary`: a fold may hold a
  smaller fold of its own (Change the key), and a descendant selector restyles that
  one too and hides its arrow.
- A child component's card (`UserDataCard`) is not reached by `.card + .card` in
  the parent's scoped CSS: space the card before it explicitly.
- Use the theme tokens (`--text`, `--text-muted`, `--border`, `--surface-*`) rather
  than literal colours, so the page reads in both themes.
