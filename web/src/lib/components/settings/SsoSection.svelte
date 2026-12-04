<script lang="ts">
  // Settings › Single sign-on: how apps with native OpenID Connect sign in on this
  // box (internal/server/oidc.go).
  //
  // Two layers (docs/ux.md):
  //
  //  First, what an owner who is not technical needs:
  //  - One status line: working / not reaching the provider / off, from the oidc
  //    setting and a live check from the box (discovery answers, the registration
  //    endpoint is reachable; nothing is registered by the check). Manage accounts
  //    (the setting's account_url) and Sign out (its sign_out_url) beside it.
  //  - Apps: one row per installed app that declares x-compose-app `oidc`, with its
  //    icon, a plain status and the Single sign-on On/Off switch (durable: the app
  //    gets no client and no OIDC_* while off), confirmed in the page.
  //
  //  Then, one click away:
  //  - Per app, folded under its row: client, redirect URIs, last sync, its open
  //    app.oidc incident, Re-sync, Rotate secret, Remove client (stale client
  //    only) and, in mode manual, the URIs to register and the client id and
  //    secret to store. A row that needs attention opens itself.
  //  - Advanced, folded: the connection (mode, owner, issuer, the check's probes)
  //    and the setting itself, edited here on a box nobody manages, read-only and
  //    saying by whom when managed. It opens itself when there is something to do
  //    in it: no single sign-on set up, a token that does not resolve, unsaved
  //    edits.
  //
  // Provider-neutral: the page names no provider.
  import { onMount } from 'svelte'
  import { ApiError } from '../../api/client'
  import { apps, appOIDC } from '../../stores/apps'
  import {
    checkOIDC,
    loadOIDC,
    oidcAppAction,
    saveOIDC,
    saveOIDCManual,
    type OIDCAction,
    type OIDCAppRow,
    type OIDCCheck,
    type OIDCMode,
    type OIDCOutcome,
    type OIDCProbe,
    type OIDCSettingEdit,
    type OIDCView,
  } from '../../stores/settings'
  import { t } from '../../i18n'
  import ManagedNotice from './ManagedNotice.svelte'

  let view = $state<OIDCView | null>(null)
  let loading = $state(true)
  let error = $state('')

  let check = $state<OIDCCheck | null>(null)
  let checking = $state(false)
  let checkError = $state('')

  // The setting editor (unmanaged boxes).
  let draft = $state<OIDCSettingEdit>(blank())
  let saved = $state('')
  let saving = $state(false)
  let saveError = $state('')
  let savedNote = $state(false)

  // Per-app state: the action awaiting confirmation, the one running, and what the
  // last one did.
  let confirming = $state<{ id: string; action: OIDCAction } | null>(null)
  let running = $state('')
  let outcomes = $state<Record<string, { ok: boolean; text: string }>>({})

  // Mode manual: the open form per app, with the URIs fetched for it.
  let manualOpen = $state('')
  let manualURIs = $state<string[]>([])
  let manualProblem = $state('')
  let manualID = $state('')
  let manualSecret = $state('')
  let copied = $state('')

  // The second layer: rows the owner opened or closed by hand (otherwise a row is
  // open when it needs attention), and the Advanced fold.
  let rowOpen = $state<Record<string, boolean>>({})
  let advancedOpen = $state(false)

  const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

  function blank(): OIDCSettingEdit {
    return { mode: 'none', registration_endpoint: '', issuer: '', token: '', backchannel: 'off', account_url: '', sign_out_url: '' }
  }

  function toDraft(v: OIDCView): OIDCSettingEdit {
    // The built-in provider is not a value of the setting: it is what "none" means on
    // a box with Maison's own sign-in.
    if (v.mode === 'builtin') return blank()
    return {
      mode: v.mode,
      registration_endpoint: v.registration_endpoint ?? '',
      issuer: v.issuer ?? '',
      token: '',
      backchannel: v.backchannel || 'off',
      account_url: v.account_url ?? '',
      sign_out_url: v.sign_out_url ?? '',
    }
  }

  function adopt(v: OIDCView) {
    view = v
    draft = toDraft(v)
    saved = JSON.stringify(draft)
  }

  const managedBy = $derived(view?.managed_by ?? '')
  // Not before the first load: the blank draft is not an edit.
  const dirty = $derived(!!view && JSON.stringify(draft) !== saved)
  const tokenMissing = $derived(draft.mode === 'dcr' && !draft.token && !view?.token_set)
  const MODES: OIDCMode[] = ['dcr', 'manual', 'none']

  onMount(async () => {
    try {
      adopt(await loadOIDC())
      if (view && view.mode !== 'none') runCheck()
      // Nothing set up yet, or a token that does not resolve: the fix is in
      // Advanced, so it starts open.
      if (view && (view.mode === 'none' || (view.mode !== view.effective_mode && view.mode !== 'builtin'))) advancedOpen = true
    } catch (e) {
      error = message(e)
    } finally {
      loading = false
    }
  })

  // Unsaved edits keep Advanced open: closing it must not hide them.
  $effect(() => {
    if (dirty) advancedOpen = true
  })

  async function runCheck() {
    checking = true
    checkError = ''
    try {
      check = await checkOIDC()
    } catch (e) {
      checkError = message(e)
    } finally {
      checking = false
    }
  }

  async function save() {
    saving = true
    saveError = ''
    try {
      adopt(await saveOIDC(draft))
      savedNote = true
      setTimeout(() => (savedNote = false), 4000)
      check = null
      if (view && view.mode !== 'none') runCheck()
    } catch (e) {
      saveError = message(e)
    } finally {
      saving = false
    }
  }

  function describe(o: OIDCOutcome): string {
    const parts: string[] = []
    switch (o.action) {
      case 'off':
        parts.push($t('sso_done_off'))
        break
      case 'on':
        parts.push(o.client_id ? $t('sso_done_on_client', { client: o.client_id }) : $t('sso_done_on'))
        break
      case 'resync':
        parts.push(o.new_client ? $t('sso_done_resync_new', { client: o.client_id ?? '' }) : $t('sso_done_resync', { client: o.client_id ?? '' }))
        break
      case 'rotate':
        parts.push($t('sso_done_rotate', { client: o.client_id ?? '' }))
        break
      case 'remove':
        parts.push(o.client_id ? $t('sso_done_remove', { client: o.client_id }) : $t('sso_done_remove_none'))
        break
      case 'manual':
        parts.push($t('sso_done_manual', { client: o.client_id ?? '' }))
        break
    }
    if (o.restarted) parts.push($t('sso_done_restarted'))
    else if (o.secret_changed || o.action === 'manual' || o.action === 'off' || o.action === 'on') parts.push($t('sso_done_next_start'))
    if (o.warning) parts.push(o.warning)
    return parts.join(' ')
  }

  async function runAction(row: OIDCAppRow, action: OIDCAction) {
    confirming = null
    running = row.id
    try {
      const r = await oidcAppAction(row.id, action)
      view = r.view
      outcomes = { ...outcomes, [row.id]: { ok: true, text: describe(r.outcome) } }
    } catch (e) {
      // A failed action answers with the page's new state too (its incident).
      if (e instanceof ApiError && e.body?.view) view = e.body.view as OIDCView
      outcomes = { ...outcomes, [row.id]: { ok: false, text: message(e) } }
    } finally {
      running = ''
    }
  }

  async function openManual(row: OIDCAppRow) {
    if (manualOpen === row.id) {
      manualOpen = ''
      return
    }
    manualOpen = row.id
    manualURIs = []
    manualProblem = ''
    manualID = row.client_id ?? ''
    manualSecret = ''
    try {
      const info = await appOIDC(row.id)
      manualURIs = [...(info.redirect_uris ?? []), ...(info.post_logout_redirect_uris ?? [])]
      if (info.backchannel_logout_uri) manualURIs.push(info.backchannel_logout_uri)
      manualProblem = info.problem ?? ''
    } catch (e) {
      manualProblem = message(e)
    }
  }

  async function saveManual(row: OIDCAppRow) {
    running = row.id
    try {
      const r = await saveOIDCManual(row.id, manualID, manualSecret)
      view = r.view
      manualSecret = ''
      manualOpen = ''
      outcomes = { ...outcomes, [row.id]: { ok: true, text: describe(r.outcome) } }
    } catch (e) {
      outcomes = { ...outcomes, [row.id]: { ok: false, text: message(e) } }
    } finally {
      running = ''
    }
  }

  async function copy(text: string) {
    try {
      await navigator.clipboard.writeText(text)
      copied = text
      setTimeout(() => (copied = ''), 1500)
    } catch {
      /* no clipboard (plain http): the URI is selectable */
    }
  }

  function when(iso?: string): string {
    if (!iso) return '—'
    const d = new Date(iso)
    return isNaN(d.getTime()) ? '—' : d.toLocaleString()
  }

  function probeText(p: OIDCProbe): string {
    return p.ok ? $t('sso_check_ok', { status: p.status ? String(p.status) : '' }).trim() : p.detail || $t('sso_check_failed')
  }

  // Maison's own provider (MAISON_AUTH=builtin) provisions exactly like dcr.
  const canProvision = $derived(view?.effective_mode === 'dcr' || view?.effective_mode === 'builtin')
  const builtin = $derived(view?.mode === 'builtin')

  function confirmText(row: OIDCAppRow, action: OIDCAction): string {
    let text = $t(`sso_confirm_${action}`, { name: row.name })
    if (action === 'off' && view?.mode === 'manual') text += ' ' + $t('sso_confirm_off_manual')
    return text
  }

  // ── First layer ────────────────────────────────────────────────────────────

  // The installed apps' tiles, for each row's icon.
  const iconOf = $derived(new Map($apps.map((a) => [a.id, a.icon])))

  // A row needs attention when something is wrong with it: then its details open
  // without a click.
  function attention(row: OIDCAppRow): boolean {
    return !!row.incident || !!row.stale_client || (!!row.problem && !row.sso_off)
  }

  function isOpen(row: OIDCAppRow): boolean {
    return rowOpen[row.id] ?? (attention(row) || manualOpen === row.id)
  }

  function toggleRow(row: OIDCAppRow) {
    rowOpen = { ...rowOpen, [row.id]: !isOpen(row) }
  }

  type Pill = { tone: 'ok' | 'bad' | 'muted'; text: string }
  function pill(row: OIDCAppRow): Pill {
    if (row.sso_off || view?.mode === 'none') return { tone: 'muted', text: $t('sso_pill_own_login') }
    if (row.incident) return { tone: 'bad', text: $t('sso_pill_problem') }
    if (row.client_id) return { tone: 'ok', text: $t('sso_pill_connected') }
    return { tone: 'muted', text: $t('sso_pill_pending') }
  }

  // The status line: one sentence for the whole page, and its colour.
  type Summary = { tone: 'ok' | 'warn' | 'bad' | 'muted'; title: string; text: string }
  const summary = $derived.by((): Summary | null => {
    if (!view) return null
    if (view.mode === 'none') return { tone: 'muted', title: $t('sso_sum_off'), text: $t('sso_sum_off_text') }
    if (view.mode !== view.effective_mode) {
      return builtin
        ? { tone: 'warn', title: $t('sso_sum_pending'), text: $t('sso_builtin_pending') }
        : { tone: 'bad', title: $t('sso_sum_broken'), text: $t('sso_token_unresolved') }
    }
    if (checking && !check) return { tone: 'muted', title: $t('sso_checking'), text: '' }
    const failed = !!checkError || (check && (!check.discovery?.ok || (view.mode === 'dcr' && check.registration && !check.registration.ok)))
    if (failed) return { tone: 'bad', title: $t('sso_sum_unreachable'), text: $t('sso_sum_unreachable_text') }
    const hurt = view.apps.filter((r) => r.incident && !r.sso_off).length
    if (hurt) return { tone: 'warn', title: $t('sso_sum_ok'), text: $t('sso_sum_apps_problem', { count: String(hurt) }) }
    return { tone: 'ok', title: $t('sso_sum_ok'), text: $t('sso_sum_ok_text') }
  })
