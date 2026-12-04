<script lang="ts">
  // Settings › App environment: the variables every app receives.
  //
  // Two layers (docs/ux.md). First what the owner looks for: a line saying apps get
  // the box's settings on their own, and the owner's own variables as a list they
  // can add to. Then, folded, how it works: the box's variables (.env.app, read-only
  // where the deployment rewrites it every night), the ones Maison sets per app, the
  // files, and on a box whose deployment does not rewrite .env.app the raw editor
  // for it. See internal/appenv and docs/app-env.md.
  import { onMount, tick } from 'svelte'
  import {
    loadAppEnv,
    saveOwnerEnv,
    saveAppEnv,
    type AppEnvView,
    type AppEnvRow,
  } from '../../stores/settings'
  import { t } from '../../i18n'
  import InfoTip from '../InfoTip.svelte'

  let view = $state<AppEnvView | null>(null)
  let loading = $state(true)
  let loadError = $state('')

  // ── The owner's variables ─────────────────────────────────────────────────────
  type Row = AppEnvRow & { id: number }
  let nextId = 0
  let rows = $state<Row[]>([])
  let savedRows = $state('') // JSON of the last rows the server accepted
  let busy = $state(false)
  let error = $state('')
  let justSaved = $state(false)
  let errorEl = $state<HTMLElement | null>(null)

  const strip = (rs: Row[]) => rs.map(({ key, value }) => ({ key: key.trim(), value }))
  const dirty = $derived(JSON.stringify(strip(rows)) !== savedRows)

  // ── The raw editor (a box that does not rewrite .env.app) ─────────────────────
  let text = $state('')
  let savedText = $state('')
  let rawBusy = $state(false)
  let rawError = $state('')
  let rawSaved = $state(false)
  const rawDirty = $derived(text !== savedText)

  let advancedOpen = $state(false)
  // A fold with unsaved edits or an error in it stays open (docs/ux.md).
  $effect(() => {
    if (rawDirty || rawError) advancedOpen = true
  })

  const message = (e: unknown) => (e instanceof Error ? e.message : String(e))

  function apply(v: AppEnvView) {
    view = v
    rows = v.owner.map((r) => ({ ...r, id: nextId++ }))
    savedRows = JSON.stringify(strip(rows))
    text = savedText = v.text ?? ''
  }

  onMount(async () => {
    try {
      apply(await loadAppEnv())
    } catch (e) {
      loadError = message(e)
    } finally {
      loading = false
    }
  })

  // What the server would refuse, said next to the row before saving.
  const KEY_RE = /^[A-Za-z_][A-Za-z0-9_]*$/
  const boxKeys = $derived(new Set(view?.box.map((r) => r.key) ?? []))
  function rowProblem(r: Row): string {
    const k = r.key.trim()
    if (k === '' && r.value === '') return ''
    if (k === '') return $t('app_env_err_name')
    if (!KEY_RE.test(k)) return $t('app_env_err_bad_name')
    if (view?.derived.includes(k)) return $t('app_env_err_maison', { key: k })
    if (k === 'APP_DEFAULT_PASSWORD' || k === 'DefaultPassword') return $t('app_env_err_password', { key: k })
    if (k.startsWith('OIDC_')) return $t('app_env_err_sso', { key: k })
    // A saved row the box has since taken over is reported as overridden, not refused.
    if (boxKeys.has(k) && !r.overridden) return $t('app_env_err_box', { key: k })
    if (rows.filter((o) => o.key.trim() === k).length > 1) return $t('app_env_err_dup', { key: k })
    if (r.value.trim() === '' && !r.masked) return $t('app_env_err_value', { key: k })
    return ''
  }
  const hasProblem = $derived(rows.some((r) => rowProblem(r) !== ''))

  function addRow() {
    rows = [...rows, { id: nextId++, key: '', value: '' }]
  }
  function removeRow(id: number) {
    rows = rows.filter((r) => r.id !== id)
  }

  async function save() {
    busy = true
    error = ''
    try {
      apply(await saveOwnerEnv(strip(rows).filter((r) => r.key !== '' || r.value !== '')))
      justSaved = true
      setTimeout(() => (justSaved = false), 2000)
    } catch (e) {
      error = message(e)
      await tick()
      errorEl?.scrollIntoView({ block: 'nearest' })
    } finally {
      busy = false
    }
  }

  function revert() {
    rows = (view?.owner ?? []).map((r) => ({ ...r, id: nextId++ }))
    error = ''
  }

  async function saveRaw() {
    rawBusy = true
    rawError = ''
    try {
      const v = await saveAppEnv(text)
      // Keep the owner's unsaved rows: only the box's side changed.
      const keep = rows
      const wasDirty = dirty
      apply(v)
      if (wasDirty) rows = keep
      rawSaved = true
      setTimeout(() => (rawSaved = false), 2000)
    } catch (e) {
      rawError = message(e)
    } finally {
      rawBusy = false
    }
  }

  // First layer: what the owner gets, in their words.
  const summary = $derived.by(() => {
    if (!view) return null
    const n = view.owner.length
    const own = n === 0 ? '' : n === 1 ? $t('app_env_status_own_one') : $t('app_env_status_own', { n: String(n) })
    if (view.domain) {
      return {
        tone: 'ok',
        title: $t('app_env_status_ok'),
        text: [$t('app_env_status_domain', { domain: view.domain }), own].filter(Boolean).join(' '),
      }
    }
    return {
      tone: 'warn',
      title: $t('app_env_status_nodomain'),
      text: [$t('app_env_status_nodomain_text'), own].filter(Boolean).join(' '),
    }
  })
