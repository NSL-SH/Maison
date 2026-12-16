<script lang="ts">
  import { t } from '../i18n'
  import { generateSecret } from '../stores/backupengine'

  // A new password the way a password manager offers one: show / generate / copy
  // icons inside the field. A typed password gets a second entry to catch typos;
  // a generated one needs none, since the owner copies it rather than retyping it.
  //
  // `valid` is an output: long enough, and (when typed) entered twice the same.
  let {
    value = $bindable(''),
    valid = $bindable(false),
    min,
    placeholder,
    disabled = false,
  }: { value?: string; valid?: boolean; min: number; placeholder: string; disabled?: boolean } = $props()

  let again = $state('')
  let shown = $state(false)
  let copied = $state(false)
  let generated = $state('')

  const trimmed = $derived(value.trim())
  const fromGenerator = $derived(trimmed !== '' && trimmed === generated)
  const tooShort = $derived(trimmed.length > 0 && trimmed.length < min)
  const mismatch = $derived(!fromGenerator && again.length > 0 && again.trim() !== trimmed)

  $effect(() => {
    valid = trimmed.length >= min && (fromGenerator || again.trim() === trimmed)
  })

  function generate() {
    value = generateSecret()
    generated = value
    again = ''
    shown = true
    copied = false
  }

  async function copy() {
    try {
      await navigator.clipboard.writeText(trimmed)
      copied = true
    } catch {
      copied = false
    }
  }
</script>

<div class="pw">
  <div class="entry">
    <input
      type={shown ? 'text' : 'password'}
      autocomplete="new-password"
      autocapitalize="off"
      spellcheck="false"
      {placeholder}
      aria-label={placeholder}
      bind:value
      oninput={() => (copied = false)}
      {disabled}
    />
    <div class="icons">
      <button type="button" class="icon" onclick={() => (shown = !shown)} aria-pressed={shown} title={shown ? $t('password_hide') : $t('password_show')} aria-label={shown ? $t('password_hide') : $t('password_show')} {disabled}>
        {#if shown}
          <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M3 3l18 18M10.6 10.6a2 2 0 0 0 2.8 2.8M9.9 5.1A10.6 10.6 0 0 1 12 5c5 0 9 4.5 10 7a12.6 12.6 0 0 1-3.2 4.3M6.6 6.6A12.4 12.4 0 0 0 2 12c1 2.5 5 7 10 7a10 10 0 0 0 5.4-1.6" /></svg>
        {:else}
          <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M2 12c1-2.5 5-7 10-7s9 4.5 10 7c-1 2.5-5 7-10 7S3 14.5 2 12z" /><circle cx="12" cy="12" r="3" /></svg>
        {/if}
      </button>
      <button type="button" class="icon" onclick={generate} title={$t('password_generate')} aria-label={$t('password_generate')} {disabled}>
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M20 11a8 8 0 0 0-14.6-4.5M4 4v4h4M4 13a8 8 0 0 0 14.6 4.5M20 20v-4h-4" /></svg>
      </button>
      {#if trimmed}
        <button type="button" class="icon" onclick={copy} title={copied ? $t('copied') : $t('copy')} aria-label={copied ? $t('copied') : $t('copy')} {disabled}>
          {#if copied}
            <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M5 12l5 5L20 7" /></svg>
          {:else}
            <svg viewBox="0 0 24 24" aria-hidden="true"><rect x="9" y="9" width="11" height="11" rx="2" /><path d="M5 15V5a2 2 0 0 1 2-2h8" /></svg>
          {/if}
        </button>
      {/if}
    </div>
  </div>
  <p class="hint">{$t('password_generator_hint')}</p>
  {#if tooShort}<p class="err">{$t('backup_secret_too_short')}</p>{/if}

  {#if !fromGenerator}
    <input
      type={shown ? 'text' : 'password'}
      autocomplete="new-password"
      autocapitalize="off"
      spellcheck="false"
      placeholder={$t('backup_secret_repeat_placeholder')}
      aria-label={$t('backup_secret_repeat_placeholder')}
      bind:value={again}
      {disabled}
    />
    {#if mismatch}<p class="err">{$t('backup_secret_mismatch')}</p>{/if}
  {/if}
</div>

<style>
  .pw {
    display: flex;
    flex-direction: column;
    gap: 0.4rem;
  }
  .entry {
    position: relative;
  }
  input {
    width: 100%;
    box-sizing: border-box;
    padding: 0.6rem 0.7rem;
    border: 1px solid var(--border-strong);
    border-radius: var(--r-sm);
    font-size: 0.95rem;
    background: var(--surface);
    color: var(--text);
  }
  .entry input {
    padding-right: 6.6rem;
    text-overflow: ellipsis;
  }
  /* A password reads best in monospace (no l/1 or O/0 doubt); the placeholder is prose. */
  .entry input:not(:placeholder-shown) {
    font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  }
  .icons {
    position: absolute;
    right: 0.3rem;
    top: 50%;
    transform: translateY(-50%);
    display: flex;
    gap: 0.1rem;
  }
  .icon {
    width: 2rem;
    height: 2rem;
    padding: 0.35rem;
    border: 0;
    border-radius: var(--r-xs);
    background: transparent;
    color: var(--text-muted);
    cursor: pointer;
  }
  .icon:hover:not(:disabled) {
    background: var(--surface-sunken);
    color: var(--text);
  }
  .icon svg {
    width: 100%;
    height: 100%;
    fill: none;
    stroke: currentColor;
    stroke-width: 2;
    stroke-linecap: round;
    stroke-linejoin: round;
  }
  .hint {
    margin: 0;
    font-size: 0.8rem;
    color: var(--text-subtle);
  }
  .err {
    margin: 0;
    font-size: 0.8rem;
    color: var(--red);
  }
</style>
