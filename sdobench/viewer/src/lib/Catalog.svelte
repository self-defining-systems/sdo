<script lang="ts">
  import { untrack } from 'svelte';
  import type { Bundle } from './bundle';
  import type { Selection } from './highlight';
  import { cap, FAULT_TYPE, LOCATION, FAMILY, faultTypeLabel, locationLabel, shortFamily } from './labels';

  type Tab = 'templates' | 'faults';
  let {
    bundle,
    sel,
    onselect,
    component = $bindable(''),
  }: { bundle: Bundle; sel: Selection; onselect: (s: Selection) => void; component?: string } = $props();

  // With no component map nothing binds, so start on the templates and show them all.
  const mapped = $derived(bundle.source.snapshot);
  const startMapped = untrack(() => bundle.source.snapshot);
  let tab: Tab = $state(startMapped ? 'faults' : 'templates');
  let q = $state('');
  let location = $state('');
  let faultType = $state('');
  let family = $state('');
  let appOnly = $state(false);
  let measured = $state(false);
  let includeComposites = $state(false);
  let hideEmpty = $state(startMapped);
  let limit = $state(150);

  // Only offer values the data has, in the order of the label lists.
  const present = (xs: string[]) => new Set(xs);
  const locationOpts = $derived(LOCATION.filter((o) => present(bundle.templates.map((t) => t.location).concat(bundle.faults.map((f) => f.location))).has(o.value)));
  const typeOpts = $derived(FAULT_TYPE.filter((o) => present(bundle.templates.map((t) => t.fault_type).concat(bundle.faults.map((f) => f.fault_type))).has(o.value)));
  const familyOpts = $derived(FAMILY.filter((o) => present(bundle.templates.map((t) => t.family).concat(bundle.faults.map((f) => f.family))).has(o.value)));
  const components = $derived(bundle.graph.nodes.filter((n) => n.kind !== 'users'));
  const nodesOf = $derived(new Map(bundle.faults.map((f) => [f.id, f.nodes])));
  const onComponent = (ids: string[]) => !component || ids.some((id) => nodesOf.get(id)?.includes(component));

  const words = $derived(q.toLowerCase().split(/\s+/).filter(Boolean));
  const textMatch = (...parts: (string | undefined)[]) => {
    const s = parts.join(' ').toLowerCase();
    return words.every((w) => s.includes(w));
  };

  const templates = $derived(
    bundle.templates.filter(
      (t) =>
        (!hideEmpty || t.faults.length > 0) &&
        (!appOnly || t.specific) &&
        (!location || t.location === location) &&
        (!faultType || t.fault_type === faultType) &&
        (!family || t.family === family) &&
        onComponent(t.faults) &&
        textMatch(t.name, t.description, t.mechanism),
    ),
  );
  const faults = $derived(
    bundle.faults.filter(
      (f) =>
        (!appOnly || f.specific) &&
        (!location || f.location === location) &&
        (!faultType || f.fault_type === faultType) &&
        (!family || f.family === family) &&
        onComponent([f.id]) &&
        (!measured || f.impact) &&
        textMatch(f.id, f.description, f.root_cause.summary),
    ),
  );
  // A composite takes the filters that make sense for it: a member must match the fault-type,
  // location and family filters; "Measured only" has nothing to measure, so it hides composites.
  const faultById = $derived(new Map(bundle.faults.map((f) => [f.id, f])));
  const composites = $derived(
    !includeComposites || measured
      ? []
      : bundle.composites.filter(
          (c) =>
            (!appOnly || c.specific) &&
            onComponent(c.members.map((m) => m.fault)) &&
            c.members.some((m) => {
              const f = faultById.get(m.fault);
              return (!location || f?.location === location) && (!faultType || f?.fault_type === faultType) && (!family || f?.family === family);
            }) &&
            textMatch(c.id, c.name, c.description),
        ),
  );

  const isSel = (kind: string, id: string) => sel?.kind === kind && sel.id === id;
  const pick = (kind: 'template' | 'fault' | 'composite', id: string) =>
    onselect(isSel(kind, id) ? null : ({ kind, id } as Selection));

  // A selection made elsewhere (a node's fault list) opens its tab; a composite needs the checkbox.
  $effect(() => {
    if (sel?.kind === 'template') tab = 'templates';
    else if (sel?.kind === 'fault') tab = 'faults';
    else if (sel?.kind === 'composite') {
      tab = 'faults';
      includeComposites = true;
    }
  });
  $effect(() => {
    void [tab, q, location, faultType, family, component, appOnly, measured, includeComposites];
    limit = 150;
  });

  function short(id: string) {
    const at = id.indexOf('@');
    return at < 0 ? { t: id, r: '' } : { t: id.slice(0, at), r: id.slice(at + 1) };
  }
