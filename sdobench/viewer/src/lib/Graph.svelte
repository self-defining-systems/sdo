<script lang="ts">
  import cytoscape, { type Core, type ElementDefinition } from 'cytoscape';
  import fcose from 'cytoscape-fcose';
  import dagre from 'cytoscape-dagre';
  import { untrack } from 'svelte';
  import type { Graph } from './bundle';
  import type { Highlight } from './highlight';

  cytoscape.use(fcose);
  cytoscape.use(dagre);

  let {
    graph,
    hl,
    services,
    layered,
    readable = false,
    onpick,
  }: {
    graph: Graph;
    hl: Highlight;
    services: 'external' | 'all' | 'none';
    layered: boolean;
    // readable: when fitting the whole graph would shrink the labels below MIN_LABEL px,
    // start on the highlighted nodes and their neighbours instead (pan or zoom out for the rest).
    readable?: boolean;
    onpick: (id: string | null) => void;
  } = $props();

  let box: HTMLDivElement;
  let cy: Core | null = null;

  function visible(services: string): ElementDefinition[] {
    const keep = new Set<string>();
    for (const n of graph.nodes) {
      if (n.kind === 'service' && (services === 'none' || (services === 'external' && !n.external))) continue;
      keep.add(n.id);
    }
    const els: ElementDefinition[] = [];
    for (const n of graph.nodes) {
      if (!keep.has(n.id)) continue;
      const w = Math.max(64, n.label.length * 8.8 + 16);
      els.push({ group: 'nodes', data: { id: n.id, label: n.label, kind: n.kind, w, badge: '' } });
    }
    for (const e of graph.edges) {
      if (!keep.has(e.from) || !keep.has(e.to)) continue;
      els.push({ group: 'edges', data: { id: e.id, source: e.from, target: e.to, kind: e.kind } });
    }
    return els;
  }

  function color(name: string): string {
    return getComputedStyle(document.documentElement).getPropertyValue(name).trim() || '#888';
  }

  function style(): cytoscape.StylesheetJson {
    const c = (n: string) => color(n);
    return [
      {
        selector: 'node',
        style: {
          label: 'data(label)',
          'font-size': 16,
          'min-zoomed-font-size': 8,
          'font-family': 'system-ui, sans-serif',
          color: c('--text'),
          'text-valign': 'center',
          'text-halign': 'center',
          width: 'data(w)',
          height: 34,
          shape: 'round-rectangle',
          'background-color': c('--node'),
          'border-width': 1,
          'border-color': c('--node-border'),
          'transition-property': 'opacity, background-color, border-color, border-width',
          'transition-duration': 150,
        },
      },
      { selector: 'node[kind = "store"]', style: { shape: 'barrel', 'background-color': c('--store'), height: 36 } },
      {
        selector: 'node[kind = "service"]',
        style: { shape: 'tag', 'background-color': c('--service'), height: 24, 'font-size': 14 },
      },
      {
        selector: 'node[kind = "users"]',
        style: { shape: 'ellipse', width: 64, height: 36, 'background-color': c('--users'), color: c('--on-users') },
      },
      {
        selector: 'edge',
        style: {
          width: 1.2,
          'line-color': c('--edge'),
          'target-arrow-color': c('--edge'),
          'target-arrow-shape': 'triangle',
          'arrow-scale': 0.8,
          'curve-style': 'bezier',
          'transition-property': 'opacity, line-color, width',
          'transition-duration': 150,
        },
      },
      { selector: 'edge[kind = "selects"]', style: { 'line-style': 'dotted' } },
      { selector: '.dim', style: { opacity: 0.22 } },
      {
        selector: 'node[badge != ""]',
        style: {
          'text-valign': 'bottom',
          'text-margin-y': 4,
          label: (el: cytoscape.NodeSingular) => `${el.data('label')}\n${el.data('badge')}`,
          'text-wrap': 'wrap',
        } as cytoscape.Css.Node,
      },
      { selector: 'node.hit', style: { 'background-color': c('--hit-bg'), 'border-color': c('--hit'), 'border-width': 3 } },
      { selector: 'edge.hit', style: { 'line-color': c('--hit'), 'target-arrow-color': c('--hit'), width: 3 } },
      { selector: 'node.target', style: { 'background-color': c('--hit-bg'), 'border-color': c('--hit'), 'border-width': 3 } },
      { selector: 'edge.target', style: { 'line-color': c('--hit'), 'target-arrow-color': c('--hit'), width: 4 } },
      { selector: 'node.focus', style: { 'border-color': c('--accent'), 'border-width': 3 } },
      { selector: 'edge.focus', style: { 'line-color': c('--accent'), 'target-arrow-color': c('--accent'), width: 2.5 } },
      {
        selector: 'node.cause',
        style: { 'background-color': c('--cause-bg'), 'border-color': c('--cause'), 'border-width': 4 },
      },
      { selector: 'edge.cause', style: { 'line-color': c('--cause'), 'target-arrow-color': c('--cause'), width: 4 } },
      {
        selector: 'node.decoy',
        style: { 'background-color': c('--decoy-bg'), 'border-color': c('--decoy'), 'border-width': 3, 'border-style': 'dashed' },
      },
      {
        selector: 'edge.decoy',
        style: { 'line-color': c('--decoy'), 'target-arrow-color': c('--decoy'), width: 3, 'line-style': 'dashed' },
      },
      { selector: 'node.journey', style: { 'border-color': c('--journey'), 'border-width': 3 } },
      { selector: 'node.touched', style: { 'background-color': c('--decoy-bg'), 'border-color': c('--decoy'), 'border-width': 4 } },
      { selector: 'edge.journey', style: { 'line-color': c('--journey'), 'target-arrow-color': c('--journey'), width: 3 } },
    ];
  }

  // layout: force-directed (fcose) or layered left to right from users (dagre).
  function layout(layered: boolean) {
    const opts = layered
      ? { name: 'dagre', rankDir: 'LR', nodeSep: 12, rankSep: 40, edgeSep: 10, ranker: 'network-simplex', nodeDimensionsIncludeLabels: true, animate: false }
      : {
          name: 'fcose',
          animate: false,
          quality: 'proof',
          randomize: true,
          nodeSeparation: 90,
          nodeDimensionsIncludeLabels: true,
          idealEdgeLength: 70,
          nodeRepulsion: 9000,
          packComponents: true,
        };
    cy?.layout(opts as cytoscape.LayoutOptions).run();
  }

  // seeded makes fcose's random start repeatable, so the same bundle always gets the same picture.
  function seeded<T>(f: () => T): T {
    const orig = Math.random;
    let s = 42;
    Math.random = () => ((s = (s * 16807) % 2147483647) - 1) / 2147483646;
    try {
      return f();
    } finally {
      Math.random = orig;
    }
  }

  // initialView fits the whole graph: nothing is cropped, and the bigger label font keeps it legible.
  const MIN_LABEL = 12;
  function initialView() {
    if (!cy) return;
    cy.fit(undefined, 16);
    if (!readable || cy.zoom() * 16 >= MIN_LABEL) return;
    const hot = cy.nodes('.cause, .touched, .focus');
    if (hot.length === 0) return;
    cy.fit(hot.closedNeighborhood(), 24);
    const z = Math.min(1.2, Math.max(cy.zoom(), MIN_LABEL / 16));
    cy.zoom(z);
    cy.center(hot);
  }

  $effect(() => {
    const els = visible(services);
    if (!cy) {
      cy = cytoscape({ container: box, elements: els, style: style(), minZoom: 0.1, maxZoom: 4, wheelSensitivity: 2 });
      cy.on('tap', 'node', (ev) => onpick(ev.target.id()));
      cy.on('tap', (ev) => {
        if (ev.target === cy) onpick(null);
      });
      new ResizeObserver(() => {
        cy?.resize();
        initialView();
      }).observe(box);
      const mq = matchMedia('(prefers-color-scheme: dark)');
      mq.addEventListener('change', () => cy?.style(style()));
    } else {
      cy.elements().remove();
      cy.add(els);
    }
    seeded(() => layout(layered));
    untrack(() => paint(hl));
    initialView();
  });

  function paint(h: Highlight) {
    if (!cy) return;
    cy.batch(() => {
      cy!.elements().removeClass('hit target cause decoy journey focus touched dim');
      cy!.nodes().data('badge', '');
      if (!h.active) return;
      cy!.nodes().forEach((n) => {
        const m = h.nodes.get(n.id());
        if (m) n.addClass(m);
        else n.addClass('dim');
        const b = h.badges.get(n.id());
        if (b) n.data('badge', b);
      });
      cy!.edges().forEach((e) => {
        const m = h.edges.get(e.id());
        if (m) e.addClass(m);
        else e.addClass('dim');
      });
    });
  }

  $effect(() => paint(hl));

  // What each node shape means. Always shown, for the kinds the current view draws.
  const kinds: { kind: string; text: string; svg: string }[] = [
    { kind: 'users', text: 'Entry point users reach', svg: '<ellipse cx="11" cy="7" rx="10" ry="6" class="k-users"/>' },
    { kind: 'service', text: 'Service: the address other components call', svg: '<path d="M1 2h16l4 5-4 5H1z" class="k-service"/>' },
    { kind: 'workload', text: 'Application component', svg: '<rect x="1" y="2" width="20" height="10" rx="3" class="k-workload"/>' },
    { kind: 'store', text: 'Database / holds data', svg: '<path d="M2 3q9-4 18 0v8q-9 4-18 0z" class="k-store"/>' },
  ];
  const shown = $derived.by(() => {
    const present = new Set(visible(services).map((e) => e.data.kind));
    return kinds.filter((k) => present.has(k.kind));
  });

  // Only the marks the current view draws.
  const legend = $derived.by(() => {
    const used = new Set([...hl.nodes.values(), ...hl.edges.values()]);
    const rows: { cls: string; text: string; on: boolean }[] = [
      { cls: 'focus', text: 'Selected component', on: used.has('focus') },
      { cls: 'hit', text: "Where a template binds, or a fault's target", on: used.has('hit') || used.has('target') },
      { cls: 'cause', text: "Root cause, or a composite's real cause", on: used.has('cause') },
      { cls: 'decoy', text: "A composite's decoy", on: used.has('decoy') },
      { cls: 'journey', text: 'Journey path from users', on: used.has('journey') },
      { cls: 'touched', text: 'Changed during the run', on: used.has('touched') },
    ];
    return rows.filter((r) => r.on);
  });

  export function fit() {
    initialView();
  }
