<script lang="ts">
  /**
   * Settings › Notifications — what is wrong with the box, and where it gets sent.
   *
   * Four cards, in the order the questions are asked: what is wrong now, where
   * should I be told, what should I not be told about, and what else I want to hear.
   *
   * The incident list comes first deliberately. Mail is secondary here and always
   * will be: a PCS relays through whatever the deployment gave it, into a consumer
   * mailbox that may file it as spam, and none of that is visible from this box. The
   * page and the badge are the surface that cannot silently fail.
   *
   * Two layers (docs/ux.md). First: one status line (anything wrong, and whether the
   * owner hears of it away from the dashboard), what needs attention, and the email
   * card an owner fills in (their address, a test, the opt-in activity mails). Then,
   * folded: the mail server itself and the per-kind list of which alerts are emailed.
   * A missing mail server is not hidden in the fold: its warning stays up front, and
   * the fold opens by itself when the owner is the one who can set a server up.
   */
  import { t } from '../../i18n'
  import ManagedNotice from './ManagedNotice.svelte'
  import InfoTip from '../InfoTip.svelte'
  import { settings, isStoredSecret } from '../../stores/settings'
  import {
    incidents,
    subscribeIncidents,
    loadIncidents,
    ackIncident,
    dismissIncident,
    muteKind,
    announceKind,
    sendTestNotification,
    KNOWN_KINDS,
    ACTIVITY_KINDS,
    HISTORY_KINDS,
    incidentLabel,
    incidentActionLabel,
    followIncidentAction,
    type Incident,
  } from '../../stores/incidents'

  let busy = $state(false)
  let error = $state('')
  let note = $state('')
  let showResolved = $state(false)

  // Whether the register has answered once: until then the store holds its empty
  // default, which would read as "no mail server" in the status line.
  let loaded = $state(false)
  loadIncidents().finally(() => (loaded = true))
  $effect(() => subscribeIncidents())

  const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

  async function act(fn: () => Promise<unknown>, ok = '') {
    busy = true
    error = ''
    note = ''
    try {
      await fn()
      note = ok
    } catch (e) {
      error = message(e)
    } finally {
      busy = false
    }
  }

  const test = () => act(sendTestNotification, $t('notifications_test_sent'))

  // The SMTP block rides the debounced /api/settings save, like every other
  // preference on this page — `settings.update` is the save. It is a pointer on the
  // server (`*notify.SMTP`) so that "deliberately emptied" stays distinguishable from
  // "never set", which is why this seeds a whole object rather than a field at a time.
  const smtp = $derived(
    $settings.smtp ?? { host: '', port: 587, from: '', to: '', user: '', pass: '', security: '' },
  )

  // Owned by the deployment: shown, never editable (the server drops an edit anyway).
  const smtpOwner = $derived($settings.managed?.smtp ?? '')
  // The server never sends a stored password back, only a reference to it; the field
  // then shows empty with a "saved" placeholder, and typing replaces it.
  const passSaved = $derived(isStoredSecret(smtp.pass))

  function setSmtp(patch: Partial<typeof smtp>) {
    settings.update((s) => ({ ...s, smtp: { ...smtp, ...patch } }))
  }

  /** The localised label for an incident, falling back to the server's English title.
   *  A kind reported by another PCS component through the inbound API has no
   *  translation here and never will, so the fallback is the normal path for those
   *  rather than an error case. */
  const label = (inc: Incident) => incidentLabel($t, inc)

  function when(iso: string): string {
    const d = new Date(iso)
    return Number.isNaN(d.getTime()) ? '' : d.toLocaleString()
  }

  const kindName = (kind: string) => {
    const key = `incident_${kind}_name`
    const out = $t(key)
    return out === key ? kind : out
  }

  const open = $derived($incidents.open)
  const recent = $derived($incidents.recent)
  // Kinds this build knows, plus anything already seen that it does not — so an
  // incident raised by another component becomes mutable once it has happened.
  // The resource alerts read the recorded history; with it off they are never judged.
  const historyOff = $derived($settings.metrics_history === false)

  const kinds = $derived([
    ...new Set([
      ...KNOWN_KINDS,
      ...open.map((i) => i.kind),
      ...recent.map((i) => i.kind),
      ...Object.keys($incidents.muted),
    ]),
  ])

  // ── The two layers (docs/ux.md) ─────────────────────────────────────────────────

  /** The status line: is anything wrong, and does the owner hear about it away from
   *  the dashboard. Counts everything open, seen or not: marking a problem seen does
   *  not fix it, and a green line above the "Needs attention" card would be a lie. */
  type Summary = { tone: 'ok' | 'warn' | 'bad'; title: string; text: string }
  const summary = $derived.by((): Summary => {
    const n = open.length
    const critical = open.filter((i) => i.severity === 'critical').length
    const where = !loaded
      ? ''
      : $incidents.mail_configured
      ? smtp.to
        ? $t('notifications_sum_mailed_to', { to: smtp.to })
        : $t('notifications_sum_mailed')
      : $t('notifications_sum_not_mailed')
    if (critical) return { tone: 'bad', title: $t(`notifications_sum_problems_${n === 1 ? 'one' : 'other'}`, { n: String(n) }), text: where }
    if (n) return { tone: 'warn', title: $t(`notifications_sum_look_${n === 1 ? 'one' : 'other'}`, { n: String(n) }), text: where }
    return { tone: 'ok', title: $t('notifications_sum_ok'), text: where }
  })

  /** The mail-server fold. Opens by itself when nothing can be emailed and the owner
   *  is the one who can set a server up — judged once the register has answered,
   *  since the store's empty default says "no mail" before it has. */
  let advancedOpen = $state(false)
  $effect(() => {
    if (loaded && !$incidents.mail_configured && !smtpOwner) advancedOpen = true
  })