</script>

<header class="head">
  <h3>{$t('app_env')}<InfoTip text={$t('app_env_hint')} /></h3>
  <p class="hint">{$t('app_env_hint_short')}</p>
</header>

{#if loading}
  <p class="note">{$t('loading')}</p>
{:else if loadError || !view}
  <p class="err">{loadError}</p>
{:else}
  <!-- ── First layer: what apps get, and the owner's own variables ─────────────── -->
  {#if summary}
    <section class="card status {summary.tone}">
      <div class="sline">
        <span class="sdot" aria-hidden="true"></span>
        <div class="stext">
          <strong>{summary.title}</strong>
          {#if summary.text}<span>{summary.text}</span>{/if}
        </div>
      </div>
    </section>
  {/if}

  <section class="card">
    <h4>{$t('app_env_yours')}</h4>
    <p class="hint">{$t('app_env_yours_hint')}</p>

    {#if rows.length === 0}
      <p class="note">{$t('app_env_yours_empty')}</p>
    {:else}
      <div class="rows">
        {#each rows as r (r.id)}
          {@const problem = rowProblem(r)}
          <div class="row">
            <input
              class="k"
              bind:value={r.key}
              spellcheck="false"
              autocapitalize="off"
              placeholder={$t('app_env_name')}
              aria-label={$t('app_env_name')}
              class:bad={problem !== '' && r.key.trim() !== ''}
            />
            {#if r.masked}
              <!-- The server never sends a masked value: left blank it is kept,
                   anything typed replaces it. -->
              <input
                type="password"
                bind:value={r.value}
                autocomplete="off"
                placeholder={$t('app_env_masked')}
                aria-label={$t('app_env_value_of', { key: r.key })}
              />
            {:else}
              <input
                bind:value={r.value}
                spellcheck="false"
                autocapitalize="off"
                placeholder={$t('app_env_value')}
                aria-label={$t('app_env_value_of', { key: r.key || $t('app_env_name') })}
              />
            {/if}
            <button class="remove" aria-label={$t('app_env_remove', { key: r.key })} onclick={() => removeRow(r.id)}
              >✕</button
            >
            {#if r.overridden}
              <p class="warn sub">{$t('app_env_overridden')}</p>
            {:else if problem}
              <p class="err sub">{problem}</p>
            {/if}
          </div>
        {/each}
      </div>
    {/if}

    <div>
      <button class="ghost" onclick={addRow}>+ {$t('app_env_add')}</button>
    </div>

    <footer>
      <button class="go" disabled={!dirty || busy || hasProblem} onclick={save}>{busy ? '…' : $t('save')}</button>
      <button class="ghost" disabled={!dirty || busy} onclick={revert}>{$t('revert')}</button>
      <span class="spacer"></span>
      {#if justSaved}<span class="ok">{$t('saved')}</span>{/if}
    </footer>
    <p class="note">{$t('app_env_yours_applies')}</p>
    {#if error}<p class="err" bind:this={errorEl}>{error}</p>{/if}
  </section>

  <!-- ── Second layer: where the rest comes from ─────────────────────────────── -->
  <details class="card advanced" bind:open={advancedOpen}>
    <summary>
      <span class="caret" aria-hidden="true">›</span>
      {$t('app_env_advanced')}
    </summary>
    <div class="adv">
      <div class="block">
        <h4>{$t('app_env_box')}</h4>
        <p class="hint">{view.managed ? $t('app_env_box_managed') : $t('app_env_box_hint')}</p>
        {#if view.box.length === 0}
          <p class="note">{$t('app_env_box_empty')}</p>
        {:else}
          <dl class="kv">
            {#each view.box as b (b.key)}
              <dt><code>{b.key}</code></dt>
              <dd>
                {#if b.masked}
                  <span class="muted">••••••••</span>
                {:else if b.value === ''}
                  <span class="muted">{$t('app_env_not_set')}</span>
                {:else}
                  <code>{b.value}</code>
                {/if}
              </dd>
            {/each}
          </dl>
        {/if}
      </div>

      <div class="block">
        <h4>{$t('app_env_derived')}</h4>
        <p class="hint">{$t('app_env_derived_hint')}</p>
        <p class="keys">
          {#each view.derived as k (k)}<code>{k}</code>{/each}
        </p>
      </div>

      <div class="block">
        <h4>{$t('app_env_files')}</h4>
        <p class="hint">{$t('app_env_file_box')} <code>{view.path}</code></p>
        <p class="hint">{$t('app_env_file_owner')} <code>{view.owner_path}</code></p>
      </div>

      {#if !view.managed}
        <div class="block">
          <h4>{$t('app_env_raw')}</h4>
          <p class="hint">{$t('app_env_raw_hint')}</p>
          <textarea bind:value={text} spellcheck="false" autocapitalize="off" aria-label={$t('app_env_raw')}></textarea>
          {#if view.ignored.length}
            <p class="warn">{$t('app_env_ignored')} {view.ignored.join(', ')}</p>
          {/if}
          <footer>
            <button class="go" disabled={!rawDirty || rawBusy} onclick={saveRaw}>{rawBusy ? '…' : $t('save')}</button>
            <button
              class="ghost"
              disabled={!rawDirty || rawBusy}
              onclick={() => {
                text = savedText
                rawError = ''
              }}>{$t('revert')}</button
            >
            <span class="spacer"></span>
            {#if rawSaved}<span class="ok">{$t('saved')}</span>{/if}
          </footer>
          <p class="note">{$t('app_env_applies')}</p>
          {#if rawError}<p class="err">{rawError}</p>{/if}
        </div>
      {/if}
    </div>
  </details>
{/if}

<style>
  .head {
    display: flex;
    flex-direction: column;
    gap: 0.35rem;
    margin-bottom: 1rem;
  }
  h3 {
    margin: 0;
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
    max-width: 46rem;
    border: 1px solid var(--border);
    border-radius: 10px;
    padding: 1rem 1.25rem;
    margin-bottom: 1rem;
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
    color: var(--text);
  }
  .hint {
    margin: 0;
    font-size: 0.8rem;
    line-height: 1.45;
    color: var(--text-muted);
  }
  .hint code,
  .kv code,
  .keys code {
    font-size: 0.75rem;
    overflow-wrap: anywhere;
  }
  .note {
    margin: 0;
    font-size: 0.78rem;
    color: var(--text-muted);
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
    font-size: 0.92rem;
    color: var(--text);
  }

  /* The owner's variables. */
  .rows {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
  }
  .row {
    display: grid;
    grid-template-columns: minmax(8rem, 2fr) 3fr auto;
    gap: 0.5rem;
    align-items: center;
  }
  .row input {
    min-width: 0;
    box-sizing: border-box;
    border: 1px solid var(--border);
    border-radius: 6px;
    padding: 0.4rem 0.6rem;
    font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
    font-size: 0.8rem;
    color: var(--text);
    background: var(--bg, #fff);
  }
  .row input.bad {
    border-color: var(--red);
  }
  .row .sub {
    grid-column: 1 / -1;
  }
  .remove {
    border: none;
    background: none;
    color: var(--text-muted);
    cursor: pointer;
    font-size: 0.85rem;
    padding: 0.25rem 0.4rem;
  }
  .remove:hover {
    color: var(--red);
  }
  footer {
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }
  .spacer {
    flex: 1;
  }
  .go {
    border: none;
    background: var(--primary);
    color: #fff;
    border-radius: 6px;
    padding: 0.4rem 1rem;
    font-size: 0.85rem;
    cursor: pointer;
  }
  .ghost {
    border: 1px solid var(--border);
    background: transparent;
    color: var(--text-muted);
    border-radius: 6px;
    padding: 0.4rem 1rem;
    font-size: 0.85rem;
    cursor: pointer;
  }
  .go:disabled,
  .ghost:disabled {
    opacity: 0.45;
    cursor: default;
  }
  .ok {
    font-size: 0.8rem;
    color: var(--text-muted);
  }
  .warn {
    margin: 0;
    font-size: 0.78rem;
    line-height: 1.45;
    color: #8a6d00;
  }
  .err {
    margin: 0;
    font-size: 0.8rem;
    line-height: 1.45;
    color: var(--red);
    white-space: pre-wrap;
  }

  /* Advanced. */
  .advanced {
    padding: 0;
    gap: 0;
  }
  .advanced > summary {
    list-style: none;
    display: flex;
    align-items: center;
    gap: 0.5rem;
    padding: 0.8rem 1.25rem;
    font-size: 0.85rem;
    font-weight: 600;
    color: var(--text-muted);
    cursor: pointer;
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
    display: flex;
    flex-direction: column;
    gap: 1.25rem;
    padding: 0 1.25rem 1.25rem;
  }
  .block {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
  }
  .kv {
    display: grid;
    grid-template-columns: max-content 1fr;
    gap: 0.3rem 1rem;
    margin: 0;
    font-size: 0.8rem;
  }
  .kv dt,
  .kv dd {
    margin: 0;
    min-width: 0;
  }
  .muted {
    color: var(--text-muted);
    font-style: italic;
  }
  .keys {
    display: flex;
    flex-wrap: wrap;
    gap: 0.4rem;
    margin: 0;
  }
  textarea {
    width: 100%;
    box-sizing: border-box;
    min-height: 16rem;
    resize: vertical;
    border: 1px solid var(--border);
    border-radius: 6px;
    padding: 0.75rem;
    font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
    font-size: 0.8rem;
    line-height: 1.55;
    color: var(--text);
    background: var(--bg, #fff);
    tab-size: 2;
    white-space: pre;
    overflow-wrap: normal;
    overflow-x: auto;
  }
</style>
