<script lang="ts">
  import { untrack } from 'svelte';
  import Catalog from '../lib/Catalog.svelte';
  import Details from '../lib/Details.svelte';
  import Graph from '../lib/Graph.svelte';
  import type { Bundle } from '../lib/bundle';
  import type { FaultRuns } from '../lib/runs';
  import { fetchFaultRuns } from '../runs/api';
  import { fetchCatalog } from '../lib/api';
  import { fromHash, toHash } from '../lib/hash';
  import { highlight, Index, type Selection } from '../lib/highlight';
  import { href, link } from '../lib/router.svelte';

  // app is the API name; inlined is a bundle written into the page (catalog
  // export --html), which needs no server.
  let { app, inlined = null, tick = 0 }: { app: string; inlined?: Bundle | null; tick?: number } = $props();

  let bundle: Bundle | null = $state(untrack(() => inlined));
  let error = $state('');
  let runs: FaultRuns | null = $state(null); // bench runs per fault; stays null with no bench data
  let sel: Selection = $state(fromHash(location.hash));
  let services: 'external' | 'all' | 'none' = $state('external');
  let layered = $state(true);
  let component = $state(''); // the catalog's component filter; a click on the graph sets it

  $effect(() => {
    if (inlined) return;
    void tick; // a watched file changed: ask again
    const name = app;
    fetchCatalog(name).then(
      (b) => {
        if (name === app) (bundle = b), (error = '');
      },
      (e) => (error = String(e.message ?? e)),
    );
  });

  // Runs of this app's faults, for the details panel's link to the Runs tab. Optional: with no
  // bench root (or an exported page) there is no link.
  $effect(() => {
    if (inlined) return;
    void tick;
    const name = app;
    fetchFaultRuns(name).then(
      (r) => {
        if (name === app) runs = r;
      },
      () => {
        if (name === app) runs = null;
      },
    );
  });

  // The selection lives in the URL hash: linkable, and it survives a reload.
  $effect(() => {
    const h = toHash(sel);
    if (h !== location.hash) history.replaceState(null, '', location.pathname + location.search + h);
  });
  $effect(() => {
    const onhash = () => {
      const s = fromHash(location.hash);
      if (toHash(s) !== toHash(sel)) sel = s;
    };
    window.addEventListener('hashchange', onhash);
    return () => window.removeEventListener('hashchange', onhash);
  });

  const ix = $derived(bundle ? new Index(bundle) : null);
  const hl = $derived(ix ? highlight(ix, sel) : { nodes: new Map(), edges: new Map(), badges: new Map(), active: false });
  function onpick(id: string | null) {
    sel = id ? { kind: 'node', id } : null;
    component = id ?? '';
  }
</script>

{#if error}
  <main class="empty">
    {#if !inlined}<a class="back" href={href.index()} onclick={link}>← All apps</a>{/if}
    <h1>{app}</h1>
    <p class="err">{error}</p>
  </main>
{:else if !bundle || !ix}
  <main class="empty"><p class="sub">Loading {app}…</p></main>
{:else}
  <div class="shell">
    <header>
      {#if !inlined}<a class="back" href={href.index()} onclick={link}>← Apps</a>{/if}
      <h1>{bundle.app}</h1>
      <span class="sub">Fault catalog · {bundle.faults.length} faults · {bundle.graph.nodes.length} components</span>
      <span class="spacer"></span>
      {#if bundle.source.snapshot}
        <label class="sub">Services
          <select bind:value={services}>
            <option value="external">Entry only</option>
            <option value="all">All</option>
            <option value="none">None</option>
          </select>
        </label>
        <label class="sub">Layout
          <select bind:value={layered}>
            <option value={true}>Layered</option>
            <option value={false}>Force</option>
          </select>
        </label>
      {/if}
      {#if sel}<button class="clear" onclick={() => (sel = null)}>Clear selection</button>{/if}
    </header>
    <aside class="side"><Catalog {bundle} {sel} onselect={(s) => (sel = s)} bind:component /></aside>
    <section class="center">
      {#if bundle.source.snapshot}
        <Graph graph={bundle.graph} {hl} {services} {layered} {onpick} />
      {:else}
        <div class="nograph">
          <b>No component graph for {bundle.app} yet</b>
          <span>Templates and composites are listed; nothing is bound to targets. Save a component map from a live copy:</span>
          <code>sdobench targets --pack &lt;pack dir&gt; --namespace &lt;ns&gt; --traffic --save</code>
        </div>
      {/if}
    </section>
    <aside class="text"><Details {ix} {sel} {runs} onselect={(s) => (sel = s)} /></aside>
  </div>
{/if}

<style>
  .shell {
    display: grid;
    grid-template-columns: minmax(260px, 340px) 1fr minmax(300px, 400px);
    grid-template-rows: auto 1fr;
    grid-template-areas: 'head head head' 'side center text';
    height: calc(100vh - var(--tabs-h));
  }
  header {
    grid-area: head;
    display: flex;
    align-items: center;
    gap: 12px;
    padding: 10px 16px;
    border-bottom: 1px solid var(--line);
    flex-wrap: wrap;
  }
  h1 {
    font-size: 16px;
    margin: 0;
  }
  .sub {
    color: var(--muted);
    font-size: 12.5px;
  }
  .spacer {
    flex: 1;
  }
  select,
  .clear {
    font: inherit;
    font-size: 12.5px;
    padding: 4px 8px;
    border-radius: 6px;
    border: 1px solid var(--line);
    background: var(--surface);
    color: var(--text);
  }
  .clear {
    cursor: pointer;
  }
  .side {
    grid-area: side;
    border-right: 1px solid var(--line);
    min-height: 0;
    background: var(--surface);
  }
  .center {
    grid-area: center;
    min-width: 0;
    min-height: 0;
    position: relative;
  }
  .text {
    grid-area: text;
    border-left: 1px solid var(--line);
    min-height: 0;
    background: var(--surface);
  }
  @media (max-width: 900px) {
    .shell {
      grid-template-columns: 1fr;
      grid-template-rows: auto 55vh auto auto;
      grid-template-areas: 'head' 'center' 'side' 'text';
      height: auto;
    }
    .side {
      height: 85vh;
      border-right: none;
      border-top: 1px solid var(--line);
    }
    .text {
      border-left: none;
      border-top: 1px solid var(--line);
    }
  }
  .empty {
    max-width: 560px;
    margin: 15vh auto;
    padding: 0 16px;
  }
  .err {
    color: var(--cause-text);
  }
  .back {
    color: var(--muted);
    text-decoration: none;
    font-size: 13px;
  }
  .back:hover {
    color: var(--text);
  }
  .nograph {
    display: grid;
    place-content: center;
    height: 100%;
    min-height: 240px;
    padding: 24px;
    text-align: center;
    color: var(--muted);
    font-size: 13.5px;
    gap: 8px;
  }
  .nograph code {
    background: var(--chip);
    padding: 2px 6px;
    border-radius: 4px;
    font-size: 12px;
    overflow-wrap: anywhere;
  }
</style>
