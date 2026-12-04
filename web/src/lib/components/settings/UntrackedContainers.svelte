<script lang="ts">
  /**
   * Settings › Resources › Apps — the containers no app accounts for.
   *
   * The usage table above it is one row per app; this is everything else on the
   * host, so the page accounts for every container: a compose project Maison
   * neither installed nor recognises, or a container started with a plain
   * `docker run`. None of them is an app, so there is no lifecycle to run one
   * within: the owner can stop one or remove it, and that is all. The server checks
   * the container is still untracked when it acts, and refuses the dashboard's own.
   * Remove asks twice: it is final (bind-mounted data on the disk stays).
   *
   * Mounted only while the Apps tab is showing, so it polls only then.
   */
  import { onMount } from 'svelte'
  import {
    fetchUntracked,
    stopUntracked,
    removeUntracked,
    type UntrackedContainer,
  } from '../../stores/storage'
  import { t } from '../../i18n'

  let list = $state<UntrackedContainer[] | null>(null)
  let error = $state('')

  async function load() {
    try {
      list = await fetchUntracked()
      error = ''
    } catch (e) {
      error = String(e)
    }
  }

  // The container an action is running on, and the one whose Remove awaits its
  // second click.
  let busy = $state('')
  let confirming = $state('')

  async function act(c: UntrackedContainer, action: 'stop' | 'remove') {
    if (action === 'remove' && confirming !== c.id) {
      confirming = c.id
      return
    }
    confirming = ''
    busy = c.id
    error = ''
    try {
      await (action === 'stop' ? stopUntracked(c.id) : removeUntracked(c.id))
      await load()
    } catch (e) {
      error = e instanceof Error ? e.message : String(e)
    } finally {
      busy = ''
    }
  }

  onMount(() => {
    void load()
    const poll = setInterval(load, 10_000)
    return () => clearInterval(poll)
  })
</script>

<h4>{$t('untracked_title')}</h4>
<p class="hint">{$t('untracked_hint')}</p>
{#if error}
  <p class="error">{error}</p>
{/if}
{#if !list}
  <p class="hint">{$t('loading')}</p>
{:else if !list.length}
  <p class="hint">{$t('untracked_empty')}</p>
{:else}
  <div class="scroll">
    <table>
      <thead>
        <tr>
          <th>{$t('untracked_col_name')}</th>
          <th>{$t('untracked_col_image')}</th>
          <th>{$t('untracked_col_state')}</th>
          <th>{$t('untracked_col_project')}</th>
          <th></th>
        </tr>
      </thead>
      <tbody>
        {#each list as c (c.id)}
          <tr>
            <td class="mono" title={c.id}>{c.name || c.id}</td>
            <td class="mono dim wrap">{c.image}</td>
            <td>
              <span class="state" class:running={c.state === 'running'}></span>
              {c.status || c.state}
            </td>
            <td class="mono dim">{c.project ? (c.service ? `${c.project} / ${c.service}` : c.project) : '—'}</td>
            <td class="actions">
              {#if c.dashboard}
                <span class="dim">{$t('untracked_dashboard')}</span>
              {:else}
                {#if c.state === 'running' || c.state === 'restarting'}
                  <button class="btn" disabled={!!busy} onclick={() => act(c, 'stop')}>
                    {busy === c.id ? $t('untracked_working') : $t('untracked_stop')}
                  </button>
                {/if}
                <button
                  class="btn"
                  class:danger={confirming === c.id}
                  disabled={!!busy}
                  onclick={() => act(c, 'remove')}
                >
                  {confirming === c.id ? $t('untracked_remove_confirm') : $t('untracked_remove')}
                </button>
                {#if confirming === c.id}
                  <button class="btn subtle" onclick={() => (confirming = '')}>{$t('cancel')}</button>
                {/if}
              {/if}
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </div>
{/if}

<style>
  h4 {
    margin: 0 0 0.25rem;
    font-size: 0.9rem;
  }
  .hint {
    color: var(--text-muted);
    font-size: 0.8rem;
    margin: 0 0 0.5rem;
  }
  .error {
    color: var(--red);
    font-size: 0.8rem;
    margin: 0;
  }
  .scroll {
    overflow-x: auto;
  }
  table {
    width: 100%;
    border-collapse: collapse;
    font-size: 0.8rem;
  }
  th {
    text-align: left;
    font-weight: 500;
    font-size: 0.75rem;
    color: var(--text-muted);
    padding: 0 0.5rem 0.35rem;
    border-bottom: 1px solid var(--border);
  }
  td {
    padding: 0.4rem 0.5rem;
    border-bottom: 1px solid var(--border);
    vertical-align: middle;
  }
  /* The name and the buttons stay on one line; the image and the state wrap, so
     the table fits the settings panel without a sideways scroll. */
  td:first-child,
  td.actions {
    white-space: nowrap;
  }
  td.wrap {
    word-break: break-all;
  }
  .mono {
    font-family: ui-monospace, monospace;
  }
  .dim {
    color: var(--text-muted);
  }
  .state {
    display: inline-block;
    width: 0.5rem;
    height: 0.5rem;
    margin-right: 0.35rem;
    border-radius: 50%;
    background: var(--text-muted);
  }
  .state.running {
    background: var(--green);
  }
  .actions {
    text-align: right;
  }
  .actions .dim {
    font-size: 0.75rem;
  }
  .btn {
    margin-left: 0.3rem;
    border: 1px solid var(--border);
    background: none;
    border-radius: 6px;
    padding: 0.2rem 0.55rem;
    font: inherit;
    font-size: 0.75rem;
    color: inherit;
    cursor: pointer;
  }
  .btn:hover:not(:disabled) {
    background: var(--surface-3);
  }
  .btn:disabled {
    opacity: 0.55;
    cursor: default;
  }
  .btn.danger {
    border-color: var(--red);
    color: var(--red);
  }
  .btn.subtle {
    border-color: transparent;
    color: var(--text-muted);
  }
</style>
