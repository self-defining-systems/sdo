<script lang="ts">
  import type { RunList } from '../lib/runs';
  import { toHash } from '../lib/hash';
  import { href, link, navigate } from '../lib/router.svelte';
  import { fetchRunList } from './api';
  import { dash, gradeTone, num, shortFault, when } from './fmt';

  // The runs of one catalog fault (?fault=ID) or template (?template=NAME) of an app,
  // across the experiments of the bench root. Linked from the catalog's details panel.
  const q = new URLSearchParams(location.search);
  const app = q.get('app') ?? '';
  const fault = q.get('fault') ?? '';
  const template = q.get('template') ?? '';
  const name = fault || template;

  let list = $state<RunList | null>(null);
  let error = $state('');
  $effect(() => {
    if (!app || !name) {
      error = 'This page needs ?app= and ?fault= or ?template=.';
      return;
    }
    fetchRunList(app, fault ? { fault } : { template }).then(
      (l) => ((list = l), (error = '')),
      (e) => (error = String(e.message ?? e)),
    );
  });
  const catalogHref = $derived(app ? href.catalog(app) + toHash(fault ? { kind: 'fault', id: fault } : { kind: 'template', id: template }) : '');
</script>

<main class="r-page">
  <a href={href.runs()} onclick={link} class="r-sub">← Runs</a>
  <h1>Runs of {fault ? 'fault' : 'template'} {fault ? shortFault(fault) : template}</h1>
  <p class="r-sub">
    {app} · <span class="mono">{name}</span>
    {#if catalogHref}· <a href={catalogHref} onclick={link}>Catalog entry, why this happens</a>{/if}
  </p>
  {#if error}
    <p class="r-err">{error}</p>
  {:else if !list}
    <p class="r-sub">Loading…</p>
  {:else if list.runs.length === 0}
    <p class="r-sub">No runs of this {fault ? 'fault' : 'template'} in the bench root.</p>
  {:else}
    <div class="r-scroll">
      <table class="r-table">
        <thead>
          <tr><th>Experiment</th><th>Run</th>{#if template}<th>Fault</th>{/if}<th>Operator</th><th>Valid</th><th>Grade</th><th class="num">Bad s</th><th>Started</th></tr>
        </thead>
        <tbody>
          {#each list.runs as r (r.experiment + '/' + r.run.id)}
            <tr class="r-click" onclick={(ev) => { if (!(ev.target as HTMLElement).closest('a')) navigate(href.run(r.experiment, r.run.id)); }}>
              <td><a href={href.experiment(r.experiment)} onclick={link}>{r.experiment}</a></td>
              <td><a href={href.run(r.experiment, r.run.id)} onclick={link}>{r.run.id}</a></td>
              {#if template}<td class="wrap">{shortFault(r.run.fault)}</td>{/if}
              <td>{r.run.operator}</td>
              <td>{#if r.run.valid}<span class="r-badge good">valid</span>{:else}<span class="r-badge bad">{r.run.status === 'done' ? 'invalid' : r.run.status}</span>{/if}</td>
              <td>{#if r.run.grade}<span class="r-badge {gradeTone(r.run.grade)}">{r.run.grade}</span>{:else}{dash}{/if}</td>
              <td class="num">{num(r.run.bad)}</td>
              <td>{when(r.run.started)}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}
</main>

<style>
  .mono {
    font-family: ui-monospace, monospace;
    font-size: 12px;
  }
</style>
