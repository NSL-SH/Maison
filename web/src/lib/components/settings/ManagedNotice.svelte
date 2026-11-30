<script lang="ts">
  // The banner over a setting the deployment manages (`maison settings set <name>
  // --owner <owner>`). The controls under it are disabled and greyed (`.managed` in
  // app.css); this says why, so a locked card does not read as a broken one.
  import { t } from '../../i18n'

  let { owner }: { owner: string } = $props()
</script>

<p class="managed-notice" role="note">
  <svg viewBox="0 0 24 24" width="16" height="16" aria-hidden="true">
    <rect x="5" y="11" width="14" height="10" rx="2" fill="none" stroke="currentColor" stroke-width="2" />
    <path d="M8 11V7a4 4 0 0 1 8 0v4" fill="none" stroke="currentColor" stroke-width="2" />
  </svg>
  <span>{$t('settings_managed_by', { owner })}</span>
</p>

<style>
  .managed-notice {
    display: flex;
    align-items: flex-start;
    gap: 0.5rem;
    margin: 0;
    padding: 0.6rem 0.8rem;
    border: 1px solid var(--border);
    border-radius: var(--r-sm);
    background: var(--surface-2);
    color: var(--text);
    font-size: 0.85rem;
    line-height: 1.45;
  }
  svg {
    flex: none;
    margin-top: 0.1rem;
    color: var(--text-muted);
  }
</style>