</script>

<header class="head">
  <h3>{$t('sso')}</h3>
  <p class="hint">{$t('sso_hint_short')}</p>
</header>

{#if loading}
  <p class="note">{$t('loading')}</p>
{:else if error}
  <p class="err">{error}</p>
{:else if view && summary}
  <!-- ── First layer: is it working, and the owner's own links ────────────── -->
  <section class="card status {summary.tone}">
    <div class="sline">
      <span class="dot" aria-hidden="true"></span>
      <div class="stext">
        <strong>{summary.title}</strong>
        {#if summary.text}<span>{summary.text}</span>{/if}
      </div>
      {#if view.mode !== 'none'}
        <button class="ghost small" disabled={checking} onclick={runCheck}>{checking ? '…' : $t('sso_check_again')}</button>
      {/if}
    </div>
    {#if view.account_url || view.sign_out_url}
      <div class="links">
        {#if view.account_url}
          <a class="btn" href={view.account_url} target="_blank" rel="noreferrer">{$t('sso_accounts_open')}</a>
        {/if}
        {#if view.sign_out_url}
          <!-- A plain top-level navigation: the sign-out is the gate's or the
               provider's, and it ends their session with its own redirects. -->
          <a class="btn" href={view.sign_out_url}>{$t('sso_sign_out_open')}</a>
        {/if}
      </div>
    {/if}
  </section>

  <!-- ── First layer: the apps ──────────────────────────────────────────── -->
  <section class="card">
    <h4>{$t('sso_apps')}</h4>
    {#if view.mode === 'manual'}
      <p class="hint">{$t('sso_apps_manual_hint')}</p>
    {/if}
    {#if view.apps.length === 0}
      <p class="note">{$t('sso_apps_empty')}</p>
    {:else}
      <ul class="apps">
        {#each view.apps as row (row.id)}
          {@const p = pill(row)}
          {@const open = isOpen(row)}
          {@const icon = iconOf.get(row.id)}
          <li class="app" class:open>
            <div class="row">
              {#if icon}
                <img class="icon" src={icon} alt="" />
              {:else}
                <span class="icon blank" aria-hidden="true">{row.name.slice(0, 1).toUpperCase()}</span>
              {/if}
              <span class="aname">{row.name}</span>
              <span class="pill {p.tone}">{p.text}</span>
              <button
                class="switch"
                class:on={!row.sso_off}
                class:idle={view.mode === 'none'}
                role="switch"
                aria-checked={!row.sso_off}
                aria-label={$t('sso_switch_label', { name: row.name })}
                disabled={!!running}
                onclick={() => (confirming = { id: row.id, action: row.sso_off ? 'on' : 'off' })}
              >
                <span class="knob"></span>
              </button>
              <button
                class="chev"
                aria-expanded={open}
                aria-label={$t('sso_details', { name: row.name })}
                onclick={() => toggleRow(row)}
              >
                <svg viewBox="0 0 20 20" width="16" height="16" aria-hidden="true"><path d="M7 5l5 5-5 5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" /></svg>
              </button>
            </div>

            {#if confirming?.id === row.id}
              <div class="confirm" role="alertdialog" aria-label={$t(`sso_action_${confirming.action}`)}>
                <p>{confirmText(row, confirming.action)}</p>
                <div class="actions">
                  <button class={confirming.action === 'resync' || confirming.action === 'on' ? 'go' : 'danger'} onclick={() => confirming && runAction(row, confirming.action)}>
                    {$t(`sso_action_${confirming.action}`)}
                  </button>
                  <button class="ghost" onclick={() => (confirming = null)}>{$t('cancel')}</button>
                </div>
              </div>
            {/if}
            {#if running === row.id}<p class="note">{$t('sso_running')}</p>{/if}
            {#if outcomes[row.id]}
              <p class={outcomes[row.id].ok ? 'done' : 'err'}>{outcomes[row.id].text}</p>
            {/if}

            <!-- ── Second layer: the app's client ───────────────────────── -->
            {#if open}
              <div class="more">
                {#if row.incident}
                  <div class="incident">
                    <strong>{row.incident.title}</strong>
                    <pre>{row.incident.detail}</pre>
                  </div>
                {/if}
                {#if row.problem && !row.sso_off}<p class="warn">{row.problem}</p>{/if}
                {#if row.stale_client}<p class="warn">{$t('sso_stale')}</p>{/if}
                <dl class="cols">
                  <div><dt>{$t('sso_client_id')}</dt><dd>{#if row.client_id}<code>{row.client_id}</code>{:else}—{/if}</dd></div>
                  <div><dt>{$t('sso_redirect_uris')}</dt><dd>{row.problem ? '—' : row.redirect_uris}</dd></div>
                  {#if view.mode === 'dcr' || row.registered}
                    <div><dt>{$t('sso_last_sync')}</dt><dd>{when(row.last_sync)}</dd></div>
                  {/if}
                </dl>
                {#if (canProvision && !row.sso_off) || (view.mode === 'manual' && !row.sso_off) || row.stale_client}
                  <div class="actions">
                    {#if canProvision && !row.sso_off}
                      <button class="ghost" disabled={!!running} onclick={() => (confirming = { id: row.id, action: 'resync' })}>{$t('sso_action_resync')}</button>
                      <button class="ghost" disabled={!!running || !row.registered} onclick={() => (confirming = { id: row.id, action: 'rotate' })}>{$t('sso_action_rotate')}</button>
                    {/if}
                    {#if view.mode === 'manual' && !row.sso_off}
                      <button class="ghost" disabled={!!running} onclick={() => openManual(row)}>{$t('sso_manual_open')}</button>
                    {/if}
                    {#if row.stale_client}
                      <button class="ghost dangerous" disabled={!!running} onclick={() => (confirming = { id: row.id, action: 'remove' })}>{$t('sso_action_remove')}</button>
                    {/if}
                  </div>
                {/if}

                {#if manualOpen === row.id}
                  <div class="manual">
                    <p class="hint">{$t('sso_manual_hint', { name: row.name })}</p>
                    {#if manualProblem}
                      <p class="warn">{manualProblem}</p>
                    {:else if manualURIs.length === 0}
                      <p class="note">{$t('loading')}</p>
                    {:else}
                      <ul class="uris">
                        {#each manualURIs as u (u)}
                          <li><code>{u}</code><button class="chip" onclick={() => copy(u)}>{copied === u ? $t('sso_copied') : $t('sso_copy')}</button></li>
                        {/each}
                      </ul>
                    {/if}
                    <div class="grid">
                      <label>
                        <span>{$t('sso_client_id')}</span>
                        <input bind:value={manualID} spellcheck="false" autocapitalize="off" autocomplete="off" />
                      </label>
                      <label>
                        <span>{$t('sso_client_secret')}</span>
                        <input type="password" bind:value={manualSecret} autocomplete="new-password"
                          placeholder={row.has_secret ? $t('sso_secret_keep') : ''} />
                      </label>
                    </div>
                    <div class="actions">
                      <button class="go" disabled={!!running || !manualID.trim() || (!manualSecret && !row.has_secret)} onclick={() => saveManual(row)}>{$t('sso_manual_save')}</button>
                      <button class="ghost" onclick={() => (manualOpen = '')}>{$t('cancel')}</button>
                    </div>
                  </div>
                {/if}
              </div>
            {/if}
          </li>
        {/each}
      </ul>
    {/if}
  </section>

  <!-- ── Second layer: connection and the setting ─────────────────────────── -->
  <details class="card advanced" bind:open={advancedOpen}>
    <summary>
      <svg class="caret" viewBox="0 0 20 20" width="14" height="14" aria-hidden="true"><path d="M7 5l5 5-5 5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" /></svg>
      <span>{$t('sso_advanced')}</span>
    </summary>

    <div class="adv">
      <p class="hint">{$t('sso_hint')}</p>

      <h4>{$t('sso_connection')}</h4>
      <dl class="facts">
        <dt>{$t('sso_mode')}</dt>
        <dd>
          <strong>{$t(`sso_mode_${view.mode}`)}</strong>
          {#if managedBy}<span class="owner">{$t('sso_managed_by', { owner: managedBy })}</span>{/if}
        </dd>
        {#if view.mode !== 'none'}
          <dt>{$t('sso_issuer')}</dt>
          <dd><code>{view.issuer}</code></dd>
          <dt>{$t('sso_discovery')}</dt>
          <dd>
            {#if checking && !check}<span class="note">{$t('sso_checking')}</span>
            {:else if check?.discovery}
              <span class="probe" class:ok={check.discovery.ok} class:bad={!check.discovery.ok}>
                {check.discovery.ok ? '✓' : '✕'} {probeText(check.discovery)}
              </span>
            {/if}
          </dd>
          {#if view.mode === 'dcr'}
            <dt>{$t('sso_registration')}</dt>
            <dd>
              <code>{view.registration_endpoint}</code>
              {#if checking && !check}<span class="note">{$t('sso_checking')}</span>
              {:else if check?.registration}
                <span class="probe" class:ok={check.registration.ok} class:bad={!check.registration.ok}>
                  {check.registration.ok ? '✓' : '✕'} {probeText(check.registration)}
                </span>
              {/if}
            </dd>
          {/if}
        {/if}
      </dl>
      {#if checkError}<p class="err">{checkError}</p>{/if}

      <h4>{$t('sso_provider')}</h4>
      {#if managedBy}
        <ManagedNotice owner={managedBy} />
      {:else}
        <p class="hint">{$t('sso_provider_hint')}</p>
      {/if}
      <fieldset class="lock" class:managed={!!managedBy} disabled={!!managedBy || saving}>
        <div class="modes" role="radiogroup" aria-label={$t('sso_mode')}>
          {#each MODES as m (m)}
            <label class="mode" class:on={draft.mode === m}>
              <input type="radio" name="sso-mode" value={m} bind:group={draft.mode} />
              <span class="mname">{$t(m === 'none' && builtin ? 'sso_mode_builtin' : `sso_mode_${m}`)}</span>
              <span class="mhint">{$t(m === 'none' && builtin ? 'sso_mode_builtin_hint' : `sso_mode_${m}_hint`)}</span>
            </label>
          {/each}
        </div>
        {#if draft.mode !== 'none'}
          <div class="grid">
            <label>
              <span>{$t('sso_issuer')}</span>
              <input bind:value={draft.issuer} placeholder="https://idp.example.com/realms/home" spellcheck="false" autocapitalize="off" />
            </label>
            {#if draft.mode === 'dcr'}
              <label>
                <span>{$t('sso_registration')}</span>
                <input bind:value={draft.registration_endpoint} placeholder="https://idp.example.com/…/clients-registrations/openid-connect" spellcheck="false" autocapitalize="off" />
              </label>
              {#if !managedBy}
                <label>
                  <span>{$t('sso_token')}</span>
                  <input type="password" bind:value={draft.token} autocomplete="new-password"
                    placeholder={view.token_set ? $t('sso_secret_keep') : ''} />
                </label>
              {/if}
              <label>
                <span>{$t('sso_backchannel_mode')}</span>
                <select bind:value={draft.backchannel}>
                  <option value="off">{$t('sso_backchannel_off')}</option>
                  <option value="internal">{$t('sso_backchannel_internal')}</option>
                  <option value="public">{$t('sso_backchannel_public')}</option>
                </select>
              </label>
            {/if}
          </div>
        {/if}
        <label class="inline">
          <span>{$t('sso_accounts_url')}</span>
          <input bind:value={draft.account_url} placeholder="https://accounts.example.com" spellcheck="false" autocapitalize="off" />
        </label>
        <label class="inline">
          <span>{$t('sso_sign_out_url')}</span>
          <input bind:value={draft.sign_out_url} placeholder="/logout" spellcheck="false" autocapitalize="off" />
          <span class="fhint">{$t('sso_sign_out_url_hint')}</span>
        </label>
        {#if !managedBy}
          <div class="actions">
            <button class="go" disabled={saving || !dirty || tokenMissing} onclick={save}>{saving ? '…' : $t('save')}</button>
            {#if dirty}<button class="ghost" disabled={saving} onclick={() => view && adopt(view)}>{$t('revert')}</button>{/if}
            {#if savedNote}<span class="note">{$t('sso_saved')}</span>{:else if tokenMissing}<span class="note">{$t('sso_token_needed')}</span>{/if}
          </div>
        {/if}
      </fieldset>
      {#if saveError}<p class="err">{saveError}</p>{/if}
    </div>
  </details>
{/if}

<style>
  .head {
    max-width: 46rem;
    margin-bottom: 1rem;
  }
  h3 {
    margin: 0 0 0.35rem;
    font-size: 0.95rem;
    font-weight: 600;
    color: var(--text);
  }
  h4 {
    margin: 0;
    font-size: 0.9rem;
    font-weight: 600;
    color: var(--text);
  }
  .card {
    box-sizing: border-box;
    color: var(--text);
    max-width: 46rem;
    border: 1px solid var(--border);
    border-radius: 10px;
    padding: 1rem 1.25rem;
    margin-bottom: 1rem;
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
  }
  .hint {
    margin: 0;
    font-size: 0.8rem;
    line-height: 1.45;
    color: var(--text-muted);
  }
  .warn {
    margin: 0;
    font-size: 0.8rem;
    line-height: 1.45;
    color: var(--red);
  }
  .note {
    margin: 0;
    font-size: 0.8rem;
    color: var(--text-muted);
  }
  .err {
    margin: 0;
    font-size: 0.8rem;
    color: var(--red);
    white-space: pre-wrap;
  }
  .done {
    margin: 0;
    font-size: 0.8rem;
    color: var(--status-running);
  }

  /* ── Status line ─────────────────────────────────────────────────────── */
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
  .dot {
    flex: none;
    width: 0.7rem;
    height: 0.7rem;
    border-radius: 50%;
    background: var(--tone);
    box-shadow: 0 0 0 4px color-mix(in srgb, var(--tone) 20%, transparent);
  }
  .stext {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: 0.15rem;
    font-size: 0.85rem;
    color: var(--text-muted);
  }
  .stext strong {
    font-size: 0.92rem;
    color: var(--text);
  }
  .links {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
    padding-left: 1.45rem;
  }
  .btn {
    display: inline-flex;
    align-items: center;
    height: 2rem;
    padding: 0 0.9rem;
    border: 1px solid var(--border-strong);
    border-radius: 6px;
    font-size: 0.82rem;
    color: var(--text);
    text-decoration: none;
    background: var(--surface);
  }
  .btn:hover {
    background: var(--surface-2);
  }

  /* ── App rows ────────────────────────────────────────────────────────── */
  .apps {
    list-style: none;
    margin: 0 -0.5rem;
    padding: 0;
    display: flex;
    flex-direction: column;
  }
  .app {
    padding: 0.45rem 0.5rem;
    border-radius: 8px;
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
  }
  .app + .app {
    border-top: 1px solid var(--border);
    border-top-left-radius: 0;
    border-top-right-radius: 0;
  }
  .app.open {
    background: var(--surface-sunken);
  }
  .row {
    display: flex;
    align-items: center;
    gap: 0.7rem;
    min-height: 2.25rem;
  }
  .icon {
    flex: none;
    width: 2rem;
    height: 2rem;
    object-fit: contain;
    -webkit-mask: var(--squircle) center / contain no-repeat;
    mask: var(--squircle) center / contain no-repeat;
  }
  .icon.blank {
    display: grid;
    place-items: center;
    background: var(--surface-3);
    color: var(--text-muted);
    font-weight: 600;
    font-size: 0.85rem;
  }
  .aname {
    flex: 1;
    min-width: 0;
    font-weight: 600;
    font-size: 0.88rem;
    color: var(--text);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .pill {
    flex: none;
    font-size: 0.75rem;
    padding: 0.12rem 0.55rem;
    border-radius: 999px;
    background: var(--surface-2);
    color: var(--text-muted);
  }
  .pill.ok {
    color: var(--status-running);
    background: color-mix(in srgb, var(--status-running) 12%, transparent);
  }
  .pill.bad {
    color: var(--red);
    background: color-mix(in srgb, var(--red) 12%, transparent);
  }
  .switch {
    flex: none;
    position: relative;
    width: 2.4rem;
    height: 1.35rem;
    border: none;
    border-radius: 999px;
    padding: 0;
    background: var(--grey-400);
    cursor: pointer;
    transition: background 0.15s;
  }
  .switch.on {
    background: var(--status-running);
  }
  /* Single sign-on is off for the whole box: an app's switch only records
     what happens once it is turned on, so it is not drawn as working. */
  .switch.on.idle {
    background: var(--grey-600);
  }
  .switch:disabled {
    opacity: 0.5;
    cursor: default;
  }
  .knob {
    position: absolute;
    top: 0.15rem;
    left: 0.15rem;
    width: 1.05rem;
    height: 1.05rem;
    border-radius: 50%;
    background: #fff;
    box-shadow: 0 1px 2px rgba(0, 0, 0, 0.25);
    transition: transform 0.15s;
  }
  .switch.on .knob {
    transform: translateX(1.05rem);
  }
  .chev {
    flex: none;
    display: grid;
    place-items: center;
    width: 1.75rem;
    height: 1.75rem;
    border: none;
    border-radius: 6px;
    background: none;
    color: var(--text-subtle);
    cursor: pointer;
  }
  .chev:hover {
    background: var(--surface-3);
  }
  .chev svg {
    transition: transform 0.15s;
  }
  .chev[aria-expanded='true'] svg {
    transform: rotate(90deg);
  }
  .more {
    display: flex;
    flex-direction: column;
    gap: 0.6rem;
    padding: 0 0 0.35rem 2.7rem;
  }
  .cols {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(9rem, 1fr));
    gap: 0.4rem 1rem;
    margin: 0;
  }
  .cols dt {
    font-size: 0.72rem;
    color: var(--text-muted);
  }
  .cols dd {
    margin: 0.1rem 0 0;
    font-size: 0.82rem;
    overflow-wrap: anywhere;
  }
  .incident {
    border-left: 3px solid var(--red);
    padding: 0.3rem 0.7rem;
    font-size: 0.8rem;
  }
  .incident pre {
    margin: 0.3rem 0 0;
    white-space: pre-wrap;
    font-family: inherit;
    color: var(--text-muted);
  }
  .confirm {
    background: var(--surface-2);
    border-radius: 6px;
    padding: 0.7rem 0.85rem;
    margin-left: 2.7rem;
    display: flex;
    flex-direction: column;
    gap: 0.55rem;
  }
  .confirm p {
    margin: 0;
    font-size: 0.82rem;
    line-height: 1.45;
  }
  .app > .note,
  .app > .done,
  .app > .err {
    margin-left: 2.7rem;
  }
  .manual {
    border-top: 1px dashed var(--border-strong);
    padding-top: 0.7rem;
    display: flex;
    flex-direction: column;
    gap: 0.6rem;
  }
  .uris {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 0.3rem;
  }
  .uris li {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }

  /* ── Advanced ────────────────────────────────────────────────────────── */
  .advanced {
    padding: 0;
    gap: 0;
  }
  .advanced summary {
    list-style: none;
    display: flex;
    align-items: center;
    gap: 0.5rem;
    padding: 0.8rem 1.25rem;
    font-size: 0.85rem;
    font-weight: 600;
    color: var(--text-muted);
    cursor: pointer;
    user-select: none;
  }
  .advanced summary::-webkit-details-marker {
    display: none;
  }
  .caret {
    transition: transform 0.15s;
  }
  .advanced[open] .caret {
    transform: rotate(90deg);
  }
  .adv {
    display: flex;
    flex-direction: column;
    gap: 0.85rem;
    padding: 0 1.25rem 1.25rem;
  }
  .adv h4 {
    margin-top: 0.4rem;
  }
  .facts {
    display: grid;
    grid-template-columns: 11rem 1fr;
    gap: 0.45rem 1rem;
    margin: 0;
    font-size: 0.85rem;
  }
  .facts dt {
    color: var(--text-muted);
  }
  .facts dd {
    margin: 0;
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: 0.5rem;
    overflow-wrap: anywhere;
  }
  .owner {
    font-size: 0.75rem;
    color: var(--text-muted);
    border: 1px solid var(--border);
    border-radius: 999px;
    padding: 0.05rem 0.5rem;
  }
  code {
    font-size: 0.78rem;
    overflow-wrap: anywhere;
  }
  .probe {
    font-size: 0.8rem;
  }
  .probe.ok {
    color: var(--status-running);
  }
  .probe.bad {
    color: var(--red);
  }
  .fhint {
    font-size: 0.72rem;
    line-height: 1.4;
  }
  .lock {
    border: 0;
    margin: 0;
    padding: 0;
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: 0.85rem;
  }
  .modes {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr));
    gap: 0.5rem;
  }
  .mode {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
    padding: 0.7rem 0.85rem;
    border: 1px solid var(--border);
    border-radius: 8px;
    cursor: pointer;
  }
  .mode.on {
    border-color: var(--primary);
    background: color-mix(in srgb, var(--primary) 6%, transparent);
  }
  .mode input {
    position: absolute;
    opacity: 0;
    pointer-events: none;
  }
  .mname {
    font-size: 0.85rem;
    font-weight: 600;
    color: var(--text);
  }
  .mhint {
    font-size: 0.75rem;
    line-height: 1.4;
    color: var(--text-muted);
  }
  .grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(14rem, 1fr));
    gap: 0.6rem;
  }
  .grid label,
  .inline {
    display: flex;
    flex-direction: column;
    gap: 0.3rem;
    font-size: 0.75rem;
    color: var(--text-muted);
  }
  input,
  select {
    min-width: 0;
    height: 2rem;
    border: 1px solid var(--border-strong);
    border-radius: 4px;
    padding: 0 0.5rem;
    font-size: 0.85rem;
  }

  /* ── Buttons ─────────────────────────────────────────────────────────── */
  .actions {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 0.5rem;
  }
  .go,
  .danger {
    border: none;
    color: var(--text-on-accent);
    border-radius: 6px;
    height: 2rem;
    padding: 0 0.9rem;
    font-size: 0.85rem;
    cursor: pointer;
  }
  .go {
    background: var(--primary);
  }
  .danger {
    background: var(--red);
  }
  .go:disabled {
    opacity: 0.45;
    cursor: default;
  }
  .ghost {
    border: 1px solid var(--border-strong);
    background: var(--surface);
    color: var(--text-muted);
    border-radius: 6px;
    height: 2rem;
    padding: 0 0.8rem;
    font-size: 0.82rem;
    cursor: pointer;
  }
  .ghost.small {
    flex: none;
    height: 1.75rem;
    padding: 0 0.65rem;
    font-size: 0.78rem;
  }
  .ghost:disabled {
    opacity: 0.45;
    cursor: default;
  }
  .ghost.dangerous {
    color: var(--red);
  }
  .chip {
    border: 1px dashed var(--border-strong);
    background: none;
    color: var(--primary);
    border-radius: 999px;
    padding: 0.15rem 0.6rem;
    font-size: 0.75rem;
    cursor: pointer;
    flex: none;
  }
  @media (max-width: 640px) {
    .facts {
      grid-template-columns: 1fr;
    }
    .more,
    .confirm,
    .app > .note,
    .app > .done,
    .app > .err {
      padding-left: 0;
      margin-left: 0;
    }
    .links {
      padding-left: 0;
    }
  }
</style>
