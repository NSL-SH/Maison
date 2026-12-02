<script lang="ts">
  /**
   * A small "i" that explains something in place. A button, not a hover title: a
   * title never opens on a phone, and it cannot hold paragraphs or a link. Click (or
   * tap) opens it, click again, Escape or a click elsewhere closes it.
   *
   * `text` is plain sentences; a blank line starts a paragraph. `href` adds one link
   * under it (`linkText`), opened in a new tab.
   */
  let { text, label = 'More information', href = '', linkText = '' }: {
    text: string
    label?: string
    href?: string
    linkText?: string
  } = $props()

  let open = $state(false)
  let root: HTMLSpanElement | undefined = $state()
  const paragraphs = $derived(text.split(/\n\s*\n/).map((p) => p.trim()).filter(Boolean))

  function outside(e: MouseEvent) {
    if (open && root && !root.contains(e.target as Node)) open = false
  }
  function key(e: KeyboardEvent) {
    if (open && e.key === 'Escape') open = false
  }
</script>

<svelte:window onclick={outside} onkeydown={key} />

<span class="tip" bind:this={root}>
  <button type="button" class="i" aria-label={label} aria-expanded={open} onclick={() => (open = !open)}>i</button>
  {#if open}
    <span class="bubble" role="note">
      {#each paragraphs as p}<span class="p">{p}</span>{/each}
      {#if href}
        <a class="p" {href} target="_blank" rel="noopener noreferrer">{linkText || href}</a>
      {/if}
    </span>
  {/if}
</span>

<style>
  .tip {
    position: relative;
    display: inline-block;
    vertical-align: middle;
    margin-left: 0.35rem;
  }
  .i {
    width: 1.1rem;
    height: 1.1rem;
    padding: 0;
    border-radius: 50%;
    border: 1px solid var(--border);
    background: var(--surface);
    color: var(--text-muted);
    font: italic 600 0.72rem/1 Georgia, serif;
    cursor: pointer;
  }
  .i:hover,
  .i[aria-expanded='true'] {
    color: var(--text);
    border-color: var(--text-muted);
  }
  .bubble {
    position: absolute;
    z-index: 20;
    top: 1.5rem;
    left: -0.5rem;
    width: min(22rem, 80vw);
    padding: 0.75rem 0.9rem;
    border: 1px solid var(--border);
    border-radius: 8px;
    background: var(--surface);
    color: var(--text);
    box-shadow: 0 6px 24px rgb(0 0 0 / 0.25);
    font-size: 0.82rem;
    font-weight: 400;
    font-style: normal;
    line-height: 1.5;
    text-align: left;
    white-space: normal;
  }
  .p {
    display: block;
  }
  .p + .p {
    margin-top: 0.5rem;
  }
</style>
