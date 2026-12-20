<script lang="ts">
  /**
   * Settings › Ports — every port this server listens on, per network, and what
   * holds each one: an app (Docker publishes it), a program on the host, or
   * something Maison cannot name. Below it, the ports Maison picked for apps that
   * asked for "any free port" (x-compose-app `host-ports`).
   *
   * Read-only. A port bound to every address is reachable on every network the
   * host has, so it gets its own group first instead of being repeated under each
   * interface; a port bound to one address sits under the interface carrying it.
   * Docker's own bridges are folded away unless something listens on them alone.
   */
  import { onMount } from 'svelte'
  import { api } from '../../api/client'
  import { apps } from '../../stores/apps'
  import { t, pick, locale, type Localized } from '../../i18n'

  interface Iface {
    name: string
    addrs: string[] | null
    virtual: boolean
  }
  interface PortEntry {
    proto: 'tcp' | 'udp'
    addr: string
    port: number
    process?: string
    app?: string
    service?: string
    container?: string
    private?: number
    host_port_key?: string
    docker?: boolean
  }
  interface Allocation {
    app: string
    key: string
    port: number
    protocol: string
    label?: Localized
    optional?: boolean
    active: boolean
  }
  interface Report {
    host_proc: boolean
    interfaces: Iface[]
    ports: PortEntry[]
    allocations: Allocation[]
    range: [number, number]
  }

  let report = $state<Report | null>(null)
  let error = $state('')
  let loading = $state(false)
  let showVirtual = $state(false)

  async function load() {
    loading = true
    try {
      report = await api.get<Report>('/api/system/ports')
      error = ''
    } catch (e) {
      error = e instanceof Error ? e.message : String(e)
    } finally {
      loading = false
    }
  }
  onMount(() => void load())

  const appName = (id: string) => $apps.find((a) => a.id === id)?.name || id

  const isWildcard = (a: string) => a === '0.0.0.0' || a === '::' || a === ''
  const isLoopback = (a: string) => a.startsWith('127.') || a === '::1'

  /** One row per port: an IPv4 and an IPv6 socket on the same port and holder are
   *  the same door, shown once with both families noted. */
  interface Row extends PortEntry {
    families: string[]
  }
  function rows(list: PortEntry[]): Row[] {
    const by = new Map<string, Row>()
    for (const p of list) {
      // Keyed on the holder: a socket the host names (docker-proxy) and Docker's
      // own entry for the same published port are one row.
      const who = p.app || p.container ? `c:${p.app ?? ''}/${p.container ?? ''}` : `p:${p.process ?? ''}`
      const k = `${p.proto}|${p.port}|${who}|${isWildcard(p.addr) ? '*' : p.addr}`
      const fam = p.addr.includes(':') ? 'IPv6' : 'IPv4'
      const r = by.get(k)
      if (r) {
        if (!r.families.includes(fam)) r.families.push(fam)
        r.process ||= p.process
      } else {
        by.set(k, { ...p, families: [fam] })
      }
    }
    return [...by.values()]
  }

  interface Group {
    id: string
    title: string
    hint: string
    addrs: string[]
    virtual: boolean
    rows: Row[]
  }

  const groups = $derived.by((): Group[] => {
    if (!report) return []
    const r = report
    const owner = new Map<string, string>() // address → interface
    for (const i of r.interfaces) for (const a of i.addrs ?? []) owner.set(a, i.name)
    const every: PortEntry[] = []
    const per = new Map<string, PortEntry[]>()
    const other: PortEntry[] = []
    for (const p of r.ports) {
      if (isWildcard(p.addr)) every.push(p)
      else {
        const name = owner.get(p.addr) ?? (isLoopback(p.addr) ? 'lo' : '')
        if (name) per.set(name, [...(per.get(name) ?? []), p])
        else other.push(p)
      }
    }
    const out: Group[] = [
      {
        id: '*',
        title: $t('ports_group_all'),
        hint: $t('ports_group_all_hint'),
        addrs: [],
        virtual: false,
        rows: rows(every),
      },
    ]
    for (const i of r.interfaces) {
      const list = per.get(i.name) ?? []
      const lo = i.name === 'lo'
      out.push({
        id: i.name,
        title: lo ? $t('ports_group_loopback') : i.name,
        hint: lo ? $t('ports_group_loopback_hint') : '',
        addrs: i.addrs ?? [],
        // A Docker bridge, or the loopback, with nothing bound to it alone.
        virtual: i.virtual && !list.length,
        rows: rows(list),
      })
    }
    if (other.length) {
      out.push({ id: '?', title: $t('ports_group_other'), hint: $t('ports_group_other_hint'), addrs: [], virtual: false, rows: rows(other) })
    }
    return out
  })

  const hiddenCount = $derived(groups.filter((g) => g.virtual).length)

  /** What usually listens on a port a host's base system opens. Protocol names, so
   *  not translated. */
  const WELL_KNOWN: Record<string, string> = {
    'tcp/22': 'SSH',
    'tcp/25': 'SMTP',
    'tcp/53': 'DNS',
    'udp/53': 'DNS',
    'udp/67': 'DHCP',
    'udp/68': 'DHCP',
    'tcp/111': 'rpcbind',
    'udp/111': 'rpcbind',
    'udp/123': 'NTP',
    'udp/323': 'chrony (NTP)',
    'udp/546': 'DHCPv6',
    'tcp/631': 'CUPS (printing)',
    'udp/5353': 'mDNS',
    'tcp/5355': 'LLMNR (systemd-resolved)',
    'udp/5355': 'LLMNR (systemd-resolved)',
  }

  function holder(p: Row): { main: string; sub: string } {
    if (p.app) {
      const svc = p.service && p.service !== p.app ? ` / ${p.service}` : ''
      return {
        main: appName(p.app) + svc,
        sub: p.private ? $t('ports_forwards_to', { port: String(p.private) }) : '',
      }
    }
    // A container no compose project owns (a plain `docker run`).
    if (p.container) {
      return {
        main: p.container,
        sub: p.private ? $t('ports_forwards_to', { port: String(p.private) }) : '',
      }
    }
    if (p.process) return { main: p.process, sub: $t('ports_host_program') }
    // The host rarely lets Maison see which program holds a socket (AppArmor's
    // docker-default profile refuses /proc/<pid>/fd), so a well-known port gets the
    // service that usually sits there, said as a guess.
    const usual = WELL_KNOWN[`${p.proto}/${p.port}`]
    if (usual) return { main: $t('ports_usually', { name: usual }), sub: $t('ports_host_program') }
    return { main: $t('ports_unknown'), sub: '' }
  }
