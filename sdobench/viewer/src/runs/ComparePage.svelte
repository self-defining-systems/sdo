<script lang="ts">
  import type { Comparison } from '../lib/runs';
  import { href, link } from '../lib/router.svelte';
  import { fetchCompare } from './api';
  import { dash, gradeTone, num, secs, shortFault, signed } from './fmt';

  const exps = new URLSearchParams(location.search).getAll('exp');
  let c = $state<Comparison | null>(null);
  let error = $state('');
  let opCols = $state(false);
  const cols = $derived(c && opCols ? c.columns : []);
  $effect(() => {
    if (exps.length < 2) {
      error = 'Pick two or more experiments on the Runs page.';
      return;
    }
    fetchCompare(exps).then(
      (x) => (c = x),
      (e) => (error = String(e.message ?? e)),
    );
  });
  const arrow = (g: string | undefined) => (g === 'up' ? '▲' : g === 'down' ? '▼' : g === 'changed' ? '≠' : g === 'same' ? '=' : '');
  const tone = (v: number | null | undefined, lowerIsBetter = true) =>
    v == null || Math.abs(v) < 1 ? '' : (v < 0) === lowerIsBetter ? 'r-up' : 'r-down';
</script>

<main class="r-page">
  <a href={href.runs()} onclick={link} class="r-sub">← Runs</a>
  <h1>Compare {exps.join(' · ')}</h1>
  {#if error}
    <p class="r-err">{error}</p>
  {:else if !c}
    <p class="r-sub">Loading…</p>
  {:else}
    <p class="r-sub">Each fault and operator position that every experiment ran (valid done runs). Deltas are against {c.experiments[0]}; grades are each experiment's own graded cells.</p>
    {#if c.columns.length}
      <label class="r-sub"><input type="checkbox" bind:checked={opCols} /> show the operator's summary columns ({c.columns.length})</label>
    {/if}
    {#each c.warnings as w}<p class="r-flag" style="padding: 3px 8px">{w}</p>{/each}
    <div class="r-row" style="margin: 10px 0">
      {#each c.summary as s}
        <div class="r-card">
          <b>{s.experiment}</b> vs {c.experiments[0]}: {s.compared} faults ·
          <span class="r-up">{s.up} better</span> · <span class="r-down">{s.down} worse</span> · {s.same} same · {s.changed} changed grade mode ·
          mean Δ bad s <span class={tone(s.mean_d_bad)}>{signed(s.mean_d_bad)}</span>
        </div>
      {/each}
    </div>
    <div class="r-scroll" style="max-height: 75vh">
      <table class="r-table">
        <thead>
          <tr>
            <th rowspan="2">Fault</th>
            {#each c.experiments as x, i}<th colspan={i === 0 ? 5 + cols.length : 7 + cols.length} style="border-left: 2px solid var(--line)">{x}</th>{/each}
          </tr>
          <tr>
            {#each c.experiments as _, i}
              <th style="border-left: 2px solid var(--line)">Grade</th><th class="num">Runs</th><th class="num">Bad s</th>
              {#if i > 0}<th class="num">Δ bad</th>{/if}<th>Users ok</th>{#if i > 0}<th class="num">Δ ok</th>{/if}<th>Detected</th>
              {#each cols as k}<th>{k.replaceAll('_', ' ')}</th>{/each}
            {/each}
          </tr>
        </thead>
        <tbody>
          {#each c.rows as row}
            <tr>
              <td class="wrap">{shortFault(row.fault)} <span class="r-muted">r{row.position}</span></td>
              {#each row.cells as cell, i}
                <td style="border-left: 2px solid var(--line)">
                  {#if cell.grade}<span class="r-badge {gradeTone(cell.grade)}">{cell.grade}</span>{:else}{dash}{/if}
                  {#if i > 0 && cell.grade_change}<span class={cell.grade_change === 'up' ? 'r-up' : cell.grade_change === 'down' ? 'r-down' : 'r-muted'}> {arrow(cell.grade_change)}</span>{/if}
                </td>
                <td class="num">{cell.runs}</td>
                <td class="num">{num(cell.bad)}</td>
                {#if i > 0}<td class="num {tone(cell.d_bad)}">{signed(cell.d_bad)}</td>{/if}
                <td>{cell.recovered}/{cell.runs}{cell.recovery_sec != null ? ` · ${secs(cell.recovery_sec)}` : ''}</td>
                {#if i > 0}<td class="num {tone(cell.d_recovery)}">{signed(cell.d_recovery, ' s')}</td>{/if}
                <td>{cell.detect_known ? `${cell.detected}/${cell.detect_known}` : dash}{cell.ttd != null ? ` · ${secs(cell.ttd)}` : ''}</td>
                {#each cols as k}<td class="wrap">{cell.summary[k] ?? ''}</td>{/each}
              {/each}
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
    {#if c.only_in.length}
      <h2>Not in every experiment (not compared)</h2>
      <ul class="r-sub">{#each c.only_in as o}<li>{o.key}: {o.value || 'none valid'}</li>{/each}</ul>
    {/if}
  {/if}
</main>
