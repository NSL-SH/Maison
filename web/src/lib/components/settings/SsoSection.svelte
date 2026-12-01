<script lang="ts">
  // Settings › Single sign-on: how apps with native OpenID Connect sign in on this
  // box (internal/server/oidc.go).
  //
  //  - Status: the oidc setting — its mode and who owns it — and a live check, from
  //    the box, that the issuer's discovery answers and that the registration
  //    endpoint is reachable (nothing is registered by the check).
  //  - Apps: every installed app that declares x-compose-app `oidc`, with its client,
  //    its last sync and its open app.oidc incident; and, per app, the Single
  //    sign-on On/Off switch (durable: the app gets no client and no OIDC_* while
  //    off), Re-sync and Rotate secret, and Remove client for a stale client only,
  //    each confirmed in the page.
  //  - Mode manual: per app, the redirect URIs to register by hand, and the client
  //    id and secret to store.
  //  - On a box nobody manages it on, the setting itself is edited here. Managed, it
  //    is read-only and says by whom.
  //
  // Provider-neutral: the page names no provider. Where accounts are managed is the
  // setting's account_url, linked when one is given; where signing out goes is its
  // sign_out_url, linked here and from the dashboard's menu.
  import { onMount } from 'svelte'
  import { ApiError } from '../../api/client'
  import { appOIDC } from '../../stores/apps'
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
  const dirty = $derived(JSON.stringify(draft) !== saved)
  const tokenMissing = $derived(draft.mode === 'dcr' && !draft.token && !view?.token_set)
  const MODES: OIDCMode[] = ['dcr', 'manual', 'none']

  onMount(async () => {
    try {
      adopt(await loadOIDC())
      if (view && view.mode !== 'none') runCheck()
    } catch (e) {
      error = message(e)
    } finally {
      loading = false
    }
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
</script>

<header class="head">
  <h3>{$t('sso')}</h3>
  <p class="hint">{$t('sso_hint')}</p>
</header>

{#if loading}
  <p class="note">{$t('loading')}</p>
{:else if error}
  <p class="err">{error}</p>
{:else if view}
  <!-- ── Status ─────────────────────────────────────────────────────────── -->
  <section class="card">
    <h4>{$t('sso_status')}</h4>
    <dl class="facts">
      <dt>{$t('sso_mode')}</dt>
      <dd>
        <strong>{$t(`sso_mode_${view.mode}`)}</strong>
        {#if managedBy}<span class="owner">{$t('sso_managed_by', { owner: managedBy })}</span>{/if}
        {#if view.mode !== view.effective_mode}
          <p class="warn">{$t(builtin ? 'sso_builtin_pending' : 'sso_token_unresolved')}</p>
        {/if}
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
      {#if view.account_url}
        <dt>{$t('sso_accounts')}</dt>
        <dd><a href={view.account_url} target="_blank" rel="noreferrer">{$t('sso_accounts_open')}</a></dd>
      {/if}
      {#if view.sign_out_url}
        <dt>{$t('sign_out')}</dt>
        <!-- A plain top-level navigation: the sign-out is the gate's or the
             provider's, and it ends their session with its own redirects. -->
        <dd><a href={view.sign_out_url}>{$t('sso_sign_out_open')}</a></dd>
      {/if}
    </dl>
    {#if view.mode !== 'none'}
      <div class="actions">
        <button class="ghost" disabled={checking} onclick={runCheck}>{checking ? '…' : $t('sso_check_again')}</button>
        {#if checkError}<span class="err">{checkError}</span>{/if}
      </div>
    {/if}
  </section>

  <!-- ── Apps ───────────────────────────────────────────────────────────── -->
  <section class="card">
    <h4>{$t('sso_apps')}</h4>
    {#if view.mode === 'none'}
      <p class="hint">{$t('sso_apps_none_mode')}</p>
    {:else if view.mode === 'manual'}
      <p class="hint">{$t('sso_apps_manual_hint')}</p>
    {/if}
    {#if view.apps.length === 0}
      <p class="note">{$t('sso_apps_empty')}</p>
    {:else}
      <ul class="apps">
        {#each view.apps as row (row.id)}
          <li class="app">
            <div class="top">
              <span class="aname">{row.name}</span>
              {#if row.sso_off}
                <span class="tag off">{$t('sso_app_off')}</span>
              {:else if view.mode === 'none'}
                <span class="tag off">{$t('sso_app_no_sso')}</span>
              {:else if row.incident}
                <span class="tag bad">{$t('sso_app_failing')}</span>
              {:else if row.client_id}
                <span class="tag ok">{$t('sso_app_ok')}</span>
              {:else}
                <span class="tag off">{$t('sso_app_pending')}</span>
              {/if}
            </div>
            <dl class="cols">
              <div><dt>{$t('sso_client_id')}</dt><dd>{#if row.client_id}<code>{row.client_id}</code>{:else}—{/if}</dd></div>
              <div><dt>{$t('sso_redirect_uris')}</dt><dd>{row.problem ? '—' : row.redirect_uris}</dd></div>
              {#if view.mode === 'dcr' || row.registered}
                <div><dt>{$t('sso_last_sync')}</dt><dd>{when(row.last_sync)}</dd></div>
              {/if}
            </dl>
            {#if row.problem && !row.sso_off}<p class="warn">{row.problem}</p>{/if}
            {#if row.stale_client}<p class="warn">{$t('sso_stale')}</p>{/if}
            {#if row.incident}
              <div class="incident">
                <strong>{row.incident.title}</strong>
                <pre>{row.incident.detail}</pre>
              </div>
            {/if}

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
            {:else}
              <div class="switch">
                <span>{$t('sso')}:</span>
                <strong class:on={!row.sso_off}>{row.sso_off ? $t('sso_switch_off') : $t('sso_switch_on')}</strong>
                {#if row.sso_off}
                  <button class="ghost" disabled={!!running} onclick={() => (confirming = { id: row.id, action: 'on' })}>{$t('sso_action_on')}</button>
                {:else}
                  <button class="ghost dangerous" disabled={!!running} onclick={() => (confirming = { id: row.id, action: 'off' })}>{$t('sso_action_off')}</button>
                {/if}
              </div>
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
                {#if running === row.id}<span class="note">{$t('sso_running')}</span>{/if}
              </div>
            {/if}
            {#if outcomes[row.id]}
              <p class={outcomes[row.id].ok ? 'done' : 'err'}>{outcomes[row.id].text}</p>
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
          </li>
        {/each}
      </ul>
    {/if}
  </section>

  <!-- ── The setting ────────────────────────────────────────────────────── -->
  <section class="card">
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
  </section>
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
    color: #29343d;
  }
  h4 {
    margin: 0;
    font-size: 0.9rem;
    font-weight: 600;
    color: #29343d;
  }
  .card {
    max-width: 46rem;
    border: 1px solid hsla(208, 16%, 90%, 1);
    border-radius: 10px;
    padding: 1.1rem 1.4rem 1.25rem;
    margin-bottom: 1.25rem;
    display: flex;
    flex-direction: column;
    gap: 0.85rem;
  }
  .hint {
    margin: 0;
    font-size: 0.8rem;
    line-height: 1.45;
    color: var(--grey-600);
  }
  .warn {
    margin: 0.2rem 0 0;
    font-size: 0.8rem;
    line-height: 1.45;
    color: var(--red);
  }
  .note {
    margin: 0;
    font-size: 0.8rem;
    color: var(--grey-600);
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
    color: var(--green, #2e7d32);
  }
  .facts {
    display: grid;
    grid-template-columns: 11rem 1fr;
    gap: 0.45rem 1rem;
    margin: 0;
    font-size: 0.85rem;
  }
  .facts dt {
    color: var(--grey-600);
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
    color: var(--grey-600);
    border: 1px solid hsla(208, 16%, 86%, 1);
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
  .probe.ok,
  .tag.ok {
    color: var(--green, #2e7d32);
  }
  .probe.bad,
  .tag.bad {
    color: var(--red);
  }
  .apps {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
  }
  .app {
    border: 1px solid hsla(208, 16%, 90%, 1);
    border-radius: 8px;
    padding: 0.8rem 1rem;
    display: flex;
    flex-direction: column;
    gap: 0.6rem;
  }
  .top {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }
  .aname {
    font-weight: 600;
    font-size: 0.88rem;
  }
  .tag {
    font-size: 0.72rem;
    font-weight: 600;
    text-transform: uppercase;
    letter-spacing: 0.04em;
  }
  .tag.off {
    color: var(--grey-600);
  }
  .cols {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(9rem, 1fr));
    gap: 0.4rem 1rem;
    margin: 0;
  }
  .cols dt {
    font-size: 0.72rem;
    color: var(--grey-600);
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
    color: var(--grey-600);
  }
  .switch {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 0.5rem;
    font-size: 0.85rem;
    color: var(--grey-600);
  }
  .switch strong {
    color: var(--grey-800);
  }
  .switch strong.on {
    color: var(--green, #2e7d32);
  }
  .fhint {
    font-size: 0.72rem;
    line-height: 1.4;
  }
  .confirm {
    background: hsla(208, 16%, 96%, 1);
    border-radius: 6px;
    padding: 0.7rem 0.85rem;
    display: flex;
    flex-direction: column;
    gap: 0.55rem;
  }
  .confirm p {
    margin: 0;
    font-size: 0.82rem;
    line-height: 1.45;
  }
  .manual {
    border-top: 1px dashed hsla(208, 16%, 86%, 1);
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
    border: 1px solid hsla(208, 16%, 90%, 1);
    border-radius: 8px;
    cursor: pointer;
  }
  .mode.on {
    border-color: var(--primary);
    background: hsla(208, 60%, 97%, 1);
  }
  .mode input {
    position: absolute;
    opacity: 0;
    pointer-events: none;
  }
  .mname {
    font-size: 0.85rem;
    font-weight: 600;
    color: var(--grey-800);
  }
  .mhint {
    font-size: 0.75rem;
    line-height: 1.4;
    color: var(--grey-600);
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
    color: var(--grey-600);
  }
  input,
  select {
    min-width: 0;
    height: 2rem;
    border: 1px solid #cfcfcf;
    border-radius: 4px;
    padding: 0 0.5rem;
    font-size: 0.85rem;
  }
  .actions {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 0.5rem;
  }
  .go,
  .danger {
    border: none;
    color: #fff;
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
    border: 1px solid #cfcfcf;
    background: #fff;
    color: var(--grey-600);
    border-radius: 6px;
    height: 2rem;
    padding: 0 0.8rem;
    font-size: 0.82rem;
    cursor: pointer;
  }
  .ghost:disabled {
    opacity: 0.45;
    cursor: default;
  }
  .ghost.dangerous {
    color: var(--red);
  }
  .chip {
    border: 1px dashed #cfcfcf;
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
  }
</style>