</script>

<header class="head">
  <h3>{$t('ports')}</h3>
  <p class="hint">{$t('ports_hint')}</p>
  <button class="btn" disabled={loading} onclick={() => load()}>{loading ? $t('loading') : $t('ports_refresh')}</button>
</header>

{#if error}
  <p class="error">{error}</p>
{/if}

{#if !report}
  {#if !error}<p class="hint">{$t('loading')}</p>{/if}
{:else}
  {#if !report.host_proc}
    <p class="warn">{$t('ports_no_host_proc')}</p>
  {/if}

  {#each groups.filter((g) => showVirtual || !g.virtual) as g (g.id)}
    <section class="card">
      <h4>
        {g.title}
        {#each g.addrs as a (a)}<span class="addr mono">{a}</span>{/each}
      </h4>
      {#if g.hint}<p class="hint">{g.hint}</p>{/if}
      {#if !g.rows.length}
        <p class="hint">{$t('ports_none')}</p>
      {:else}
        <div class="scroll">
          <table>
            <thead>
              <tr>
                <th>{$t('ports_col_port')}</th>
                <th>{$t('ports_col_proto')}</th>
                <th>{$t('ports_col_used_by')}</th>
                {#if g.id !== '*'}<th>{$t('ports_col_address')}</th>{/if}
              </tr>
            </thead>
            <tbody>
              {#each g.rows as p (`${p.proto}|${p.addr}|${p.port}|${p.app ?? ''}|${p.container ?? ''}|${p.process ?? ''}`)}
                {@const h = holder(p)}
                <tr>
                  <td class="mono port">{p.port}</td>
                  <td class="mono dim">{p.proto.toUpperCase()}<span class="fam">{p.families.join(' + ')}</span></td>
                  <td>
                    <span class:dim={!p.app && !p.container && !p.process}>{h.main}</span>
                    {#if p.host_port_key}
                      <span class="badge" title={$t('ports_picked_title', { key: p.host_port_key })}>{$t('ports_picked')}</span>
                    {/if}
                    {#if h.sub}<span class="sub">{h.sub}</span>{/if}
                  </td>
                  {#if g.id !== '*'}<td class="mono dim">{p.addr}</td>{/if}
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
    </section>
  {/each}

  {#if hiddenCount}
    <button class="link" onclick={() => (showVirtual = !showVirtual)}>
      {showVirtual ? $t('ports_hide_virtual') : $t('ports_show_virtual', { count: String(hiddenCount) })}
    </button>
  {/if}

  <section class="card">
    <h4>{$t('ports_picked_heading')}</h4>
    <p class="hint">
      {$t('ports_picked_hint', { low: String(report.range[0]), high: String(report.range[1]) })}
    </p>
    {#if !report.allocations.length}
      <p class="hint">{$t('ports_picked_none')}</p>
    {:else}
      <div class="scroll">
        <table>
          <thead>
            <tr>
              <th>{$t('ports_col_app')}</th>
              <th>{$t('ports_col_purpose')}</th>
              <th>{$t('ports_col_port')}</th>
              <th>{$t('ports_col_proto')}</th>
            </tr>
          </thead>
          <tbody>
            {#each report.allocations as a (`${a.app}|${a.key}`)}
              <tr>
                <td>{appName(a.app)}</td>
                <td>
                  {pick(a.label, $locale, '')}
                  <span class="mono dim" class:sub={!!a.label}>{a.key}</span>
                </td>
                {#if !a.active}
                  <td class="dim" title={$t('ports_inactive_title')}>{$t('ports_inactive')}</td>
                {:else}
                  <td class="mono port">{a.port || $t('ports_not_yet')}</td>
                {/if}
                <td class="mono dim">
                  {a.protocol.toUpperCase()}
                  {#if a.optional}<span class="sub">{$t('ports_optional')}</span>{/if}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  </section>
{/if}

<style>
  .head {
    max-width: 52rem;
    margin-bottom: 1rem;
  }
  .card {
    max-width: 52rem;
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: 12px;
    padding: 1rem 1.25rem;
    margin-bottom: 1.25rem;
  }
  h3 {
    margin: 0 0 0.25rem;
    font-size: 1.05rem;
    font-weight: 600;
    color: var(--text);
  }
  h4 {
    margin: 0 0 0.35rem;
    font-size: 0.95rem;
    font-weight: 600;
    color: var(--text);
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: 0.4rem;
  }
  .addr {
    font-size: 0.75rem;
    font-weight: 400;
    color: var(--text-muted);
    background: var(--surface-3);
    border-radius: 4px;
    padding: 0 0.3rem;
  }
  .hint {
    margin: 0 0 0.5rem;
    color: var(--text-subtle);
    font-size: 0.85rem;
    line-height: 1.5;
  }
  .warn,
  .error {
    max-width: 52rem;
    margin: 0 0 1rem;
    padding: 0.5rem 0.7rem;
    border-radius: 8px;
    font-size: 0.85rem;
  }
  .warn {
    background: var(--surface-3);
    color: var(--text);
  }
  .error {
    color: var(--red);
    border: 1px solid var(--red);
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
    vertical-align: top;
  }
  .port {
    font-weight: 600;
    white-space: nowrap;
  }
  .mono {
    font-family: ui-monospace, monospace;
  }
  .dim {
    color: var(--text-muted);
  }
  .fam,
  .sub {
    display: block;
    font-size: 0.7rem;
    color: var(--text-muted);
  }
  .badge {
    margin-left: 0.35rem;
    padding: 0 0.4rem;
    border-radius: 999px;
    background: var(--primary);
    color: #fff;
    font-size: 0.68rem;
    font-weight: 600;
    white-space: nowrap;
  }
  .btn {
    border: 1px solid var(--border);
    background: none;
    border-radius: 6px;
    padding: 0.2rem 0.6rem;
    font: inherit;
    font-size: 0.8rem;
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
  .link {
    display: block;
    margin: -0.5rem 0 1.25rem;
    border: none;
    background: none;
    padding: 0;
    font: inherit;
    font-size: 0.8rem;
    color: var(--primary);
    cursor: pointer;
  }
</style>
