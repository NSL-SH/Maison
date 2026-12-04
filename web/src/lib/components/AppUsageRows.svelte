<script lang="ts">
  /**
   * The per-app usage table: one sortable row per compose project.
   *
   * Shared by the two places that show it — the monitor modal behind the System
   * status widget, and the Apps tab of the Resources page. Both read the same
   * "appstats" channel, so the only thing that would differ if this were written
   * twice is the details, which is exactly the kind of difference a user notices
   * and cannot explain.
   *
   * It owns the sort and the join against the apps store; the surrounding totals,
   * heading and chrome belong to each caller.
   *
   * The Resources page passes two extras, which the monitor modal does not:
   *
   *   series  CPU and RAM over time per app. Each cell then draws a sparkline in
   *           place of the instant bar, with the current figure beside it.
   *   disk    each app's data folder (AppData/<id>) from the last disk scan. Adds
   *           a Disk column, and lists the installed apps that are not running
   *           too — a stopped app still holds its data.
   */
  import { appStats, type AppStat } from '../stores/appstats'
  import { apps } from '../stores/apps'
  import { renderSize } from '../format'
  import { t } from '../i18n'
  import Sparkline from './Sparkline.svelte'

  type Point = { at: number; value: number }

  let {
    onopen = undefined as ((id: string) => void) | undefined,
    series = undefined as Record<string, { cpu: Point[]; mem: Point[] }> | undefined,
    gapMs = 0,
    disk = undefined as Record<string, number> | null | undefined,
  } = $props()

  type SortKey = 'cpu' | 'mem' | 'disk'
  let sort = $state<SortKey>('cpu')

  const snap = $derived($appStats)
  const withDisk = $derived(disk !== undefined)

  // The apps whose tiles exist, keyed by the compose project the sampler reports.
  const byId = $derived(new Map($apps.map((a) => [a.id, a])))

  const rows = $derived.by(() => {
    const running = snap?.apps ?? []
    const seen = new Set(running.map((s) => s.id))
    // With the Disk column, an installed app that is not running is still a row.
    const idle: AppStat[] = withDisk
      ? $apps
          .filter((a) => !seen.has(a.id))
          .map((a) => ({ id: a.id, cpu_percent: 0, mem_usage: 0, mem_percent: 0, containers: 0 }))
      : []
    const diskOf = (id: string) => disk?.[id] ?? -1
    return (
      [...running, ...idle]
        .map((s) => ({
          ...s,
          app: byId.get(s.id),
          name: byId.get(s.id)?.name ?? s.id,
          stopped: !seen.has(s.id),
          disk: diskOf(s.id),
        }))
        // The backend already orders by CPU; re-sorting here is what makes the
        // column headers switchable without another round trip.
        .sort((a, b) =>
          sort === 'cpu'
            ? b.cpu_percent - a.cpu_percent || b.mem_usage - a.mem_usage
            : sort === 'mem'
              ? b.mem_usage - a.mem_usage || b.cpu_percent - a.cpu_percent
              : b.disk - a.disk || b.cpu_percent - a.cpu_percent,
        )
    )
  })

  const diskMax = $derived(Math.max(1, ...Object.values(disk ?? {})))

  /** CPU is a share of the whole box, so most apps sit near zero: a fixed 0-100
   *  scale would flatten every line. The row's own peak sets the scale, floored at
   *  5 % so an idle app's noise is not drawn as a mountain. */
  const cpuScale = (pts: Point[]) => Math.max(5, ...pts.map((p) => p.value))

  function open(id: string) {
    if (onopen && byId.get(id)) onopen(id)
  }
</script>

