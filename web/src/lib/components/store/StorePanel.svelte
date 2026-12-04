<script lang="ts">
  import { onMount } from 'svelte'
  import { storeApp } from '../../stores/ui'
  import { backToCatalog, closeStore, openSettings, openStoreApp } from '../../route'
  import { bare, refOf, refPath } from '../../storeref'
  import { fetchStore, hiddenByAudience, isHidden, type StoreApp, type StoreData } from '../../stores/store'
  import { settings } from '../../stores/settings'
  import { compatSummary } from '../../requirements'
  import { apps } from '../../stores/apps'
  import { sanitizeProject } from '../../project'
  import { loc, t } from '../../i18n'
  import AppDetail from './AppDetail.svelte'
  import InstallButton from './InstallButton.svelte'

  let data = $state<StoreData | null>(null)
  let loading = $state(true)
  let error = $state('')
  let category = $state('All')
  let developer = $state('All')
  let store = $state('All')
  let search = $state('')
  // Which app's detail page is showing lives in the URL (/store/<app>), not here:
  // the route owns it so deep links, Back and the in-panel back arrow all agree.
  const selected = $derived($storeApp)

  onMount(load)
  function load() {
    loading = true
    fetchStore()
      .then((d) => (data = d))
      .catch((e) => (error = String(e)))
      .finally(() => (loading = false))
  }

  const installedIds = $derived(new Set($apps.map((a) => a.id)))
  const isInstalled = (a: StoreApp) => installedIds.has(sanitizeProject(a.id))

  // The merged catalog: one entry per app, the copy that won the id collision.
  // The payload carries every store's copy — see StoreApp.primary — so anything
  // that must show each app once reads this rather than data.apps.
  // `data?.apps ?? []`, not `data ? data.apps : []`: an older server (or one whose
  // store never synced) sends apps as null rather than [], and a guard on `data`
  // alone passes — data is the response object, it is the field that is missing.
  // The throw that followed happened inside a derived, mid-render, so the panel
  // never left its loading branch and the store hung on "Loading…" forever
  // instead of showing an empty grid. Never reach through `data` unguarded here.
  const catalog = $derived((data?.apps ?? []).filter((a) => a.primary !== false))
  // Developers across the whole payload, not just the merged catalog: the browse
  // is grouped by store and shows every store's own copy, so a developer that only
  // appears in a non-primary copy must still be selectable.
  const developers = $derived(
    [...new Set((data?.apps ?? []).map((a) => a.developer).filter(Boolean))].sort(),
  )
  // The configured stores, in the order the box has them — from the payload when
  // the server sends them, else recovered from the apps themselves (older server).
  // Order matters here: it is the order the groups appear in.
  const stores = $derived.by(() => {
    if (data?.sources?.length) return data.sources
    const byURL = new Map<string, string>()
    for (const a of data?.apps ?? []) {
      if (a.store && !byURL.has(a.store)) byURL.set(a.store, a.store_name || a.store)
    }
    return [...byURL].map(([url, name]) => ({ url, name }))
  })
  // What to call a store: the name it declares in store.json, else its address
  // minus the implied scheme. Never "owner/repo" derived from the path — that is
  // one forge's layout, meaningless elsewhere, and it collapses two refs of the
  // same repository (main and a test branch) into one label you cannot tell apart.
  // Same rule the server states in appstore.readStoreName. Two stores that declare
  // the *same* name hit that problem anyway — two branches of one repo share their
  // store.json — so a name used twice falls back to the address for both.
  const storeLabels = $derived.by(() => {
    const uses = new Map<string, number>()
    for (const s of stores) {
      const n = s.name && s.name !== s.url ? s.name : ''
      if (n) uses.set(n, (uses.get(n) ?? 0) + 1)
    }
    const out = new Map<string, string>()
    for (const s of stores) {
      const n = s.name && s.name !== s.url ? s.name : ''
      out.set(s.url, n && uses.get(n) === 1 ? n : bare(s.url))
    }
    return out
  })
  const storeLabel = (url: string): string => storeLabels.get(url) ?? bare(url)
  const browsing = $derived(
    category === 'All' && developer === 'All' && store === 'All' && !search.trim(),
  )

  // Everything matching the toolbar, across every store. The store is NOT filtered
  // here — it decides which *group* an app lands in, below.
  //
  // An extension (an app declaring a `parent`) is an ordinary catalog app here:
  // many work without their parent (a Stremio add-on serves any Stremio client),
  // so folding them out of the grid would hide installable apps. The link between
  // the two lives on the detail pages only (AppDetail: "Extends" / Extensions).
  //
  // An app this box cannot run is left out, unless Settings › App stores says
  // to list them (show_unsupported_apps, a box setting) — and never from a
  // search, because a search that cannot find an installable app is simply
  // wrong: someone typing "minecraft" on a tunnelled box should find it greyed out with the reason, not
  // conclude the store has no such app.
  const matching = $derived.by(() => {
    const q = search.trim().toLowerCase()
    return (data?.apps ?? []).filter((a) => {
      if (category !== 'All' && a.category !== category) return false
      if (developer !== 'All' && a.developer !== developer) return false
      if (q && !`${$loc(a.title, a.name)} ${a.name} ${$loc(a.tagline)} ${a.category}`.toLowerCase().includes(q)) return false
      return true
    })
  })
  // The two reasons an app is left out of the browse are different, and a search
  // treats them differently:
  //  - an app this box cannot run is a fact about the box. A search finds it,
  //    greyed, with the reason (the minecraft case above).
  //  - a technical app is about who it is for. Searching does not bring it back:
  //    a non-technical owner typing "terminal" should not be handed a root shell.
  //    The search footer says how many technical apps also match and shows them
  //    for this visit (revealTechnical), without changing the box setting.
  // Each comes back for good when its switch in Settings › App stores is on.
  let revealTechnical = $state(false)
  const unsupported = (a: StoreApp) => isHidden(a.compat) && !$settings.show_unsupported_apps
  const technicalHidden = (a: StoreApp) => hiddenByAudience(a, $settings.show_technical_apps || revealTechnical)
  const hidden = (a: StoreApp) => unsupported(a) || technicalHidden(a)
  const searching = $derived(search.trim() !== '')
  const filtered = $derived(matching.filter((a) => !(searching ? technicalHidden(a) : hidden(a))))
  /** How many apps the current filter leaves out of the browse. */
  const hiddenCount = $derived(matching.filter(hidden).length)
  /** Technical apps matching the search but not shown: counted once per app,
   *  however many stores carry it. */
  const technicalMatches = $derived(
    searching ? new Set(matching.filter(technicalHidden).map((a) => a.id.toLowerCase())).size : 0,
  )

  // The browse, grouped by store rather than merged. Stores are never folded into
  // one another: an app shipped by two of them appears under each, with that
  // store's own version and metadata, and installing from a tile installs the copy
  // it belongs to. Picking a store in the toolbar narrows this to that one group —
  // the heading stays, so what you are looking at is always named.
  //
  // A store contributing nothing to the current filter drops out; a store with no
  // apps at all never appears. The toolbar is not repeated per group.
  const groups = $derived(
    stores
      .filter((s) => store === 'All' || s.url === store)
      .map((s) => ({
        url: s.url,
        name: storeLabel(s.url),
        apps: filtered.filter((a) => a.store === s.url),
      }))
      .filter((g) => g.apps.length > 0),
  )

  const featured = $derived.by(() => {
    if (!data) return [] as StoreApp[]
    const byId = new Map(catalog.map((a) => [a.id.toLowerCase(), a]))
    // Dedupe: a store's recommend-list may repeat an id, which would otherwise
    // produce duplicate keys in the featured {#each} (Svelte each_key_duplicate).
    const seen = new Set<string>()
    const out: StoreApp[] = []
    for (const id of data?.recommend ?? []) {
      const a = byId.get(id.toLowerCase())
      if (a && !seen.has(a.id) && !hidden(a)) {
        seen.add(a.id)
        out.push(a)
      }
    }
    return out
  })

  // A thumbnail goes into a CSS url() token, which — unlike an <img src> — is
  // parsed by the CSS tokenizer: quotes, parentheses and whitespace in the value
  // end the token and break the rule. An asset served from this box carries a
  // query string (the store it came from), and one named as a URL is whatever the
  // store wrote, so the value is quoted and the two characters that could still
  // escape those quotes are escaped.
  function cssUrl(src: string | undefined): string | undefined {
    if (!src) return undefined
    return `url("${src.replace(/["\\]/g, '\\$&')}")`
  }
