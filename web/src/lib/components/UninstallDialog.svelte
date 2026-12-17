<script lang="ts">
  import { uninstallTarget } from '../stores/ui'
  import { apps, uninstallApp } from '../stores/apps'
  import { fetchBackupStatus } from '../stores/backupengine'
  import { engineLabel } from '../stores/backups'
  import { t } from '../i18n'

  let { target }: { target: { id: string; name: string } } = $props()

  // The apps that declare this one as their parent. They are named, and nothing
  // more: an uninstall removes exactly the app that was asked for. `parent` is a
  // maintainer's claim about someone else's app, and letting it delete a second
  // app's data would make one misspelling in a compose file destructive.
  const extensions = $derived($apps.filter((a) => a.parent === target.id))

  let zip = $state(false)

  /** Where this uninstall's backup will be written, so the dialog can say so.
   *
   *  It has to be named out loud. An uninstall is the one destructive thing a user does
   *  on purpose, and "your data is safe" is only a true sentence if it says *where* —
   *  on a box backing up offsite the answer is a repository, and on a default install
   *  it is the same disk the app was on, which is a rollback and not a safety net.
   *
   *  Read from the engines ticked for uninstalls, not from the schedule's: the two are
   *  separate settings. None ticked is a real answer — the app is removed WITHOUT a
   *  backup — and so is a ticked engine that is not installed, which makes the server
   *  refuse; `missing` is what tells those two apart.
   *
   *  It is information only: nothing waits on it. Until the status call answers (or if
   *  it never does) the copy is the generic wording, and the button works all along —
   *  the server resolves the engines itself, and anything it refuses lands on the tile. */
  let loaded = $state(false)
  let receivers = $state<{ id: string; label: string; offsite: boolean }[]>([])
  let missing = $state<string[]>([])
  /** Whether the app being removed is itself a backup engine — the Kopia app on a stock
   *  box. Its engine directory, repository password included, lives in its app folder
   *  and leaves with it, so this is the one uninstall that takes backups down with it,
   *  and the one the dialog gates. Read from the app list the dialog already holds, not
   *  from the status call, so the gate is there from the first frame. */
  const isEngine = $derived(!!$apps.find((a) => a.id === target.id)?.backup_engine)
  let engineAck = $state(false)
  fetchBackupStatus()
    .then((s) => {
      receivers = (s.engines ?? [])
        .filter((e) => e.enabled)
        .map((e) => ({ id: e.id, label: engineLabel(e.id, e.name, (k) => $t(k)), offsite: e.offsite }))
      missing = s.missing ?? []
      loaded = true
    })
    .catch(() => {})

  const engineName = $derived(receivers.map((e) => e.label).join(' and '))
  /** No engine is enabled and none is missing: this uninstall deletes. */
  const noBackup = $derived(loaded && receivers.length === 0 && missing.length === 0)
  const onlyLocal = $derived(receivers.length > 0 && receivers.every((e) => !e.offsite))

  // Zipping is a local-engine idea. An engine that deduplicates ignores it — a zip is
  // one opaque blob whose every byte changes when anything inside it does — so offering
  // the checkbox against a repository would offer a setting with no effect.
  const canZip = $derived(receivers.some((e) => !e.offsite))

  function close() {
    uninstallTarget.set(null)
  }

  // Click and gone: the dialog waits on nothing. The tile takes over at once — its red
  // bar (backing up, then removing) and, if it comes to that, the failure or the
  // server's refusal — so there is nothing left for the dialog to show.
  function confirm() {
    uninstallApp(target.id, canZip && zip)
    close()
  }
</script>

<div class="backdrop sheet-backdrop" onclick={close} role="presentation">
  <div class="dialog sheet" onclick={(e) => e.stopPropagation()} role="presentation">
    <h2>{$t('uninstall')} {target.name}?</h2>
    <p class="body">
      {#if noBackup}
        No backup engine is set to receive uninstalls, so this stops and removes the app's
        containers and <strong>deletes its data</strong> — nothing is kept. To keep a copy,
        tick an engine for uninstalls in Settings → Backups first. It runs in the background: the
        tile shows the progress.
      {:else if engineName}
        This backs the app up to <strong>{engineName}</strong>, then stops and removes its
        containers. Your data is never deleted — the backup is an ordinary one, listed on the
        Backups page, and the app can be reinstalled on top of it from the App Store. It runs in
        the background: the tile shows the progress.
      {:else}
        This backs the app up, then stops and removes its containers. Your data is never deleted —
        the backup is an ordinary one, listed on the Backups page, and the app can be reinstalled
        on top of it from the App Store. It runs in the background: the tile shows the progress.
      {/if}
    </p>

    {#if missing.length > 0}
      <p class="note warn">
        Uninstalls are set to be backed up to <strong>{missing.join(', ')}</strong>, which is not
        installed on this server, so this uninstall will be refused and the app kept. Fix it in
        Settings → Backups, or uninstall the app without a backup from its own Settings → Backups
        tab.
      </p>
    {/if}

    {#if isEngine}
      <p class="note warn">{$t('uninstall_engine_warn')}</p>
      <label class="check">
        <input type="checkbox" bind:checked={engineAck} />
        <span>{$t('uninstall_engine_confirm')}</span>
      </label>
    {/if}

    {#if canZip}
      <label class="check">
        <input type="checkbox" bind:checked={zip} />
        <span>Compress the archive to a <code>.zip</code></span>
      </label>
      <p class="note">
        {#if zip}
          Smaller on disk, but slower to make and to restore. Without it the app's folder is
          simply moved into the backups directory, which is instant at any size.
        {:else}
          The app's folder is moved into the backups directory as it is — instant, whatever the
          app's size.
        {/if}
      </p>
    {/if}

    {#if extensions.length > 0}
      <p class="note">
        {$t('uninstall_extensions_stay')}
        <strong>{extensions.map((a) => a.name).join(', ')}</strong>
      </p>
    {/if}

    {#if onlyLocal}
      <p class="note warn">
        {engineName} keeps the backup on this server's own disk, so it protects against a mistaken
        uninstall but not against losing the disk. Choose a remote engine in Settings → Backups if
        you need that.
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
  code {
    background: hsla(208, 16%, 94%, 1);
    padding: 0 0.25rem;
    border-radius: 4px;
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
