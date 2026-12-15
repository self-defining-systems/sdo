<script lang="ts">
  import { fetchCatalog } from '../lib/api';
  import type { Bundle } from '../lib/bundle';
  import Graph from '../lib/Graph.svelte';
  import type { Highlight, Mark } from '../lib/highlight';
  import { nodeOf } from './components';

  // The catalog's component graph of the experiment's app, from this
  // checkout: the faulted nodes (the catalog's nodes of the run's fault, else
  // the root cause's component), the touched ones, and a picked one.
  let { app, fault, rootCause, touched, picked, measuredWith }: {
    app: string; fault: string; rootCause: string; touched: string[]; picked: string | null; measuredWith: string;
  } = $props();
  let bundle = $state<Bundle | null>(null);
  let error = $state('');
  $effect(() => {
    if (!app) return;
    fetchCatalog(app).then(
      (b) => (bundle = b),
      (e) => (error = String(e.message ?? e)),
    );
  });
  const known = $derived(bundle?.faults.find((f) => f.id === fault));
  const hl = $derived.by<Highlight>(() => {
    const h: Highlight = { nodes: new Map(), edges: new Map(), badges: new Map(), active: true };
    if (!bundle) return h;
    const put = (id: string | null, m: Mark) => {
      if (id && !h.nodes.has(id)) h.nodes.set(id, m);
    };
    const p = picked ? nodeOf(bundle.graph, picked) : null;
    put(p, 'focus');
    if (known) {
      known.nodes.forEach((n) => put(n, 'cause'));
      (known.edges ?? []).forEach((e) => h.edges.set(e, 'cause'));
    } else put(nodeOf(bundle.graph, rootCause), 'cause');
    touched.forEach((c) => put(nodeOf(bundle!.graph, c), 'touched'));
    return h;
  });
  const unmapped = $derived(bundle && picked && !nodeOf(bundle.graph, picked) ? picked : '');
</script>

<div class="rg">
  {#if !app}
    <p class="r-sub">The experiment's app pack is not in this checkout: no graph.</p>
  {:else if error}
    <p class="r-err">{error}</p>
  {:else if !bundle}
    <p class="r-sub">Loading the graph…</p>
  {:else if !bundle.source.snapshot}
    <p class="r-sub">{app} has no saved component map: no graph.</p>
  {:else}
    <div class="g"><Graph graph={bundle.graph} {hl} services="external" layered={false} readable onpick={() => {}} /></div>
    <p class="r-sub note">
      Graph of {app} from this checkout; measured with SDOBench {measuredWith.slice(0, 9) || '?'}.
      {#if !known}The run's fault is not in the current catalog: the root cause's component is marked.{/if}
      {#if unmapped}<br />{unmapped} is not a node of this graph.{/if}
    </p>
  {/if}
</div>

<style>
  .rg {
    display: flex;
    flex-direction: column;
  }
  .g {
    height: 620px;
    position: relative;
  }
  .note {
    font-size: 13px;
    margin: 6px 0 0;
  }
</style>
