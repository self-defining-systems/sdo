<script lang="ts">
  import type { Fault } from './bundle';
  import type { FaultRuns } from './runs';
  import { href, link } from './router.svelte';
  import type { Index, Selection } from './highlight';
  import Clip from './Clip.svelte';
  import { cap, faultTypeLabel, locationLabel, familyLabel } from './labels';

  // runs: how many bench runs each fault and template has (null: no bench data).
  let { ix, sel, onselect, runs = null }: { ix: Index; sel: Selection; onselect: (s: Selection) => void; runs?: FaultRuns | null } = $props();
  const b = $derived(ix.b);

  const fault = $derived(sel?.kind === 'fault' ? ix.faults.get(sel.id) : undefined);
  const tmpl = $derived(sel?.kind === 'template' ? b.templates.find((t) => t.name === sel.id) : undefined);
  const comp = $derived(sel?.kind === 'composite' ? b.composites.find((c) => c.id === sel.id) : undefined);
  const node = $derived(sel?.kind === 'node' ? b.graph.nodes.find((n) => n.id === sel.id) : undefined);
  const journey = $derived(sel?.kind === 'journey' ? b.journeys.find((j) => j.name === sel.id) : undefined);
  const nodeFaults = $derived(node ? b.faults.filter((f) => f.nodes.includes(node.id)) : []);

  const pct = (x: number) => `${(x * 100).toFixed(x < 0.1 ? 1 : 0)}%`;
  const effect = (e: string) =>
    ({ removes_cause: 'removes the cause', mitigates: 'mitigates', no_effect: 'no effect', makes_worse: 'makes it worse', masks: 'masks it' })[e] ?? e;
  const at = (id: string) => id.slice(id.indexOf('@') + 1);
  const faultRuns = $derived(fault ? (runs?.faults[fault.id] ?? 0) : 0);
  const tmplRuns = $derived(tmpl ? (runs?.templates[tmpl.name] ?? 0) : 0);
  const when = (iso: string) => new Date(iso).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });
</script>