</script>

<!-- Earlier alerts: under the open ones when there are any, under the status line
     when everything is clear. -->
{#snippet history()}
  {#if recent.length > 0}
    <button class="link" onclick={() => (showResolved = !showResolved)}>
      {showResolved ? $t('notifications_hide_history') : $t('notifications_show_history', { n: String(recent.length) })}
    </button>
    {#if showResolved}
      <ul class="list history">
        {#each recent as inc (inc.id + inc.resolved)}
          <li class="inc">
            <span class="dot done"></span>
            <div class="body">
              <p class="title">{label(inc)}</p>
              <p class="meta">{$t(inc.dismissed ? 'notifications_dismissed' : 'notifications_cleared', { when: when(inc.resolved ?? '') })}</p>
            </div>
          </li>
        {/each}
      </ul>
    {/if}
  {/if}
{/snippet}

<header class="head">
  <h3>{$t('notifications')}<InfoTip text={$t('notifications_hint')} /></h3>
  <p class="hint">{$t('notifications_hint_short')}</p>
</header>

<!-- ── First layer: is anything wrong, and will I hear about it ─────────────────── -->
<section class="card status {summary.tone}">
  <div class="sline">
    <span class="sdot" aria-hidden="true"></span>
    <div class="stext">
      <strong>{summary.title}</strong>
      {#if summary.text}<span>{summary.text}</span>{/if}
    </div>
  </div>
  {#if open.length === 0}{@render history()}{/if}
</section>

{#if open.length > 0}
<section class="card">
  <h4>{$t('notifications_open')}</h4>
    <ul class="list">
      {#each open as inc (inc.id)}
        <li class="inc" class:acked={inc.acked}>
          <span class="dot" class:critical={inc.severity === 'critical'}></span>
          <div class="body">
            <p class="title">{label(inc)}</p>
            {#if inc.detail}<p class="detail">{inc.detail}</p>{/if}
            <p class="meta">{$t('notifications_since', { when: when(inc.since) })}</p>
          </div>
          <div class="row-actions">
            {#if inc.action_url}
              <button class="primary" onclick={() => followIncidentAction(inc)}>
                {incidentActionLabel($t, inc)}
              </button>
            {/if}
            {#if !inc.acked}
              <button disabled={busy} onclick={() => act(() => ackIncident(inc.id))}>
                {$t('notifications_ack')}
              </button>
            {/if}
            <button disabled={busy} onclick={() => act(() => dismissIncident(inc.id))}>
              {$t('notifications_dismiss')}
            </button>
          </div>
        </li>
      {/each}
    </ul>
  {@render history()}
</section>
{/if}

<!-- The email card: the two things an owner sets here (their address, and whether
     app installs are mailed too) and the test. The server behind it is folded below. -->
<section class="card">
  <h4>{$t('notifications_email')}<InfoTip text={$t('notifications_mail_hint')} /></h4>

  {#if !$incidents.mail_configured}
    <p class="warn">{smtpOwner ? $t('notifications_mail_unconfigured') : $t('notifications_mail_unconfigured_fix')}</p>
  {/if}

  <label class="row">
    <span>{$t('notifications_smtp_to')}</span>
    <input
      type="email"
      value={smtp.to ?? ''}
      disabled={busy || !!smtpOwner}
      placeholder={$t('notifications_to_placeholder')}
      oninput={(e) => setSmtp({ to: e.currentTarget.value })}
    />
  </label>
  {#if smtpOwner}<p class="hint quiet">{$t('notifications_set_up_by', { owner: smtpOwner })}</p>{/if}

  <div class="actions">
    <button disabled={busy} onclick={test}>{$t('notifications_test')}</button>
  </div>
  {#if error}<p class="err">{error}</p>{/if}
  {#if note}<p class="ok">{note}</p>{/if}

  <!-- Things that happened rather than things that are wrong: opt-in, and only ever
       mailed, so they sit with the address rather than with the alert list. -->
  <p class="also">{$t('notifications_also')}</p>
  <div class="kinds">
    {#each ACTIVITY_KINDS as kind (kind)}
      <label class="check">
        <input
          type="checkbox"
          checked={!!$incidents.announced?.[kind]}
          disabled={busy}
          onchange={(e) => act(() => announceKind(kind, e.currentTarget.checked))}
        />
        {kindName(kind)}
      </label>
    {/each}
  </div>
</section>

<!-- ── Second layer: the mail server, and which alerts are emailed ───────────────── -->
<details class="card advanced" bind:open={advancedOpen}>
  <summary>
    <span class="caret" aria-hidden="true">›</span>
    {$t('notifications_advanced')}
  </summary>
  <div class="adv">
    <h4>{$t('notifications_server')}</h4>
    {#if smtpOwner}
      <ManagedNotice owner={smtpOwner} />
    {/if}
    <div class="smtp-fields" class:managed={!!smtpOwner}>
      <label class="row">
        <span>{$t('notifications_smtp_host')}</span>
        <input
          value={smtp.host}
          disabled={busy || !!smtpOwner}
          placeholder={$t('notifications_smtp_host_placeholder')}
          oninput={(e) => setSmtp({ host: e.currentTarget.value })}
        />
      </label>
      <label class="row">
        <span>{$t('notifications_smtp_port')}</span>
        <input
          class="short"
          type="number"
          min="1"
          max="65535"
          value={smtp.port || 587}
          disabled={busy || !!smtpOwner}
          oninput={(e) => setSmtp({ port: Number(e.currentTarget.value) })}
        />
      </label>
      <label class="row">
        <span>{$t('notifications_smtp_security')}</span>
        <select value={smtp.security || 'starttls'} disabled={busy || !!smtpOwner} onchange={(e) => setSmtp({ security: e.currentTarget.value })}>
          <option value="starttls">STARTTLS</option>
          <option value="tls">TLS</option>
          <option value="none">{$t('notifications_smtp_security_none')}</option>
        </select>
      </label>
      <label class="row">
        <span>{$t('notifications_smtp_user')}</span>
        <input value={smtp.user ?? ''} disabled={busy || !!smtpOwner} oninput={(e) => setSmtp({ user: e.currentTarget.value })} />
      </label>
      <label class="row">
        <span>{$t('notifications_smtp_pass')}</span>
        <input
          type="password"
          value={passSaved ? '' : (smtp.pass ?? '')}
          placeholder={passSaved ? $t('notifications_smtp_pass_saved') : ''}
          disabled={busy || !!smtpOwner}
          oninput={(e) => setSmtp({ pass: e.currentTarget.value })}
        />
      </label>
      <label class="row">
        <span>{$t('notifications_smtp_from')}</span>
        <input value={smtp.from ?? ''} disabled={busy || !!smtpOwner} oninput={(e) => setSmtp({ from: e.currentTarget.value })} />
      </label>
    </div>
    {#if !smtpOwner}<p class="hint">{$t('notifications_smtp_inherit_hint')}</p>{/if}

    <h4 class="gap">{$t('notifications_mute')}</h4>
    <p class="hint">{$t('notifications_mute_hint')}</p>
    {#if historyOff}<p class="hint warn">{$t('notifications_needs_history')}</p>{/if}
    <div class="kinds">
      {#each kinds as kind (kind)}
        <label class="check">
          <input
            type="checkbox"
            checked={!$incidents.muted[kind]}
            disabled={busy}
            onchange={(e) => act(() => muteKind(kind, !e.currentTarget.checked))}
          />
          {kindName(kind)}
          {#if historyOff && HISTORY_KINDS.includes(kind)}
            <span class="off">({$t('notifications_history_off')})</span>
          {/if}
        </label>
      {/each}
    </div>
  </div>
</details>

<style>
  .head {
    max-width: 46rem;
    margin-bottom: 1rem;
  }
  .card {
    box-sizing: border-box;
    max-width: 46rem;
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: 12px;
    padding: 1rem 1.25rem;
    margin-bottom: 1rem;
    color: var(--text);
  }

  /* The status line (docs/ux.md). */
  .status {
    --tone: var(--grey-600);
    border-left: 4px solid var(--tone);
  }
  .status.ok {
    --tone: var(--dot-ok);
  }
  .status.warn {
    --tone: var(--progress-backup);
  }
  .status.bad {
    --tone: var(--red);
  }
  .sline {
    display: flex;
    align-items: center;
    gap: 0.75rem;
  }
  .sdot {
    flex: none;
    width: 0.7rem;
    height: 0.7rem;
    border-radius: 50%;
    background: var(--tone);
    box-shadow: 0 0 0 4px color-mix(in srgb, var(--tone) 20%, transparent);
  }
  .stext {
    display: flex;
    flex-direction: column;
    gap: 0.15rem;
    min-width: 0;
    font-size: 0.85rem;
    color: var(--text-muted);
    overflow-wrap: anywhere;
  }
  .stext strong {
    font-size: 0.95rem;
    color: var(--text);
  }
  .status .link {
    margin: 0.4rem 0 0 1.45rem;
  }
  .status .history {
    margin-left: 1.45rem;
  }

  /* The opt-in activity mails, under the address. */
  .also {
    margin: 1rem 0 0.25rem;
    font-size: 0.85rem;
    color: var(--text-muted);
  }
  .quiet {
    margin: -0.25rem 0 0.5rem;
    font-size: 0.8rem;
  }

  /* The mail-server fold. */
  .advanced {
    padding: 0;
  }
  .advanced > summary {
    list-style: none;
    display: flex;
    align-items: center;
    gap: 0.5rem;
    padding: 0.8rem 1.25rem;
    font-size: 0.88rem;
    font-weight: 600;
    color: var(--text-muted);
    cursor: pointer;
    user-select: none;
  }
  .advanced > summary::-webkit-details-marker {
    display: none;
  }
  .caret {
    display: inline-block;
    width: 0.75rem;
    transition: transform 0.12s ease;
  }
  .advanced[open] > summary .caret {
    transform: rotate(90deg);
  }
  .adv {
    padding: 0 1.25rem 1.1rem;
  }
  h4.gap {
    margin-top: 1.5rem;
  }
  h3 {
    margin: 0 0 0.25rem;
    font-size: 1.05rem;
    font-weight: 600;
    color: var(--text);
  }
  h4 {
    margin: 0 0 0.25rem;
    font-size: 0.95rem;
    font-weight: 600;
    color: var(--text);
  }
  .hint {
    margin: 0 0 0.75rem;
    font-size: 0.85rem;
    color: var(--text-muted);
    line-height: 1.5;
  }
  .warn {
    margin: 0 0 0.75rem;
    font-size: 0.85rem;
    color: var(--warning, #d29922);
  }
  .err {
    margin: 0.5rem 0 0;
    font-size: 0.85rem;
    color: var(--red);
  }
  p.ok {
    margin: 0.5rem 0 0;
    font-size: 0.85rem;
    color: var(--text-muted);
  }

  .list {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .inc {
    display: flex;
    align-items: flex-start;
    gap: 0.7rem;
    padding: 0.7rem 0;
    border-top: 1px solid var(--border);
  }
  .inc:first-child {
    border-top: 0;
  }
  .inc.acked {
    opacity: 0.6;
  }
  /* Same 8px dot the tiles use for app status, so "something is wrong" reads the
     same way wherever it appears. */
  .dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    margin-top: 0.35rem;
    flex: none;
    background: var(--warning, #d29922);
  }
  .dot.critical {
    background: var(--red);
  }
  .dot.done {
    background: var(--border);
  }
  .body {
    flex: 1;
    min-width: 0;
  }
  .title {
    margin: 0;
    font-size: 0.9rem;
    font-weight: 600;
    color: var(--text);
  }
  .detail {
    margin: 0.2rem 0 0;
    font-size: 0.85rem;
    color: var(--text-muted);
    line-height: 1.5;
    /* The detail is written as prose with real paragraph breaks — what went wrong,
       then what to do about it — and collapsing them would run the two together. */
    white-space: pre-wrap;
  }
  .meta {
    margin: 0.25rem 0 0;
    font-size: 0.78rem;
    color: var(--text-muted);
  }
  .row-actions {
    display: flex;
    gap: 0.35rem;
    flex: none;
  }
  .history {
    margin-top: 0.5rem;
  }

  .row {
    display: flex;
    align-items: center;
    gap: 0.75rem;
    margin: 0.5rem 0;
  }
  .row > span:first-child {
    min-width: 9rem;
    font-size: 0.9rem;
  }
  .row input,
  .row select {
    flex: 1;
    min-width: 0;
  }
  .row input.short {
    flex: none;
    width: 6rem;
  }
  .check {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    margin: 0.3rem 0;
    font-size: 0.9rem;
    color: var(--text);
  }
  .warn {
    color: var(--warning, var(--text-muted));
  }
  .off {
    color: var(--text-muted);
    font-size: 0.8rem;
  }
  .kinds {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(13rem, 1fr));
    gap: 0.2rem 1rem;
  }

  input,
  select {
    background: var(--surface-2);
    color: var(--text);
    border: 1px solid var(--border);
    border-radius: 6px;
    padding: 0.35rem 0.5rem;
  }
  .actions {
    display: flex;
    gap: 0.5rem;
    margin-top: 0.9rem;
  }
  button {
    background: var(--surface-2);
    color: var(--text);
    border: 1px solid var(--border);
    border-radius: 6px;
    padding: 0.4rem 0.8rem;
    font-size: 0.85rem;
    cursor: pointer;
  }
  button:disabled {
    opacity: 0.5;
    cursor: default;
  }
  .link {
    background: none;
    border: 0;
    padding: 0.4rem 0;
    color: var(--text-muted);
    text-decoration: underline;
    font-size: 0.85rem;
  }
</style>