</script>

<div class="catalog">
  <div class="tabs" role="tablist">
    {#each [['templates', bundle.templates.length], ['faults', bundle.faults.length]] as [t, n]}
      <button role="tab" aria-selected={tab === t} class:on={tab === t} onclick={() => (tab = t as Tab)}>
        {cap(String(t))}<span class="n">{n}</span>
      </button>
    {/each}
  </div>

  <div class="filters">
    <input type="search" placeholder="Search names, causes…" bind:value={q} aria-label="Search" />
    <div class="selects">
      {#if mapped}
        <select bind:value={component} aria-label="Component" title="Component: which part of the app the fault hits.">
          <option value="">Component: any</option>
          {#each components as n}<option value={n.id}>{n.label}</option>{/each}
        </select>
      {/if}
      <select bind:value={faultType} aria-label="What users see" title="What users see: how the failure looks from the user's side.">
        <option value="">Users see: any</option>
        {#each typeOpts as o}<option value={o.value}>{o.label}</option>{/each}
      </select>
      <select bind:value={location} aria-label="What's broken" title="What's broken: the kind of thing that's wrong, not which component.">
        <option value="">Broken: any</option>
        {#each locationOpts as o}<option value={o.value}>{o.label}</option>{/each}
      </select>
      <select bind:value={family} aria-label="How it happens" title="How it happens: how this kind of failure usually comes about.">
        <option value="">Cause: any way</option>
        {#each familyOpts as o}<option value={o.value}>{o.label}</option>{/each}
      </select>
    </div>
    <div class="row">
      <label title="Show only faults made for this app, not generic templates."><input type="checkbox" bind:checked={appOnly} /> App-specific only</label>
      {#if tab === 'faults'}
        <label title="Show only faults with a measured impact."><input type="checkbox" bind:checked={measured} /> Measured only</label>
        <label title="Also list composites (several faults at once). Filters apply to their members."><input type="checkbox" bind:checked={includeComposites} /> Include composites</label>
      {:else if mapped}
        <label title="Hide templates with no target in this app."><input type="checkbox" bind:checked={hideEmpty} /> Binds in this app</label>
      {/if}
    </div>
  </div>

  <div class="count-line" aria-live="polite">
    {#if tab === 'templates'}
      {templates.length} of {bundle.templates.length} templates
    {:else}
      {faults.length} of {bundle.faults.length} faults{#if includeComposites}{' · '}{composites.length} of {bundle.composites.length} composites{/if}
    {/if}
  </div>

  <ul class="list">
    {#if tab === 'templates'}
      {#each templates.slice(0, limit) as t (t.name)}
        <li>
          <button class:sel={isSel('template', t.name)} onclick={() => pick('template', t.name)}>
            <span class="title">{t.name}</span>
            <span class="meta">
              {#if t.specific}<span class="tag app">App-specific</span>{/if}
              {#if t.role === 'decoy'}<span class="tag decoy">Decoy</span>{/if}
              <span class="tag">{locationLabel(t.location)}</span><span class="tag">{faultTypeLabel(t.fault_type)}</span><span class="tag">{shortFamily(t.family)}</span>
              {#if mapped}<span class="count">{t.faults.length} target{t.faults.length === 1 ? '' : 's'}</span>{/if}
            </span>
          </button>
        </li>
      {/each}
      {#if templates.length > limit}<li class="more"><button onclick={() => (limit += 300)}>Show {templates.length - limit} more</button></li>{/if}
    {:else if tab === 'faults'}
      {#each composites as c (c.id)}
        <li>
          <button class:sel={isSel('composite', c.id)} onclick={() => pick('composite', c.id)}>
            <span class="title">{c.name}</span>
            <span class="ref">{c.members.map((m) => short(m.fault).r).join(' + ')}</span>
            <span class="meta">
              <span class="tag comp">Composite</span>
              {#if c.specific}<span class="tag app">App-specific</span>{/if}
              {#each c.members as m}<span class="tag" class:cause={m.role !== 'decoy'} class:decoy={m.role === 'decoy'}>{m.name}</span>{/each}
            </span>
          </button>
        </li>
      {/each}
      {#each faults.slice(0, limit) as f (f.id)}
        {@const s = short(f.id)}
        <li>
          <button class:sel={isSel('fault', f.id)} onclick={() => pick('fault', f.id)}>
            <span class="title">{s.t}</span>
            <span class="ref">{s.r}</span>
            <span class="meta">
              {#if f.specific}<span class="tag app">App-specific</span>{/if}
              {#if f.role === 'decoy'}<span class="tag decoy">Decoy</span>{/if}
              <span class="tag">{faultTypeLabel(f.fault_type)}</span><span class="tag">{shortFamily(f.family)}</span>
              {#if f.impact}<span class="count">{Math.round(f.impact.bad_seconds_mean)} bad s</span>{/if}
            </span>
          </button>
        </li>
      {/each}
      {#if faults.length > limit}<li class="more"><button onclick={() => (limit += 300)}>Show {faults.length - limit} more</button></li>{/if}
    {/if}
    {#if (tab === 'templates' ? templates.length : faults.length + composites.length) === 0}
      <li class="empty">Nothing matches these filters.</li>
    {/if}
  </ul>
</div>

<style>
  .catalog {
    display: flex;
    flex-direction: column;
    min-height: 0;
    height: 100%;
  }
  .tabs {
    display: flex;
    gap: 2px;
    border-bottom: 1px solid var(--line);
  }
  .tabs button {
    flex: 1;
    padding: 10px 4px;
    font-size: 13px;
    background: none;
    border: none;
    border-bottom: 2px solid transparent;
    color: var(--muted);
    font-family: inherit;
    cursor: pointer;
  }
  .tabs button.on {
    color: var(--text);
    border-bottom-color: var(--accent);
    font-weight: 600;
  }
  .n {
    margin-left: 6px;
    font-size: 11px;
    color: var(--muted);
    font-variant-numeric: tabular-nums;
  }
  .filters {
    padding: 8px 12px;
    display: grid;
    gap: 6px;
    border-bottom: 1px solid var(--line);
  }
  .row {
    display: flex;
    flex-wrap: wrap;
    gap: 4px 12px;
    font-size: 12px;
    color: var(--muted);
  }
  .row:empty {
    display: none;
  }
  input[type='search'],
  select {
    font: inherit;
    font-size: 13px;
    padding: 6px 8px;
    border: 1px solid var(--line);
    border-radius: 6px;
    background: var(--surface);
    color: var(--text);
    min-width: 0;
  }
  select {
    width: 100%;
  }
  .selects {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(135px, 1fr));
    gap: 6px;
  }
  .selects select {
    padding: 4px 6px;
    font-size: 12.5px;
    text-overflow: ellipsis;
  }
  .count-line {
    padding: 4px 12px;
    font-size: 12px;
    color: var(--muted);
    font-variant-numeric: tabular-nums;
    border-bottom: 1px solid var(--line);
  }
  .list {
    list-style: none;
    margin: 0;
    padding: 4px 0;
    overflow-y: auto;
    flex: 1;
    min-height: 0;
  }
  .list button {
    display: grid;
    gap: 3px;
    width: 100%;
    text-align: left;
    padding: 8px 12px;
    background: none;
    border: none;
    border-left: 3px solid transparent;
    color: var(--text);
    font: inherit;
    cursor: pointer;
  }
  .list button:hover {
    background: var(--hover);
  }
  .list button.sel {
    background: var(--sel);
    border-left-color: var(--accent);
  }
  .title {
    font-size: 13px;
    font-weight: 550;
    overflow-wrap: anywhere;
  }
  .ref {
    font-family: ui-monospace, monospace;
    font-size: 11px;
    color: var(--muted);
    overflow-wrap: anywhere;
  }
  .meta {
    display: flex;
    flex-wrap: wrap;
    gap: 4px;
    align-items: center;
  }
  .tag {
    font-size: 10.5px;
    padding: 1px 6px;
    border-radius: 999px;
    background: var(--chip);
    color: var(--muted);
  }
  .tag.app {
    background: var(--accent-soft);
    color: var(--accent);
  }
  .tag.comp {
    background: var(--chip);
    color: var(--text);
    font-weight: 600;
  }
  .tag.cause {
    background: var(--cause-bg);
    color: var(--cause-text);
  }
  .tag.decoy {
    background: var(--decoy-bg);
    color: var(--decoy-text);
  }
  .count {
    font-size: 11px;
    color: var(--muted);
    margin-left: auto;
    font-variant-numeric: tabular-nums;
  }
  .more button {
    color: var(--accent);
    text-align: center;
  }
  .empty {
    padding: 16px 12px;
    color: var(--muted);
    font-size: 13px;
  }
</style>
