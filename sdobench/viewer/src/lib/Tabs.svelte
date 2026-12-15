<script lang="ts">
  import { href, link, router } from './router.svelte';

  const runs = $derived(['runs', 'experiment', 'run', 'compare', 'faultruns'].includes(router.route.view));
</script>

<nav class="tabs" aria-label="Sections">
  <span class="brand">SDOBench</span>
  <a href={href.index()} onclick={link} class:on={!runs} aria-current={!runs ? 'page' : undefined}>Catalog</a>
  <a href={href.runs()} onclick={link} class:on={runs} aria-current={runs ? 'page' : undefined}>Runs</a>
</nav>

<style>
  .tabs {
    height: var(--tabs-h);
    box-sizing: border-box;
    display: flex;
    align-items: stretch;
    gap: 4px;
    padding: 0 16px;
    border-bottom: 1px solid var(--line);
    background: var(--surface);
    font-size: 13.5px;
  }
  .brand {
    font-weight: 700;
    align-self: center;
    margin-right: 14px;
  }
  a {
    display: flex;
    align-items: center;
    padding: 0 12px;
    color: var(--muted);
    text-decoration: none;
    border-bottom: 2px solid transparent;
  }
  a:hover {
    color: var(--text);
  }
  a.on {
    color: var(--text);
    border-bottom-color: var(--accent);
    font-weight: 600;
  }
</style>
