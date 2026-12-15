<script lang="ts">
  import { fetchApps, onChange, readInlined } from './lib/api';
  import { router } from './lib/router.svelte';
  import CatalogPage from './pages/CatalogPage.svelte';
  import Index from './pages/Index.svelte';
  import Tabs from './lib/Tabs.svelte';
  import RunsStatus from './runs/RunsStatus.svelte';
  import ExperimentPage from './runs/ExperimentPage.svelte';
  import RunPage from './runs/RunPage.svelte';
  import ComparePage from './runs/ComparePage.svelte';
  import FaultRunsPage from './runs/FaultRunsPage.svelte';
  import './runs/runs.css';

  // Routes (lib/router.svelte.ts) pick a page. A page written into the HTML
  // by `catalog export --html` shows that one bundle and needs no server.
  function inline() {
    try {
      return { inlined: readInlined(), inlineError: '' };
    } catch (e) {
      return { inlined: null, inlineError: String(e) };
    }
  }
  const { inlined, inlineError } = inline();
  // An exported single-app page has no tab bar.
  if (inlined || inlineError) document.documentElement.style.setProperty('--tabs-h', '0px');

  // With the server's --watch, a file change bumps tick and pages ask again.
  let tick = $state(0);
  $effect(() => {
    if (inlined) return;
    let stop = () => {};
    fetchApps().then((l) => {
      if (l.watch) stop = onChange(() => tick++);
    }, () => {});
    return () => stop();
  });
</script>

{#if inlineError}
  <main style="max-width: 560px; margin: 15vh auto; padding: 0 16px"><p style="color: var(--cause-text)">{inlineError}</p></main>
{:else if inlined}
  <CatalogPage app={inlined.app} {inlined} />
{:else}
  <Tabs />
  {#if router.route.view === 'index'}
    <Index {tick} />
  {:else if router.route.view === 'catalog'}
    {#key router.route.app}
      <CatalogPage app={router.route.app} {tick} />
    {/key}
  {:else if router.route.view === 'runs'}
    <RunsStatus />
  {:else if router.route.view === 'experiment'}
    {#key router.route.exp}
      <ExperimentPage exp={router.route.exp} />
    {/key}
  {:else if router.route.view === 'run'}
    {#key router.route.exp + '/' + router.route.run}
      <RunPage exp={router.route.exp} run={router.route.run} />
    {/key}
  {:else if router.route.view === 'compare'}
    <ComparePage />
  {:else if router.route.view === 'faultruns'}
    {#key router.route}
      <FaultRunsPage />
    {/key}
  {:else}
    <main style="max-width: 560px; margin: 15vh auto; padding: 0 16px">
      <h1>Not found</h1>
      <p>No view at <code>{router.route.path}</code>. <a href="/">All apps</a></p>
    </main>
  {/if}
{/if}
