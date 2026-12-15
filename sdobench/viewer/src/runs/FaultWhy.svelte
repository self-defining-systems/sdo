<script lang="ts">
  import type { Bundle } from '../lib/bundle';
  import { fetchCatalog } from '../lib/api';
  import { toHash } from '../lib/hash';
  import { familyLabel } from '../lib/labels';
  import { href, link } from '../lib/router.svelte';

  // The catalog entry of the run's fault: a link to it and its "Why this happens".
  // Quiet when the app has no catalog in this checkout or the fault is not in it.
  let { app, fault }: { app: string; fault: string } = $props();
  let bundle = $state<Bundle | null>(null);
  $effect(() => {
    fetchCatalog(app).then(
      (b) => (bundle = b),
      () => (bundle = null),
    );
  });
  const f = $derived(bundle?.faults.find((x) => x.id === fault));
  const t = $derived(f ? undefined : bundle?.templates.find((x) => x.name === fault.split('@')[0]));
  const entry = $derived(f ?? t);
  const to = $derived(href.catalog(app) + toHash(f ? { kind: 'fault', id: fault } : t ? { kind: 'template', id: t.name } : null));
</script>

{#if app}
  <section class="r-card why">
    <div class="r-row">
      <b>Catalog entry</b>
      <a href={to} onclick={link}>{f ? f.template : (t?.name ?? app)} in the {app} catalog</a>
    </div>
    {#if entry}
      <h3>Why this happens</h3>
      <p>{entry.why}</p>
      <p class="r-sub">{familyLabel(entry.family)}</p>
    {/if}
  </section>
{/if}

<style>
  .why {
    margin: 10px 0;
    border-left: 3px solid var(--accent);
    background: var(--accent-soft);
    font-size: 13px;
  }
  h3 {
    margin: 8px 0 2px;
    font-size: 12px;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: var(--muted);
  }
  p {
    margin: 2px 0;
  }
  a {
    color: var(--accent);
  }
</style>
