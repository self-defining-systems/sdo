<script lang="ts">
  import type { RunDetail } from '../lib/runs';
  import { href, link } from '../lib/router.svelte';
  import { fetchRun } from './api';
  import FaultWhy from './FaultWhy.svelte';
  import Files from './Files.svelte';
  import { dash, gradeTone, num, secs, when } from './fmt';
  import RunGraph from './RunGraph.svelte';
  import Timeline from './Timeline.svelte';
  import ViewPanels from './ViewPanels.svelte';

  let { exp, run }: { exp: string; run: string } = $props();
  let d = $state<RunDetail | null>(null);
  let error = $state('');
  let picked = $state<string | null>(null);
  let pickedLabel = $state('');
  let openFile: string | null = $state(null);
  let filesEl: HTMLElement | undefined = $state();

  $effect(() => {
    fetchRun(exp, run).then(
      (x) => ((d = x), (error = '')),
      (e) => (error = String(e.message ?? e)),
    );
  });
  const touched = $derived(d ? [...d.touched, ...d.timeline.events.map((e) => e.component ?? '').filter(Boolean)] : []);
  function stage(v: string | undefined, s: number | null | undefined) {
    return !v ? dash : v === 'yes' ? `yes, ${secs(s)}` : v;
  }
</script>

<main class="r-page">
  <a href={href.experiment(exp)} onclick={link} class="r-sub">← {exp}</a>
  {#if error}
    <h1>{run}</h1>
    <p class="r-err">{error}</p>
  {:else if !d}
    <p class="r-sub">Loading {run}…</p>
  {:else}
    {@const r = d.row}
    <div class="r-row">
      <h1>{r.fault}</h1>
      {#if r.valid}<span class="r-badge good">valid</span>{:else}<span class="r-badge bad">{r.status === 'done' ? 'invalid' : r.status}</span>{/if}
      {#if r.grade}<span class="r-badge {gradeTone(r.grade)}" title="the graded cell's grade">{r.grade}</span>{/if}
    </div>
    <p class="r-sub">
      {r.id} · {r.operator} · seed {r.seed} · {r.host}/{r.lane} · started {when(r.started)}
      {#if r.reason}· <span class="r-err">{r.reason}</span>{/if}
      {#if d.error}· <span class="r-err">{d.error}</span>{/if}
    </p>
    <div class="facts r-card">
      <div><span class="r-sub">bad s</span><b>{num(r.bad)}</b><span class="r-sub">noop {num(r.noop_bad)} · best-fix {num(r.best_bad)}</span></div>
      <div><span class="r-sub">users ok</span><b>{r.recovery_sec != null ? secs(r.recovery_sec) : r.recovered === false ? 'not in window' : dash}</b></div>
      <div><span class="r-sub">lost writes</span><b>{num(r.lost)}</b></div>
      <div><span class="r-sub">detected</span><b>{stage(r.detected, r.detect_sec)}</b></div>
      <div><span class="r-sub">localized</span><b>{stage(r.localized, r.local_sec)}</b></div>
      <div><span class="r-sub">diagnosed</span><b>{stage(r.diagnosed, r.diag_sec)}</b></div>
      <div><span class="r-sub">first action</span><b>{r.first_target ? `${r.first_target}, ${secs(r.first_sec)}` : dash}</b>
        <span class="r-sub">{r.right_target === 'yes' ? 'right component' : r.right_target === 'no' ? 'wrong component' : ''}</span></div>
      <div><span class="r-sub">actions · thrash</span><b>{num(r.actions)} · {r.thrash == null ? dash : r.thrash ? 'yes' : 'no'}</b></div>
      <div><span class="r-sub">transcripts</span><b>{r.transcripts ? `${r.transcripts.rollouts} rollouts` : dash}</b>
        {#if r.transcripts?.missing.length}<span class="r-flag bad">{r.transcripts.missing.length} missing</span>{/if}</div>
    </div>
    {#if r.life !== 'graded'}<p class="r-sub">Lifecycle stages: {r.life === 'ambiguous' ? 'two runs of this cell share the seed and the grades name no start time, so none is shown' : 'not graded yet'}.</p>{/if}
    {#if r.facts.length || r.cell_flags.length}
      <p>{#each r.facts as f}<span class="r-flag bad">{f}</span>{/each}{#each r.cell_flags as f}<span class="r-flag" title="graded cell">{f}</span>{/each}</p>
    {/if}

    {#if d.catalog_app && r.fault.includes('@')}<FaultWhy app={d.catalog_app} fault={r.fault} />{/if}

    <div class="split">
      <section class="r-card">
        <div class="r-row"><b>Timeline</b><span class="r-sub">hover a mark; click one to find its component on the graph</span></div>
        <Timeline t={d.timeline} onpick={(c, l) => ((picked = c), (pickedLabel = l))} />
        {#if pickedLabel}<p class="r-sub">Selected: {pickedLabel}{picked ? ` (${picked})` : ''}</p>{/if}
      </section>
      <section class="r-card">
        <RunGraph app={d.catalog_app} fault={r.fault} rootCause={d.root_cause ?? ''} {touched} {picked} measuredWith={d.sdobench} />
        {#if d.root_summary}<p class="r-sub" style="font-size: 12px"><b>Root cause:</b> {d.root_summary}</p>{/if}
      </section>
    </div>

    {#if d.view}
      <h2>Operator panels</h2>
      <ViewPanels {exp} {run} view={d.view} problems={d.view_problems}
        onfile={(p) => ((openFile = p), filesEl?.scrollIntoView({ behavior: 'smooth' }))} />
    {:else if d.view_problems.length}
      <p class="r-err">The operator's view.json was not shown: {d.view_problems.map((p) => p.why).join('; ')}</p>
    {/if}

    <h2 bind:this={filesEl}>Files</h2>
    <Files {exp} {run} files={d.files} bind:open={openFile} />
  {/if}
</main>

<style>
  .facts {
    display: flex;
    flex-wrap: wrap;
    gap: 10px 26px;
    margin: 10px 0;
  }
  .facts > div {
    display: flex;
    flex-direction: column;
    font-size: 13px;
  }
  .facts b {
    font-size: 15px;
    font-variant-numeric: tabular-nums;
  }
  /* One column: the timeline needs the page's width to keep its labels readable,
     and the graph below it gets the same width and room. */
  .split {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 12px;
    margin-top: 10px;
  }
</style>
