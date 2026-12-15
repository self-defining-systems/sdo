<script lang="ts">
  import { fetchApps } from '../lib/api';
  import type { AppInfo } from '../lib/bundle';
  import { href, link } from '../lib/router.svelte';

  let { tick }: { tick: number } = $props();
  let apps: AppInfo[] | null = $state(null);
  let error = $state('');

  $effect(() => {
    void tick;
    fetchApps().then(
      (l) => ((apps = l.apps), (error = '')),
      (e) => (error = String(e.message ?? e)),
    );
  });

  const when = (iso: string) => new Date(iso).toLocaleDateString(undefined, { dateStyle: 'medium' });
</script>

<main class="index">
  <h1>SDOBench catalog</h1>
  <p class="sub">The apps in this checkout. Each page is computed from the templates, packs and journeys on disk.</p>
  {#if error}
    <p class="err">{error}</p>
  {:else if !apps}
    <p class="sub">Loading…</p>
  {:else}
    <ul class="apps">
      {#each apps as a (a.name)}
        <li>
          <a href={href.catalog(a.name)} onclick={link}>
            <span class="name">{a.name}</span>
            {#if a.error}
              <span class="warn">{a.error}</span>
            {:else}
              <span class="meta">
                {#if a.snapshot}
                  <span class="tag ok">Graph</span> {a.targets} targets, mapped {when(a.discovered_at ?? '')}
                {:else}
                  <span class="tag">No graph</span> No saved component map yet
                {/if}
              </span>
              <span class="meta">{a.journeys} journeys · {a.specific} app-specific entries</span>
            {/if}
          </a>
        </li>
      {/each}
    </ul>
  {/if}
</main>

<style>
  .index {
    max-width: 720px;
    margin: 8vh auto;
    padding: 0 16px;
  }
  h1 {
    font-size: 22px;
    margin: 0 0 4px;
  }
  .sub,
  .meta {
    color: var(--muted);
    font-size: 13px;
  }
  .err,
  .warn {
    color: var(--cause-text);
  }
  .apps {
    list-style: none;
    padding: 0;
    margin: 20px 0;
    display: grid;
    gap: 10px;
  }
  .apps a {
    display: grid;
    gap: 2px;
    padding: 12px 14px;
    border: 1px solid var(--line);
    border-radius: 10px;
    background: var(--surface);
    color: inherit;
    text-decoration: none;
  }
  .apps a:hover,
  .apps a:focus-visible {
    border-color: var(--accent);
  }
  .name {
    font-weight: 600;
    font-size: 15px;
  }
  .tag {
    font-size: 11px;
    padding: 1px 6px;
    border-radius: 999px;
    background: var(--chip);
    margin-right: 4px;
  }
  .tag.ok {
    background: var(--accent-soft);
    color: var(--accent);
  }
</style>
