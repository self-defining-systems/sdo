<script lang="ts">
  import type { Experiment, RunRow } from '../lib/runs';
  import type { Cell } from '../lib/view';
  import { href, link, navigate } from '../lib/router.svelte';
  import { fetchExperiment } from './api';
  import { dash, gradeTone, num, secs, shortFault, when } from './fmt';

  let { exp }: { exp: string } = $props();
  let e = $state<Experiment | null>(null);
  let error = $state('');

  $effect(() => {
    fetchExperiment(exp).then(
      (x) => ((e = x), (error = '')),
      (err) => (error = String(err.message ?? err)),
    );
  });

  // Filters and sort live in the URL hash, so a link keeps them.
  const params = new URLSearchParams(location.hash.slice(1));
  let q = $state(params.get('q') ?? '');
  let status = $state(params.get('status') ?? '');
  let grade = $state(params.get('grade') ?? '');
  let validOnly = $state(params.get('valid') === '1');
  let missingOnly = $state(params.get('missing') === '1');
  let sortKey = $state(params.get('sort') ?? 'fault');
  let sortDir = $state(params.get('dir') === 'desc' ? -1 : 1);
  $effect(() => {
    const p = new URLSearchParams();
    if (q) p.set('q', q);
    if (status) p.set('status', status);
    if (grade) p.set('grade', grade);
    if (validOnly) p.set('valid', '1');
    if (missingOnly) p.set('missing', '1');
    if (sortKey !== 'fault') p.set('sort', sortKey);
    if (sortDir < 0) p.set('dir', 'desc');
    history.replaceState(null, '', location.pathname + (p.size ? '#' + p : ''));
  });

  type Col = { key: string; label: string; num?: boolean; title?: string; sort: (r: RunRow) => string | number | null };
  const yes = (v: string | undefined) => (v === 'yes' ? 2 : v === 'no' ? 1 : null);
  const base: Col[] = [
    { key: 'fault', label: 'Fault', sort: (r) => `${r.fault} ${r.sequence} ${r.position} ${r.attempt}` },
    { key: 'pos', label: 'Seq', title: 'sequence, position, attempt; seed', sort: (r) => r.sequence * 1000 + r.position * 10 + r.attempt },
    { key: 'status', label: 'Valid', sort: (r) => (r.valid ? 'a' : 'b' + r.status + (r.reason ?? '')) },
    { key: 'grade', label: 'Grade', title: "the graded cell's grade (pinned SDOBench)", sort: (r) => r.grade ?? null },
    { key: 'bad', label: 'Bad s', num: true, title: 'bad seconds: window + added + tail (record)', sort: (r) => r.bad ?? null },
    { key: 'noop', label: 'Noop', num: true, title: 'noop mean bad seconds (graded cell)', sort: (r) => r.noop_bad ?? null },
    { key: 'best', label: 'Best-fix', num: true, title: 'best-fix mean bad seconds (graded cell)', sort: (r) => r.best_bad ?? null },
    { key: 'lost', label: 'Lost', num: true, title: 'lost writes', sort: (r) => r.lost ?? null },
    { key: 'recovery', label: 'Users ok', num: true, title: 'time to user recovery after the inject', sort: (r) => r.recovery_sec ?? (r.recovered === false ? 1e9 : null) },
    { key: 'detected', label: 'Detected', title: 'detected, time to detect', sort: (r) => (yes(r.detected) ?? -1) * 1e6 - (r.detect_sec ?? 0) },
    { key: 'localized', label: 'Localized', sort: (r) => (yes(r.localized) ?? -1) * 1e6 - (r.local_sec ?? 0) },
    { key: 'diagnosed', label: 'Diagnosed', sort: (r) => (yes(r.diagnosed) ?? -1) * 1e6 - (r.diag_sec ?? 0) },
    { key: 'first', label: 'First action', title: 'first action: target, time, right component', sort: (r) => r.first_sec ?? null },
    { key: 'actions', label: 'Actions', num: true, sort: (r) => r.actions ?? null },
    { key: 'thrash', label: 'Thrash', sort: (r) => (r.thrash == null ? null : r.thrash ? 1 : 0) },
    { key: 'flags', label: 'Flags', sort: (r) => r.facts.length + r.cell_flags.length },
    { key: 'transcripts', label: 'Transcripts', title: 'operator transcript coverage: rollouts, incidents missing one', sort: (r) => (r.transcripts ? r.transcripts.missing.length * 1000 - r.transcripts.rollouts : null) },
  ];
  const cols = $derived<Col[]>([
    ...base,
    ...(e?.columns ?? []).map((k) => ({
      key: 'op:' + k,
      label: k.replaceAll('_', ' '),
      title: "the operator's own summary value (view.json)",
      sort: (r: RunRow) => {
        const c = r.summary[k];
        return c == null ? null : (c.num ?? (c.bool == null ? c.text : c.bool ? 1 : 0));
      },
    })),
  ]);

  const grades = $derived([...new Set((e?.runs ?? []).map((r) => r.grade).filter(Boolean))] as string[]);
  const rows = $derived.by(() => {
    if (!e) return [];
    const needle = q.toLowerCase();
    const col = cols.find((c) => c.key === sortKey) ?? cols[0];
    return e.runs
      .filter((r) => !status || r.status === status)
      .filter((r) => !grade || r.grade === grade)
      .filter((r) => !validOnly || r.valid)
      .filter((r) => !missingOnly || (r.transcripts?.missing.length ?? 0) > 0)
      .filter((r) => !needle || `${r.id} ${r.fault} ${r.reason ?? ''} ${r.grade ?? ''} ${r.lane ?? ''}`.toLowerCase().includes(needle))
      .slice()
      .sort((a, b) => {
        const x = col.sort(a);
        const y = col.sort(b);
        if (x === y) return 0;
        if (x === null) return 1;
        if (y === null) return -1;
        return (x < y ? -1 : 1) * sortDir;
      });
  });

  function sortBy(k: string) {
    if (sortKey === k) sortDir = -sortDir;
    else (sortKey = k), (sortDir = 1);
  }
  function stage(v: string | undefined, s: number | null | undefined) {
    if (!v) return dash;
    return v === 'yes' ? `yes · ${secs(s)}` : v;
  }
  function cell(c: Cell | undefined) {
    return c ? c.text : '';
  }