<div class="head" class:graphs={!!series} class:disk={withDisk}>
  <span class="col-app">{$t('app')}</span>
  <button class="col-num" class:active={sort === 'cpu'} onclick={() => (sort = 'cpu')}>CPU</button>
  <button class="col-num" class:active={sort === 'mem'} onclick={() => (sort = 'mem')}>RAM</button>
  {#if withDisk}
    <button class="col-num" class:active={sort === 'disk'} onclick={() => (sort = 'disk')}>
      {$t('resources_apps_disk')}
    </button>
  {/if}
</div>

<div class="rows">
  {#if !snap}
    <p class="hint">{$t('loading')}</p>
  {:else if !rows.length}
    <p class="hint">{$t('monitor_empty')}</p>
  {:else}
    {#each rows as r (r.id)}
      <button
        class="row"
        class:graphs={!!series}
        class:disk={withDisk}
        class:stopped={r.stopped}
        onclick={() => open(r.id)}
        disabled={!onopen || !r.app}
      >
        <span class="icon">
          {#if r.app?.icon}
            <img src={r.app.icon} alt="" />
          {:else}
            <span class="letter">{r.name.slice(0, 1).toUpperCase()}</span>
          {/if}
        </span>
        <span class="name">
          {r.name}
          {#if r.containers > 1}
            <span class="svc">{$t('monitor_services', { count: String(r.containers) })}</span>
          {/if}
        </span>
        {#if series}
          {@const s = series[r.id]}
          <span class="metric">
            <span class="spark">
              <Sparkline points={s?.cpu ?? []} max={cpuScale(s?.cpu ?? [])} {gapMs} height={22} label="CPU" />
            </span>
            <span class="num">{r.stopped ? '—' : `${r.cpu_percent.toFixed(1)}%`}</span>
          </span>
          <span class="metric">
            <span class="spark">
              <Sparkline points={s?.mem ?? []} {gapMs} height={22} color="var(--turquoise)" label="RAM" />
            </span>
            <span class="num">{r.stopped ? '—' : renderSize(r.mem_usage)}</span>
          </span>
        {:else}
          <span class="metric">
            <span class="bar"><span class="fill" style:width={`${r.cpu_percent}%`}></span></span>
            <span class="num">{r.cpu_percent.toFixed(1)}%</span>
          </span>
          <span class="metric">
            <span class="bar">
              <span class="fill mem" style:width={`${r.mem_percent}%`}></span>
            </span>
            <span class="num">{renderSize(r.mem_usage)}</span>
          </span>
        {/if}
        {#if withDisk}
          <span class="metric">
            <span class="bar">
              <span class="fill disk" style:width={`${r.disk > 0 ? (r.disk / diskMax) * 100 : 0}%`}></span>
            </span>
            <span class="num">{r.disk >= 0 ? renderSize(r.disk) : '—'}</span>
          </span>
        {/if}
      </button>
    {/each}
  {/if}
</div>

<style>
  .head {
    display: grid;
    grid-template-columns: 1fr 8rem 8rem;
    align-items: center;
    gap: 0.5rem;
    padding: 0 0.5rem 0.35rem;
    border-bottom: 1px solid var(--border);
  }
  .col-app {
    font-size: 0.75rem;
    color: var(--text-muted);
  }
  .col-num {
    background: none;
    border: none;
    padding: 0;
    text-align: right;
    font-size: 0.75rem;
    color: var(--text-muted);
    cursor: pointer;
  }
  .col-num.active {
    color: var(--primary);
    font-weight: 600;
  }
  .rows {
    overflow-y: auto;
    margin: 0 -0.25rem;
    padding: 0.25rem;
  }
  .row {
    display: grid;
    grid-template-columns: 1.75rem 1fr 8rem 8rem;
    align-items: center;
    gap: 0.5rem;
    width: 100%;
    padding: 0.45rem 0.5rem;
    background: none;
    border: none;
    border-radius: 8px;
    text-align: left;
    color: inherit;
    font: inherit;
    cursor: pointer;
  }
  .row:hover:not(:disabled) {
    background: var(--surface-3);
  }
  .row:disabled {
    cursor: default;
  }
  .icon {
    width: 1.75rem;
    height: 1.75rem;
    display: grid;
    place-items: center;
  }
  .icon img {
    width: 100%;
    height: 100%;
    object-fit: contain;
    border-radius: var(--radius-thumb);
  }
  .letter {
    width: 100%;
    height: 100%;
    display: grid;
    place-items: center;
    border-radius: var(--radius-thumb);
    background: var(--primary);
    color: var(--text-on-accent);
    font-size: 0.75rem;
    font-weight: 600;
  }
  .name {
    font-size: 0.875rem;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .svc {
    margin-left: 0.35rem;
    font-size: 0.7rem;
    color: var(--text-subtle);
  }
  .metric {
    display: grid;
    grid-template-columns: 1fr auto;
    align-items: center;
    gap: 0.4rem;
  }
  .bar {
    height: 6px;
    border-radius: 3px;
    background: var(--surface-3);
    overflow: hidden;
  }
  .fill {
    display: block;
    height: 100%;
    max-width: 100%;
    background: var(--primary);
    border-radius: 3px;
    transition: width 0.5s ease;
  }
  .fill.mem {
    background: var(--turquoise);
  }
  .fill.disk {
    background: var(--orange);
  }
  /* Resources › Apps: graphs in the CPU and RAM cells, and a Disk column. */
  .head.graphs {
    grid-template-columns: 1fr 10rem 10rem;
  }
  .row.graphs {
    grid-template-columns: 1.75rem 1fr 10rem 10rem;
  }
  .head.disk {
    grid-template-columns: 1fr 10rem 10rem 7rem;
  }
  .row.disk {
    grid-template-columns: 1.75rem 1fr 10rem 10rem 7rem;
  }
  .spark {
    min-width: 0;
  }
  .row.stopped .name {
    color: var(--text-subtle);
  }
  .num {
    font-size: 0.75rem;
    color: var(--text-muted);
    font-variant-numeric: tabular-nums;
    min-width: 3.75rem;
    text-align: right;
  }
  .hint {
    margin: 1rem 0;
    text-align: center;
    color: var(--text-subtle);
    font-size: 0.85rem;
  }
  @media (max-width: 560px) {
    .head {
      grid-template-columns: 1fr 5rem 5rem;
    }
    .row {
      grid-template-columns: 1.75rem 1fr 5rem 5rem;
    }
    .head.disk {
      grid-template-columns: 1fr 5rem 5rem 4.5rem;
    }
    .row.disk {
      grid-template-columns: 1.75rem 1fr 5rem 5rem 4.5rem;
    }
    .metric .spark {
      display: none;
    }
    .metric .bar {
      display: none;
    }
  }
</style>
