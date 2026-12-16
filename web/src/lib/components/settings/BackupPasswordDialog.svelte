<script lang="ts">
  import { t } from '../../i18n'
  import { changeEngineSecret } from '../../stores/backupengine'
  import PasswordInput from '../PasswordInput.svelte'

  // Choosing a new backup password, as one simple step: what it changes, the new
  // password (generated or typed), "I saved it", done. Opened from the Backups page
  // and straight from the "change the initial password" notification and mail
  // (/settings/backups?engine=<id>&dialog=password).
  //
  // The new password is NOT emailed: retiring the copy that travelled through a mail
  // relay is the reason to change it. So the owner keeps it, says so, and only then is
  // anything sent. Existing backups stay readable; only the password that opens them
  // changes (kopia re-wraps its master key, nothing is re-encrypted).
  let {
    engine,
    name,
    initial = false,
    onclose,
    ondone,
  }: { engine: string; name: string; initial?: boolean; onclose: () => void; ondone: () => void } = $props()

  let value = $state('')
  let valid = $state(false)
  let saved = $state(false)
  let busy = $state(false)
  let error = $state('')
  let done = $state(false)

  const canSubmit = $derived(valid && saved && !busy)

  async function submit(e: Event) {
    e.preventDefault()
    if (!canSubmit) return
    busy = true
    error = ''
    try {
      await changeEngineSecret(engine, value.trim())
      value = ''
      done = true
      ondone()
    } catch (err) {
      // 409: a run in progress or a repository in no state to change; 400: the box's
      // own key no longer opens the repository. Both carry the server's sentence.
      error = (err as Error).message
    } finally {
      busy = false
    }
  }

  function close() {
    if (!busy) onclose()
  }
</script>

<div class="backdrop sheet-backdrop" onclick={close} role="presentation">
  <div class="dialog sheet" onclick={(e) => e.stopPropagation()} onkeydown={(e) => e.key === 'Escape' && close()} role="dialog" aria-modal="true" aria-labelledby="bpw-title" tabindex="-1">
    {#if done}
      <div class="ok" aria-hidden="true">✓</div>
      <h2 id="bpw-title">{$t('backup_pw_done_title')}</h2>
      <p class="body">{$t('backup_secret_changed')}</p>
      <div class="actions">
        <button type="button" class="primary" onclick={onclose}>{$t('close')}</button>
      </div>
    {:else}
      <h2 id="bpw-title">{initial ? $t('backup_pw_title_initial', { name }) : $t('backup_secret_change', { name })}</h2>
      <p class="body">{initial ? $t('backup_pw_intro_initial', { name }) : $t('backup_secret_change_explain', { name })}</p>
      <form onsubmit={submit}>
        <PasswordInput bind:value bind:valid min={16} placeholder={$t('backup_secret_new_placeholder')} disabled={busy} />
        <label class="check">
          <input type="checkbox" bind:checked={saved} disabled={busy} />
          <span>{$t('backup_secret_saved', { name })}</span>
        </label>
        {#if error}<p class="err">{error}</p>{/if}
        <div class="actions">
          <button type="button" class="ghost" onclick={close} disabled={busy}>{$t('backup_pw_later')}</button>
          <button type="submit" class="primary" disabled={!canSubmit}>
            {busy ? $t('backup_secret_changing') : $t('backup_secret_change_submit')}
          </button>
        </div>
      </form>
    {/if}
  </div>
</div>

<style>
  .backdrop {
    position: fixed;
    inset: 0;
    z-index: 100;
    display: grid;
    place-items: center;
    background: var(--scrim);
  }
  .dialog {
    width: min(92vw, 28rem);
    background: var(--surface);
    color: var(--text);
    border-radius: var(--r-xl);
    padding: 1.5rem;
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
    outline: none;
  }
  h2 {
    margin: 0;
    font-size: 1.2rem;
  }
  .body {
    margin: 0;
    color: var(--text-muted);
    font-size: 0.9rem;
    line-height: 1.45;
  }
  form {
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
  }
  .check {
    display: flex;
    gap: 0.55rem;
    align-items: flex-start;
    font-size: 0.85rem;
    padding: 0.6rem 0.75rem;
    border-radius: var(--r-sm);
    background: rgb(255 159 10 / 0.12);
    color: var(--text);
  }
  .check input {
    margin-top: 0.15rem;
  }
  .err {
    margin: 0;
    font-size: 0.85rem;
    color: var(--red);
  }
  .ok {
    width: 2.75rem;
    height: 2.75rem;
    border-radius: 50%;
    display: grid;
    place-items: center;
    font-size: 1.4rem;
    font-weight: 700;
    color: #fff;
    background: var(--green);
  }
  .actions {
    display: flex;
    justify-content: flex-end;
    gap: 0.5rem;
    margin-top: 0.25rem;
  }
  .actions button {
    padding: 0.55rem 1.1rem;
    border-radius: var(--r-sm);
    border: none;
    font-size: 0.9rem;
    cursor: pointer;
  }
  .ghost {
    background: var(--surface-sunken);
    color: var(--text);
  }
  .primary {
    background: var(--primary);
    color: var(--text-on-accent);
  }
  .primary:disabled {
    opacity: 0.5;
    cursor: default;
  }
</style>