</script>

<main class="r-page">
  <a href={href.runs()} onclick={link} class="r-sub">← Runs</a>
  {#if error}
    <h1>{exp}</h1>
    <p class="r-err">{error}</p>
  {:else if !e}
    <p class="r-sub">Loading {exp}…</p>
  {:else}
    <div class="r-row">
      <h1>{exp}</h1>
      <span class="r-badge">{e.status.state}</span>
      <span class="r-sub">{e.status.done} done · {e.status.invalid} invalid · {e.status.running} running · {e.status.queued} queued</span>
    </div>
    <details class="r-card" style="margin: 10px 0">
      <summary class="r-sub">Spec and grading</summary>
      <dl class="r-kv" style="margin-top: 8px">
        {#each e.spec as kv}<dt>{kv.key}</dt><dd>{kv.value}</dd>{/each}
        <dt>graded</dt>
        <dd>
          {#if e.graded.present}
            at {when(e.graded.at)}{e.graded.sdobench ? ` with SDOBench ${e.graded.sdobench}` : ''};
            references: {e.graded.with.length ? e.graded.with.join(', ') : 'none named'}
          {:else}not graded{/if}
          {#if e.graded.note}<span class="r-muted"> ({e.graded.note})</span>{/if}
        </dd>
      </dl>
    </details>
    {#if e.graded.runs_since > 0}
      <p class="r-flag" style="padding: 4px 8px">{e.graded.runs_since} runs done since the grades: run <code>sdobench-bench results {exp}</code> to grade them.</p>
    {:else if !e.graded.present}
      <p class="r-flag" style="padding: 4px 8px">Not graded: grades and lifecycle stages appear after <code>sdobench-bench results {exp} --with NOOP_EXP [BEST_FIX_EXP]</code>.</p>
    {/if}

    {#if e.cells.length}
      <h2>Grades per fault</h2>
      <div class="r-scroll">
        <table class="r-table">
          <thead><tr><th>Fault</th><th>Operator</th><th>Grade</th><th class="num">Runs</th><th class="num">Bad s</th><th class="num">Noop</th><th class="num">Best-fix</th><th>Flags</th></tr></thead>
          <tbody>
            {#each e.cells as c}
              <tr>
                <td class="wrap">{shortFault(c.fault)}</td><td>{c.operator}</td>
                <td><span class="r-badge {gradeTone(c.grade)}">{c.grade}</span></td>
                <td class="num">{c.runs}</td><td class="num">{num(c.bad)}</td><td class="num">{num(c.noop_bad)}</td><td class="num">{num(c.best_bad)}</td>
                <td class="wrap">{#each c.flags as f}<span class="r-flag">{f}</span>{/each}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}

    <h2>Runs</h2>
    <div class="r-filters">
      <input type="search" placeholder="Filter by fault, run, reason, grade, lane" bind:value={q} />
      <label>Status <select bind:value={status}><option value="">all</option><option>done</option><option>invalid</option><option>dropped</option></select></label>
      <label>Grade <select bind:value={grade}><option value="">all</option>{#each grades as g}<option>{g}</option>{/each}</select></label>
      <label><input type="checkbox" bind:checked={validOnly} /> valid only</label>
      <label><input type="checkbox" bind:checked={missingOnly} /> transcripts missing</label>
      <span class="r-sub">{rows.length} of {e.runs.length} runs</span>
    </div>
    <div class="r-scroll" style="max-height: 75vh">
      <table class="r-table">
        <thead>
          <tr>
            {#each cols as c (c.key)}
              <th class="sort" class:num={c.num} title={c.title} onclick={() => sortBy(c.key)}>
                {c.label}{sortKey === c.key ? (sortDir > 0 ? ' ▲' : ' ▼') : ''}
              </th>
            {/each}
          </tr>
        </thead>
        <tbody>
          {#each rows as r (r.id)}
            <tr class="r-click" onclick={(ev) => { if (!(ev.target as HTMLElement).closest('a')) navigate(href.run(exp, r.id)); }}>
              {#each cols as c (c.key)}
                {#if c.key === 'fault'}
                  <td class="wrap"><a href={href.run(exp, r.id)} onclick={link}>{shortFault(r.fault)}</a></td>
                {:else if c.key === 'pos'}
                  <td title={r.id}>q{r.sequence} r{r.position} a{r.attempt} <span class="r-muted">s{r.seed}</span></td>
                {:else if c.key === 'status'}
                  <td class="wrap">
                    {#if r.valid}<span class="r-badge good">valid</span>
                    {:else}<span class="r-badge bad">{r.status === 'done' ? 'invalid' : r.status}</span>{/if}
                    {#if r.reason}<div class="r-muted" style="font-size: 11.5px">{r.reason}</div>{/if}
                  </td>
                {:else if c.key === 'grade'}
                  <td>{#if r.grade}<span class="r-badge {gradeTone(r.grade)}">{r.grade}</span>{:else}{dash}{/if}</td>
                {:else if c.key === 'bad'}<td class="num">{num(r.bad)}</td>
                {:else if c.key === 'noop'}<td class="num">{num(r.noop_bad)}</td>
                {:else if c.key === 'best'}<td class="num">{num(r.best_bad)}</td>
                {:else if c.key === 'lost'}<td class="num">{num(r.lost)}</td>
                {:else if c.key === 'recovery'}
                  <td class="num">{r.recovery_sec != null ? secs(r.recovery_sec) : r.recovered === false ? 'not in window' : dash}</td>
                {:else if c.key === 'detected'}<td title="lifecycle: {r.life}">{r.life === 'ambiguous' ? 'ambiguous' : stage(r.detected, r.detect_sec)}</td>
                {:else if c.key === 'localized'}<td>{stage(r.localized, r.local_sec)}</td>
                {:else if c.key === 'diagnosed'}<td>{stage(r.diagnosed, r.diag_sec)}</td>
                {:else if c.key === 'first'}
                  <td>
                    {#if r.first_target}{r.first_target} · {secs(r.first_sec)}
                      <span class={r.right_target === 'yes' ? 'r-up' : r.right_target === 'no' ? 'r-down' : 'r-muted'}>
                        {r.right_target === 'yes' ? '✓ right' : r.right_target === 'no' ? '✗ wrong' : ''}</span>
                    {:else}{dash}{/if}
                  </td>
                {:else if c.key === 'actions'}<td class="num">{num(r.actions)}</td>
                {:else if c.key === 'thrash'}<td>{r.thrash == null ? dash : r.thrash ? 'yes' : 'no'}</td>
                {:else if c.key === 'flags'}
                  <td class="wrap">
                    {#each r.facts as f}<span class="r-flag bad" title="this run">{f}</span>{/each}
                    {#each r.cell_flags as f}<span class="r-flag" title="the graded cell (all runs of this fault and position)">{f}</span>{/each}
                  </td>
                {:else if c.key === 'transcripts'}
                  <td>
                    {#if r.transcripts}
                      {r.transcripts.rollouts} rollouts
                      {#if r.transcripts.missing.length}<span class="r-flag bad">{r.transcripts.missing.length} missing</span>{/if}
                    {:else}{dash}{/if}
                  </td>
                {:else}
                  <td class="wrap">{cell(r.summary[c.key.slice(3)])}</td>
                {/if}
              {/each}
            </tr>
          {/each}
        </tbody>
      </table>
    </div>

    {#if e.gates.length}
      <h2>Failed gates and build checks</h2>
      <div class="r-scroll">
        <table class="r-table">
          <thead><tr><th>At</th><th>Lane</th><th>Where</th><th>Run</th><th>Alarm</th><th>Reasons</th></tr></thead>
          <tbody>
            {#each e.gates as g}
              <tr><td>{when(g.at)}</td><td>{g.lane}</td><td>{g.where}</td><td>{g.run ?? ''}</td><td>{g.alarm ? 'yes' : ''}</td>
                <td class="wrap">{g.reasons.join('; ')}</td></tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  {/if}
</main>
