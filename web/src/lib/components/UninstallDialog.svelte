<script lang="ts">
  import { uninstallTarget } from '../stores/ui'
  import { apps, uninstallApp } from '../stores/apps'
  import { t } from '../i18n'

  let { target }: { target: { id: string; name: string } } = $props()

  // One sentence, the same on every box: the dialog asks nothing of the server, so it
  // is complete on its first frame and the click is never kept waiting. Where the
  // backup goes, and whether one is made at all, is a setting the owner chose in
  // Settings → Backups, and the tile says the rest — its bar, then its failure or the
  // server's refusal.

  // The apps that declare this one as their parent. They are named, and nothing
  // more: an uninstall removes exactly the app that was asked for. `parent` is a
  // maintainer's claim about someone else's app, and letting it delete a second
  // app's data would make one misspelling in a compose file destructive.
  const extensions = $derived($apps.filter((a) => a.parent === target.id))

  /** Whether the app being removed is itself a backup engine — the Kopia app on a stock
   *  box. Its engine directory, repository password included, lives in its app folder
   *  and leaves with it, so this is the one uninstall that takes backups down with it,
   *  and the one the dialog gates. Read from the app list, so the gate is there from the
   *  first frame. */
  const isEngine = $derived(!!$apps.find((a) => a.id === target.id)?.backup_engine)
  let engineAck = $state(false)

  /** What this uninstall would do with the data, from the live app list — the server
   *  works it out from the backup settings and re-sends the list when they change, so
   *  the sentence is right on the first frame with nothing to load. Deleting the data
   *  and being refused are said in red; an older server that sends nothing reads as the
   *  ordinary backed-up case. */
  const outcome = $derived($apps.find((a) => a.id === target.id)?.uninstall_outcome ?? 'backup')
  const bodyKey = $derived(
    outcome === 'delete' ? 'uninstall_body_delete' : outcome === 'refused' ? 'uninstall_body_refused' : 'uninstall_body',
  )

  function close() {
    uninstallTarget.set(null)
  }

  function confirm() {
    uninstallApp(target.id)
    close()
  }
</script>

<div class="backdrop sheet-backdrop" onclick={close} role="presentation">
  <div class="dialog sheet" onclick={(e) => e.stopPropagation()} role="presentation">
    <h2>{$t('uninstall')} {target.name}?</h2>
    <p class="body" class:danger-text={outcome !== 'backup'}>{$t(bodyKey, { name: target.name })}</p>

    {#if isEngine}
      <p class="note warn">{$t('uninstall_engine_warn')}</p>
      <label class="check">
        <input type="checkbox" bind:checked={engineAck} />
        <span>{$t('uninstall_engine_confirm')}</span>
      </label>
    {/if}

    {#if extensions.length > 0}
      <p class="note">
        {$t('uninstall_extensions_stay')}
        <strong>{extensions.map((a) => a.name).join(', ')}</strong>
      </p>
    {/if}

    <div class="actions">
      <button class="ghost" onclick={close}>{$t('cancel')}</button>
      <button class="danger" onclick={confirm} disabled={isEngine && !engineAck}>
        {$t('uninstall')}
      </button>
    </div>
  </div>
</div>

<style>
  .backdrop {
    position: fixed;
    inset: 0;
    z-index: 110;
    background: var(--scrim);
    display: grid;
    place-items: center;
  }
  .dialog {
    width: min(92vw, 26rem);
    background: #fff;
    border-radius: var(--r-xl);
    padding: 1.25rem 1.4rem;
    color: var(--grey-800);
  }
  h2 {
    margin: 0 0 0.5rem;
    font-size: 1.1rem;
  }
  .body {
    margin: 0 0 0.9rem;
    color: var(--text-subtle);
    font-size: 0.9rem;
  }
  .body.danger-text {
    color: var(--red);
    font-weight: 500;
  }
  .check {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    font-size: 0.9rem;
    cursor: pointer;
  }
  .note {
    margin: 0.4rem 0 0;
    font-size: 0.78rem;
    color: var(--text-subtle);
  }
  .note.warn {
    margin-top: 0.75rem;
  }
  .actions {
    display: flex;
    justify-content: flex-end;
    gap: 0.5rem;
    margin-top: 1.1rem;
  }
  .actions button {
    padding: 0.5rem 1.1rem;
    border-radius: 8px;
    border: none;
    font-size: 0.875rem;
  }
  .ghost {
    background: hsla(208, 16%, 94%, 1);
    color: var(--grey-800);
  }
  .danger {
    background: var(--red);
    color: #fff;
  }
  button:disabled {
    opacity: 0.6;
  }
</style>