{#snippet faultLink(f: Fault | undefined, id: string)}
  <button class="link" onclick={() => onselect({ kind: 'fault', id })}>{f ? f.template : id}</button>
  <span class="mono">{at(id)}</span>
{/snippet}

{#snippet runsLink(n: number, to: string)}
  <p class="runs"><a href={to} onclick={link}>Runs of this fault: {n}</a></p>
{/snippet}

<div class="details">
  {#if fault}
    <p class="kicker">{fault.specific ? 'App-specific fault' : 'Template instance'} · {locationLabel(fault.location)} · {faultTypeLabel(fault.fault_type)}</p>
    <h2>{fault.template}</h2>
    <p class="mono">{fault.id}</p>
    {#if fault.error}<p class="warn">Could not resolve this instance: {fault.error}</p>{/if}
    {#if runs && faultRuns > 0}{@render runsLink(faultRuns, href.faultRuns(runs.app, { fault: fault.id }))}{/if}
    <section class="why">
      <h3>Why this happens</h3>
      <p>{fault.why}</p>
      <p class="sub">{familyLabel(fault.family)}</p>
    </section>
    <h3>What users see</h3>
    <Clip text={fault.symptom} />
    <h3>Root cause</h3>
    <Clip text={fault.root_cause.summary} />
    <p class="sub">In <b>{fault.root_cause.component}</b> · mechanism <b>{fault.root_cause.mechanism}</b> · {fault.persistence} · graded on {fault.grade_on}</p>
    <h3>What breaks</h3>
    <Clip text={fault.description} />
    <h3>Measured impact (no operator)</h3>
    {#if fault.impact}
      {@const im = fault.impact}
      <div class="stats">
        <div><b>{Math.round(im.bad_seconds_mean)}</b><span>Bad seconds, mean</span></div>
        <div><b>{im.bad_seconds_min}–{im.bad_seconds_max}</b><span>Range</span></div>
        <div><b>{pct(im.error_rate_mean)}</b><span>Requests failed</span></div>
        <div><b>{im.lost_writes}</b><span>Lost writes</span></div>
      </div>
      <p class="sub">{im.runs} noop run{im.runs === 1 ? '' : 's'}{im.screen ? ' (screening, strongest version)' : ''}, during the fault window.</p>
    {:else}
      <p class="sub">Not measured: no noop run of this exact instance in the run records given.</p>
    {/if}
    <h3>Affected journeys</h3>
    {#if fault.journeys.basis === 'entry'}
      <p class="sub">The fault sits on the entry, so every journey passes through it.</p>
      <p class="chips">{#each fault.journeys.names ?? [] as n}<span class="chip">{n}</span>{/each}</p>
    {:else}
      <p class="sub">Unknown: which journeys reach this component is not recorded yet.</p>
    {/if}
    <details class="fold">
      <summary>Evidence <span class="n">{fault.evidence.length}</span></summary>
      <ul>{#each fault.evidence as e}<li>{e}</li>{/each}</ul>
    </details>
    {#if fault.fixes?.length}
      <details class="fold">
        <summary>Fixes <span class="n">{fault.fixes.length}</span></summary>
        <ul>{#each fault.fixes as f}<li>{f.name} <span class="sub">({effect(f.effect)})</span></li>{/each}</ul>
      </details>
    {/if}
    {#if fault.wrong_fixes?.length}
      <details class="fold">
        <summary>Plausible wrong fixes <span class="n">{fault.wrong_fixes.length}</span></summary>
        <ul>{#each fault.wrong_fixes as f}<li>{f.name} <span class="sub">({effect(f.effect)}{f.why ? `; looks right because ${f.why}` : ''})</span></li>{/each}</ul>
      </details>
    {/if}
    {#if fault.legitimate_removals?.length}
      <details class="fold">
        <summary>Ways to remove the cause <span class="n">{fault.legitimate_removals.length}</span></summary>
        <ul>{#each fault.legitimate_removals as r}<li>{r}</li>{/each}</ul>
      </details>
    {/if}
  {:else if tmpl}
    <p class="kicker">{tmpl.role === 'decoy' ? 'Decoy template' : 'Template'} · {locationLabel(tmpl.location)} · {faultTypeLabel(tmpl.fault_type)}</p>
    <h2>{tmpl.name}</h2>
    {#if runs && tmplRuns > 0}{@render runsLink(tmplRuns, href.faultRuns(runs.app, { template: tmpl.name }))}{/if}
    <Clip text={tmpl.description} />
    <section class="why">
      <h3>Why this happens</h3>
      <p>{tmpl.why}</p>
      <p class="sub">{familyLabel(tmpl.family)}</p>
    </section>
    <h3>What users see</h3>
    <Clip text={tmpl.symptom} />
    <p class="sub">Matches <b>{tmpl.match_kind}</b> targets · mechanism <b>{tmpl.mechanism}</b> · {cap(tmpl.trigger)} · {tmpl.persistence}</p>
    {#if b.source.snapshot}
    <h3>Binds to {tmpl.faults.length} target{tmpl.faults.length === 1 ? '' : 's'} here</h3>
    {#if tmpl.faults.length === 0}<p class="sub">No target in this app fits its match rule.</p>{/if}
    <ul class="links">{#each tmpl.faults as id}<li>{@render faultLink(ix.faults.get(id), id)}</li>{/each}</ul>
    {#if tmpl.skipped?.length}
      <details class="fold">
        <summary>Matched but skipped <span class="n">{tmpl.skipped.length}</span></summary>
        <ul>{#each tmpl.skipped as s}<li><span class="mono">{s.target}</span> <span class="sub">{s.reason}</span></li>{/each}</ul>
      </details>
    {/if}
    {/if}
  {:else if comp}
    <p class="kicker">{comp.specific ? 'App-specific composite' : 'Composite'}</p>
    <h2>{comp.name}</h2>
    <Clip text={comp.description} />
    {#if comp.members.length}<h3>Members</h3>{/if}
    <ul class="members">
      {#each comp.members as m}
        {@const f = ix.faults.get(m.fault)}
        <li class:decoy={m.role === 'decoy'}>
          <span class="role">{m.role === 'decoy' ? 'Decoy' : 'Real cause'}</span>
          <b>{m.name}</b> <span class="sub">{m.when}</span><br />
          {@render faultLink(f, m.fault)}
          {#if f}<p class="sub"><Clip text={m.role === 'decoy' ? f.description : f.root_cause.summary} max={160} /></p>{/if}
        </li>
      {/each}
    </ul>
    {#if comp.rationale}
      <details class="fold">
        <summary>Why this composite</summary>
        <p class="sub">{comp.rationale}</p>
      </details>
    {/if}
  {:else if node}
    <p class="kicker">{cap(node.kind)}</p>
    <h2>{node.label}</h2>
    <p class="mono">{node.id}</p>
    {#if node.facts?.length}<ul>{#each node.facts as f}<li>{f}</li>{/each}</ul>{/if}
    <h3>{nodeFaults.length} fault{nodeFaults.length === 1 ? '' : 's'} on this component</h3>
    <ul class="links">{#each nodeFaults.slice(0, 200) as f}<li>{@render faultLink(f, f.id)}</li>{/each}</ul>
  {:else if journey}
    <p class="kicker">Journey{journey.write ? ' · writes' : ''}</p>
    <h2>{journey.name}</h2>
    <p class="mono">{journey.method} {journey.path}</p>
    <p class="sub">Weight {journey.weight} · enters at {journey.entry}</p>
    <p class="sub">Only the entry path is shown: the components behind it are not recorded per journey.</p>
  {:else}
    <p class="kicker">Fault catalog</p>
    <h2>{b.app}</h2>
    {#if b.source.snapshot}
      <p class="sub">Component map saved {when(b.source.discovered_at)} (namespace <b>{b.source.namespace}</b>, {b.source.samples} connection samples over {b.source.sample_seconds} s, {b.source.targets} targets). {b.source.runs} run records give measured impact.</p>
    {/if}
    <div class="stats">
      <div><b>{b.graph.nodes.length}</b><span>Components</span></div>
      <div><b>{b.source.snapshot ? b.templates.filter((t) => t.faults.length).length : b.templates.length}</b><span>{b.source.snapshot ? 'Templates bind' : 'Templates'}</span></div>
      <div><b>{b.faults.length}</b><span>Faults</span></div>
      <div><b>{b.composites.length}</b><span>Composites</span></div>
    </div>
    <h3>Journeys</h3>
    <p class="chips">
      {#each b.journeys as j}<button class="chip" onclick={() => onselect({ kind: 'journey', id: j.name })}>{j.name}</button>{/each}
    </p>
    {#if b.gaps.length}
      <h3>Not in this view</h3>
      <ul>{#each b.gaps as g}<li class="sub">{g}</li>{/each}</ul>
    {/if}
  {/if}
</div>

<style>
  .details {
    padding: 14px 16px 24px;
    font-size: 13.5px;
    line-height: 1.5;
    overflow-y: auto;
    height: 100%;
    box-sizing: border-box;
  }
  .why {
    margin: 14px 0 4px;
    padding: 8px 12px 10px;
    border-left: 3px solid var(--accent);
    background: var(--accent-soft);
    border-radius: 0 6px 6px 0;
  }
  .why h3 {
    margin-top: 0;
  }
  .runs a {
    color: var(--accent);
  }
  .kicker {
    margin: 0;
    font-size: 11px;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: var(--muted);
  }
  h2 {
    margin: 2px 0 4px;
    font-size: 18px;
    overflow-wrap: anywhere;
  }
  h3 {
    margin: 16px 0 4px;
    font-size: 12px;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: var(--muted);
  }
  p {
    margin: 4px 0;
  }
  ul {
    margin: 4px 0;
    padding-left: 18px;
  }
  .sub {
    color: var(--muted);
    font-size: 12.5px;
  }
  .mono {
    font-family: ui-monospace, monospace;
    font-size: 11.5px;
    color: var(--muted);
    overflow-wrap: anywhere;
  }
  .warn {
    color: var(--cause-text);
  }
  .fold {
    margin: 10px 0 0;
    border-top: 1px solid var(--line);
    padding-top: 6px;
  }
  .fold summary {
    cursor: pointer;
    font-size: 12px;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: var(--muted);
  }
  .fold .n {
    font-variant-numeric: tabular-nums;
    margin-left: 4px;
  }
  .stats {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(90px, 1fr));
    gap: 8px;
    margin: 8px 0;
  }
  .stats div {
    background: var(--chip);
    border-radius: 8px;
    padding: 8px 10px;
    display: grid;
  }
  .stats b {
    font-size: 18px;
    font-variant-numeric: tabular-nums;
  }
  .stats span {
    font-size: 11px;
    color: var(--muted);
  }
  .chips {
    display: flex;
    flex-wrap: wrap;
    gap: 4px;
  }
  .chip {
    font: inherit;
    font-size: 11.5px;
    padding: 2px 8px;
    border-radius: 999px;
    background: var(--chip);
    color: var(--text);
    border: 1px solid var(--line);
  }
  button.chip {
    cursor: pointer;
  }
  button.chip:hover {
    border-color: var(--journey);
  }
  .links {
    list-style: none;
    padding: 0;
  }
  .links li {
    padding: 2px 0;
  }
  .link {
    background: none;
    border: none;
    padding: 0;
    font: inherit;
    color: var(--accent);
    cursor: pointer;
    text-align: left;
  }
  .members {
    list-style: none;
    padding: 0;
  }
  .members li {
    border-left: 4px solid var(--cause);
    padding: 6px 10px;
    margin: 8px 0;
    background: var(--cause-bg);
    border-radius: 0 6px 6px 0;
  }
  .members li.decoy {
    border-left-style: dashed;
    border-left-color: var(--decoy);
    background: var(--decoy-bg);
  }
  .role {
    font-size: 10.5px;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    margin-right: 6px;
    color: var(--cause-text);
  }
  .decoy .role {
    color: var(--decoy-text);
  }
</style>