</script>

<div class="backdrop sheet-backdrop" onclick={closeStore} role="presentation">
  <div class="panel sheet" onclick={(e) => e.stopPropagation()} role="presentation">
    <header class="head">
      <h3 class="title">{$t('app_store')}</h3>
      <button class="close" aria-label="Close" onclick={closeStore}>✕</button>
    </header>

    <div class="body">
      <!-- The detail page renders straight away, without waiting for the catalog:
           a deep link can pin an app to a store the user has not added, so the app
           may not be in `data` at all and installed-ness comes from the tiles. -->
      {#if selected}
        <AppDetail
          ref={selected}
          installed={installedIds.has(sanitizeProject(selected.id))}
          catalog={data?.apps ?? []}
          onback={backToCatalog}
        />
      {:else if loading}
        <p class="muted">{$t('loading')}</p>
      {:else if error}
        <p class="error">{error}</p>
      {:else if data}
        {#if browsing && featured.length}
          <section>
            <h4 class="section-title">{$t('featured')}</h4>
            <div class="featured-row">
              {#each featured as app (app.id)}{@render hero(app)}{/each}
            </div>
          </section>
        {/if}

        <div class="toolbar">
          <select bind:value={category} aria-label={$t('category')}>
            <option value="All">{$t('category')}: {$t('all')}</option>
            {#each data?.categories ?? [] as c}<option value={c}>{c}</option>{/each}
          </select>
          <select bind:value={developer} aria-label={$t('developer')}>
            <option value="All">{$t('developer')}: {$t('all')}</option>
            {#each developers as d}<option value={d}>{d}</option>{/each}
          </select>
          {#if stores.length > 1}
            <select bind:value={store} aria-label={$t('store')}>
              <option value="All">{$t('store')}: {$t('all')}</option>
              {#each stores as s (s.url)}
                <option value={s.url} title={s.url}>{storeLabel(s.url)}</option>
              {/each}
            </select>
          {/if}
          <input class="search" placeholder={$t('search_apps')} bind:value={search} />
          <div class="spacer"></div>
          <!-- What the browse leaves out is a setting now, not a toolbar switch;
               this says something is left out and leads there, so a missing app
               is never a mystery. Not during a search: search lists everything. -->
          {#if hiddenCount > 0 && !search.trim()}
            <button class="hidden-link" title={$t('store_show_all_hint')} onclick={() => openSettings('store')}>
              {$t('store_hidden_link', { count: String(hiddenCount) })}
            </button>
          {/if}
          <span class="count-all">{$t('store_apps_count', { count: String((data?.apps ?? []).length) })}</span>
          <!-- Managing sources is box configuration, not browsing: it lives in
               settings, and this is the way there. openSettings navigates, which
               unmounts this panel — so re-opening the store re-fetches the catalog
               and a store added over there shows up without any invalidation here. -->
          <button class="manage" onclick={() => openSettings('store')}>{$t('app_stores_manage')} →</button>
        </div>

        {#each groups as g (g.url)}
          <section>
            <h4 class="section-title" title={g.url}>
              {g.name}
              {#if !browsing}<span class="count">{g.apps.length}</span>{/if}
            </h4>
            <div class="grid">
              {#each g.apps as app (refPath(refOf(app)))}{@render card(app)}{/each}
            </div>
          </section>
        {/each}

        <!-- The end of a search is never a dead end. Technical apps that also
             match are counted, not named, and shown on request; past them, the
             way to more apps is another store. Quiet under results, prominent
             when there are none. -->
        {#if searching}
          <div class="search-end" class:none={groups.length === 0}>
            {#if groups.length === 0}
              <p class="none-title">{$t('store_search_none', { q: search.trim() })}</p>
            {/if}
            {#if technicalMatches > 0}
              <p>
                {$t(technicalMatches === 1 ? 'store_search_technical_one' : 'store_search_technical_other', {
                  n: String(technicalMatches),
                })}
                <button class="link" onclick={() => (revealTechnical = true)}>{$t('store_search_technical_show')}</button>
              </p>
            {/if}
            <p>
              {$t('store_search_more')}
              <button class="link" onclick={() => openSettings('store')}>{$t('store_search_add_store')} →</button>
            </p>
          </div>
        {/if}
      {/if}
    </div>
  </div>
</div>

{#snippet hero(app: StoreApp)}
  <div class="hero" onclick={() => openStoreApp(refOf(app))} role="presentation">
    <div class="thumb" style:background-image={cssUrl(app.thumbnail)}></div>
    <div class="hero-body">
      <img class="plate" src={app.icon} alt="" loading="lazy" />
      <div class="hero-meta">
        <span class="name one-line">{$loc(app.title, app.name)}</span>
        <span class="tag one-line">{$loc(app.tagline)}</span>
      </div>
      <InstallButton ref={refOf(app)} installed={isInstalled(app)} compat={app.compat} name={$loc(app.title, app.name)} needs={app} />
    </div>
  </div>
{/snippet}

{#snippet card(app: StoreApp)}
  <div
    class="app-item"
    class:unsupported={unsupported(app)}
    onclick={() => openStoreApp(refOf(app))}
    role="presentation"
  >
    <div class="row1">
      <img class="plate" src={app.icon} alt="" loading="lazy" />
      <div class="meta">
        <span class="name one-line">{$loc(app.title, app.name)}</span>
        <span class="tag two-line">{$loc(app.tagline)}</span>
      </div>
    </div>
    <div class="row2">
      <span class="cat">{app.category}</span>
      {#if app.cost === 'paid' || app.cost === 'freemium' || app.accounts?.length || app.audience === 'technical'}
        <span class="badges">
          {#if app.cost === 'paid' || app.cost === 'freemium'}
            <span class="badge" class:paid={app.cost === 'paid'}>{$t(`cost_${app.cost}`)}</span>
          {/if}
          {#each app.accounts ?? [] as acc (acc.provider)}
            <span class="badge" title={$t('needs_account', { provider: acc.provider })}>{acc.provider}</span>
          {/each}
          {#if app.audience === 'technical'}
            <span class="badge">{$t('technical_app')}</span>
          {/if}
        </span>
      {/if}
    </div>
    {#if compatSummary(app.compat, $t)}
      <p class="req" class:short={isHidden(app.compat) || (app.compat?.below_min?.length ?? 0) > 0}>
        {compatSummary(app.compat, $t)}
      </p>
    {/if}
    <!-- Install pill sits on its own row below the app; while installing it
         shows a compact progress pill (the two-bar detail lives on the tile). -->
    <div class="installbar">
      <InstallButton ref={refOf(app)} installed={isInstalled(app)} compat={app.compat} name={$loc(app.title, app.name)} needs={app} />
    </div>
  </div>
{/snippet}

<style>
  .backdrop {
    position: fixed;
    inset: 0;
    z-index: 90;
    background: var(--scrim);
    display: grid;
    place-items: center;
  }
  /* White CasaOS store modal. */
  .panel {
    width: min(95vw, 81rem);
    height: min(94vh, 900px);
    background: #fff;
    border-radius: var(--r-xl);
    color: var(--grey-800);
    display: flex;
    flex-direction: column;
    overflow: hidden;
  }
  .head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    background: hsla(208, 16%, 94%, 1);
    padding: 1rem 1.25rem 0.9rem 1.5rem;
    border-bottom: 1px solid hsla(208, 16%, 94%, 1);
  }
  .head .title {
    margin: 0;
    font-size: 1rem;
    font-weight: 600;
    color: #29343d;
  }
  .close {
    width: 1.6rem;
    height: 1.6rem;
    border: none;
    border-radius: var(--r-pill);
    background: transparent;
    color: #4a5560;
    font-size: 0.9rem;
    cursor: pointer;
  }
  .close:hover {
    background: rgba(0, 0, 0, 0.06);
  }
  .body {
    flex: 1;
    min-height: 0;
    min-width: 0;
    overflow-y: auto;
    /* The panel scrolls one way only. Every element is sized to fit (see the
       phone rules below); this is the backstop, so store data we did not foresee
       (a long unbroken name, say) is clipped rather than making the panel scroll
       sideways on a phone. */
    overflow-x: hidden;
    overscroll-behavior: contain;
    padding: 1rem 1.5rem 2rem;
  }

  .toolbar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.6rem;
    margin: 0.25rem 0 1.5rem;
    position: sticky;
    top: -1rem;
    background: #fff;
    padding: 0.75rem 0;
    z-index: 5;
  }
  .spacer {
    flex: 1;
  }
  .count-all {
    font-size: 0.8rem;
    color: #8b98a5;
    white-space: nowrap;
  }
  .manage {
    border: none;
    background: none;
    padding: 0;
    font-size: 0.8rem;
    color: var(--primary);
    white-space: nowrap;
    cursor: pointer;
  }
  .manage:hover {
    text-decoration: underline;
  }
  select,
  .search {
    height: 2rem;
    border: 1px solid #cfcfcf;
    border-radius: var(--r-sm);
    background: #fff;
    color: var(--grey-800);
    font-size: 0.875rem;
    padding: 0 0.55rem;
  }
  .search {
    width: 12.5rem;
    max-width: 30vw;
  }
  .section-title {
    font-size: 1rem;
    font-weight: 400;
    margin: 0 0 0.9rem;
    color: #29343d;
  }
  .section-title .count {
    margin-left: 0.5rem;
    font-size: 0.8rem;
    color: #8b98a5;
  }
  section {
    margin-bottom: 1.75rem;
  }

  /* Icon plate — CasaOS .icon-shadow */
  .plate {
    width: 64px;
    height: 64px;
    flex: none;
    object-fit: cover;
    border-radius: var(--radius-icon);
    background: linear-gradient(180deg, #f7fafc 0%, #f0f2f5 100%);
    box-shadow: 1px 2px 4px rgba(0, 0, 0, 0.2);
  }

  /* Featured hero carousel */
  .featured-row {
    display: flex;
    gap: 1.5rem;
    overflow-x: auto;
    padding-bottom: 0.5rem;
    scroll-snap-type: x mandatory;
  }
  .hero {
    flex: 0 0 calc(33.333% - 1rem);
    /* 300px, but never wider than a phone's panel: a hero wider than the row
       pushes the snap point off-screen and the carousel never lines up. */
    min-width: min(300px, 85%);
    scroll-snap-align: start;
    cursor: pointer;
  }
  .thumb {
    aspect-ratio: 16 / 9;
    border-radius: var(--r-md);
    background-size: cover;
    background-position: center;
    background-color: #e9edf1;
    background-image: linear-gradient(135deg, hsla(216, 90%, 54%, 0.25), rgba(0, 0, 0, 0.06));
  }
  .hero-body {
    display: flex;
    align-items: center;
    gap: 0.75rem;
    padding-top: 1rem;
  }
  .hero-meta {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
  }

  /* App card grid */
  .grid {
    display: grid;
    grid-template-columns: repeat(4, minmax(0, 1fr));
    gap: 0.75rem 1.25rem;
  }
  @media (max-width: 1366px) {
    .grid {
      grid-template-columns: repeat(3, minmax(0, 1fr));
    }
  }
  @media (max-width: 1024px) {
    .grid {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
    .hero {
      flex-basis: calc(50% - 0.75rem);
    }
  }
  @media (max-width: 560px) {
    .grid {
      grid-template-columns: 1fr;
    }
    .hero {
      flex-basis: 85%;
    }
  }
  /* Phone: the store takes the whole screen instead of floating as a modal, and
     the toolbar stacks — search on its own full-width row, the filters sharing
     the next one, the count and the settings link below them. */
  @media (max-width: 640px) {
    .backdrop {
      place-items: stretch;
    }
    .panel {
      width: 100vw;
      height: 100vh;
      height: 100dvh;
      border-radius: 0;
    }
    .head {
      padding: 0.75rem 1rem;
    }
    .close {
      width: 2.25rem;
      height: 2.25rem;
      font-size: 1rem;
    }
    .body {
      padding: 0.75rem 1rem 1.5rem;
    }
    .toolbar {
      top: -0.75rem;
      gap: 0.5rem;
      margin-bottom: 1rem;
    }
    .search {
      order: -1;
      flex: 1 1 100%;
      width: auto;
      max-width: none;
      height: 2.5rem;
      font-size: 1rem; /* under 16px, iOS Safari zooms the page on focus */
    }
    select {
      flex: 1 1 calc(50% - 0.25rem);
      min-width: 0;
      height: 2.5rem;
      font-size: 1rem;
    }
    .spacer {
      display: none;
    }
    .count-all {
      margin-right: auto;
    }
    .featured-row {
      gap: 1rem;
    }
  }
  .app-item {
    border-radius: var(--r-md);
    padding: 0.6rem;
    cursor: pointer;
    transition: background 0.2s;
  }
  .app-item:hover {
    background: hsl(0, 0%, 97%);
  }
  .row1 {
    display: flex;
    gap: 1rem;
    align-items: flex-start;
  }
  .meta {
    min-width: 0;
    flex: 1;
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
  }
  /* An app this box cannot run, listed because "show all" is on or it was searched
     for: still clickable — its page says why — but plainly not one of the offers. */
  .app-item.unsupported .row1,
  .app-item.unsupported .row2 {
    opacity: 0.45;
    filter: grayscale(0.8);
  }
  .req {
    margin: 0.35rem 0 0 calc(64px + 1rem);
    font-size: 0.72rem;
    line-height: 1rem;
    color: var(--text-subtle);
  }
  .req.short {
    color: hsl(38, 62%, 32%);
  }
  .hidden-link {
    border: none;
    background: none;
    padding: 0;
    font-size: 0.8rem;
    color: var(--text-subtle);
    cursor: pointer;
    white-space: nowrap;
  }
  .hidden-link:hover {
    text-decoration: underline;
  }
  .search-end {
    margin: 0.5rem 0 1rem;
    padding-top: 1rem;
    border-top: 1px solid hsl(0, 0%, 92%);
    font-size: 0.85rem;
    color: var(--text-subtle);
  }
  .search-end p {
    margin: 0 0 0.4rem;
  }
  /* Nothing matched: the footer is the whole answer, so it is centred and
     larger, with no rule above results that are not there. */
  .search-end.none {
    border-top: none;
    padding-top: 3rem;
    text-align: center;
    font-size: 0.95rem;
  }
  .search-end .none-title {
    margin-bottom: 0.9rem;
    font-size: 1.05rem;
    color: #29343d;
  }
  .search-end .link {
    border: none;
    background: none;
    padding: 0;
    font: inherit;
    color: var(--primary);
    cursor: pointer;
  }
  .search-end .link:hover {
    text-decoration: underline;
  }
  /* Category left, badges right. Both may shrink: a badge is store data of any
     length, and an unshrinkable one spills over the next card. */
  .row2 {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    min-width: 0;
    min-height: 1.1rem; /* a badge's height, so cards with and without badges align */
    margin: 0.4rem 0 0 calc(64px + 1rem);
  }
  .installbar {
    display: flex;
    justify-content: flex-end;
    margin-top: 0.55rem;
  }
  .name {
    font-size: 1rem;
    font-weight: 600;
    color: #29343d;
  }
  .tag {
    font-size: 0.75rem;
    color: hsl(0, 0%, 45%);
    line-height: 1.05rem;
  }
  .two-line {
    display: -webkit-box;
    -webkit-line-clamp: 2;
    line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow: hidden;
  }
  .hero .name {
    font-weight: 600;
  }
  .hero .tag {
    color: hsl(0, 0%, 45%);
  }
  .cat {
    flex: 0 1 auto;
    min-width: 2rem;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-size: 0.75rem;
    color: hsl(0, 0%, 71%);
  }
  .badges {
    flex: 0 1 auto;
    min-width: 0;
    display: flex;
    flex-wrap: wrap;
    justify-content: flex-end;
    gap: 0.25rem;
  }
  .badge {
    font-size: 0.68rem;
    line-height: 1.1rem;
    padding: 0 0.45rem;
    border-radius: 9999px;
    background: var(--surface-2, hsl(0, 0%, 94%));
    color: var(--text-subtle);
    white-space: nowrap;
    max-width: 100%;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .badge.paid {
    background: hsl(38, 92%, 90%);
    color: hsl(30, 80%, 30%);
  }
  .muted {
    color: var(--text-subtle);
  }
  .error {
    color: var(--red);
  }
</style>