</script>

<div class="panel">
  <div class="graph" bind:this={box} role="img" aria-label="Component graph"></div>
  <ul class="legend" aria-label="Legend">
    {#each shown as k}
      <li><svg class="shape" width="22" height="14" viewBox="0 0 22 14" aria-hidden="true">{@html k.svg}</svg> {k.text}</li>
    {/each}
    {#each legend as l}<li><i class="sw {l.cls}"></i> {l.text}</li>{/each}
  </ul>
</div>

<style>
  .panel {
    display: flex;
    flex-direction: column;
    width: 100%;
    height: 100%;
    min-height: 0;
  }
  .graph {
    flex: 1;
    min-height: 240px;
    width: 100%;
    touch-action: none; /* pinch and drag belong to the graph, not the browser */
  }
  .legend {
    flex: none;
    display: flex;
    flex-wrap: wrap;
    gap: 2px 16px;
    list-style: none;
    margin: 0;
    padding: 6px 12px;
    border-top: 1px solid var(--line);
    font-size: 12px;
    color: var(--muted);
  }
  .shape {
    vertical-align: middle;
    margin-right: 4px;
  }
  .shape :global(*) {
    stroke: var(--node-border);
    stroke-width: 1.2;
    fill: var(--node);
  }
  .shape :global(.k-store) {
    fill: var(--store);
  }
  .shape :global(.k-service) {
    fill: var(--service);
  }
  .shape :global(.k-users) {
    fill: var(--users);
  }
  .sw {
    display: inline-block;
    width: 14px;
    height: 10px;
    border-radius: 3px;
    border: 2px solid;
    vertical-align: middle;
    margin-right: 4px;
  }
  .sw.hit {
    border-color: var(--hit);
    background: var(--hit-bg);
  }
  .sw.focus {
    border-color: var(--accent);
    border-width: 3px;
  }
  .sw.cause {
    border-color: var(--cause);
    background: var(--cause-bg);
  }
  .sw.decoy {
    border-color: var(--decoy);
    border-style: dashed;
    background: var(--decoy-bg);
  }
  .sw.journey {
    border-color: var(--journey);
  }
  .sw.touched {
    border-color: var(--decoy);
    background: var(--decoy-bg);
  }
</style>
