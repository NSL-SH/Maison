<script lang="ts">
  // One app's SSO tab, read-only: the OpenID Connect client Maison provisions for an
  // app that declares x-compose-app `oidc` (internal/oidcprov). In mode dcr Maison
  // registered it; in mode manual these are the URIs the operator registers at the
  // provider, before typing the client id and secret into the Env section.
  import { appOIDC, type AppOIDC } from '../stores/apps'
  import { t } from '../i18n'

  let { id, name }: { id: string; name: string } = $props()

  let info = $state<AppOIDC | null>(null)
  let error = $state('')

  $effect(() => {
    info = null
    error = ''
    appOIDC(id)
      .then((r) => (info = r))
      .catch((e) => (error = e instanceof Error ? e.message : String(e)))
  })
</script>

{#if error}
  <p class="error">{error}</p>
{:else if !info}
  <p class="hint">{$t('loading')}</p>
{:else if info.sso_off}
  <p class="hint">{$t('sso_app_off_tab', { name })}</p>
{:else if info.mode !== 'dcr' && info.mode !== 'manual'}
  <p class="hint">{$t('sso_off', { name })}</p>
{:else}
  <p class="hint">{$t(info.mode === 'dcr' ? 'sso_intro_dcr' : 'sso_intro_manual', { name })}</p>
  <dl>
    <dt>{$t('sso_issuer')}</dt>
    <dd><code>{info.issuer}</code></dd>
    <dt>{$t('sso_client_id')}</dt>
    <dd>{#if info.client_id}<code>{info.client_id}</code>{:else}<span class="muted">{$t('sso_client_id_unset')}</span>{/if}</dd>
    {#if info.problem}
      <dt>{$t('sso_redirect_uris')}</dt>
      <dd class="error">{info.problem}</dd>
    {:else}
      <dt>{$t('sso_redirect_uris')}</dt>
      <dd>
        <ul>{#each info.redirect_uris ?? [] as u (u)}<li><code>{u}</code></li>{/each}</ul>
      </dd>
      {#if info.post_logout_redirect_uris?.length}
        <dt>{$t('sso_post_logout')}</dt>
        <dd>
          <ul>{#each info.post_logout_redirect_uris as u (u)}<li><code>{u}</code></li>{/each}</ul>
        </dd>
      {/if}
      {#if info.backchannel_logout_uri}
        <dt>{$t('sso_backchannel')}</dt>
        <dd><code>{info.backchannel_logout_uri}</code></dd>
      {/if}
    {/if}
  </dl>
{/if}

<style>
  .hint {
    margin: 0 0 0.9rem;
    font-size: 0.85rem;
    color: var(--text-muted);
    line-height: 1.5;
  }
  dl {
    margin: 0;
    border: 1px solid var(--border);
    border-radius: 10px;
    padding: 0.75rem 0.9rem;
  }
  dt {
    font-size: 0.8rem;
    font-weight: 600;
    margin-top: 0.6rem;
  }
  dt:first-child {
    margin-top: 0;
  }
  dd {
    margin: 0.2rem 0 0;
    font-size: 0.85rem;
    overflow-wrap: anywhere;
  }
  ul {
    margin: 0;
    padding-left: 1.1rem;
  }
  .muted {
    color: var(--text-muted);
  }
  .error {
    color: var(--red);
    font-size: 0.85rem;
  }
</style>
