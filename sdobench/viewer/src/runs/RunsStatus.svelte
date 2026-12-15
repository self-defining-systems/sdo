<script lang="ts">
  import type { ExpStatus, HostRow, LaneRow, Status } from '../lib/runs';
  import { href, link, navigate } from '../lib/router.svelte';
  import { fetchStatus, NoBench, watchStatus } from './api';
  import { ago, bytes, dash, shortFault } from './fmt';

  let st = $state<Status | null>(null);
  let error = $state('');
  let noBench = $state(false);
  let live = $state(false);
  let now = $state(Date.now());
  let picked: string[] = $state([]);

  $effect(() => {
    let stop = () => {};
    fetchStatus().then(
      (s) => {
        st = s;
        stop = watchStatus(
          (s) => ((st = s), (error = '')),
          (l) => (live = l),
        );
      },
      (e) => {
        if (e instanceof NoBench) noBench = true;
        else error = String(e.message ?? e);
      },
    );
    const t = setInterval(() => (now = Date.now()), 1000);
    return () => {
      stop();
      clearInterval(t);
    };
  });

  function stateTone(s: string): string {
    if (s === 'active') return 'live';
    if (s === 'paused') return 'warn';
    if (s === 'removed' || s === 'removing') return 'bad';
    return '';
  }
  function laneTone(l: LaneRow): string {
    if (l.display === 'down') return 'bad';
    if (l.display === 'idle') return '';
    if (['gating', 'in run', 'undoing'].includes(l.display)) return 'live';
    return 'warn';
  }
  function total(e: ExpStatus) {
    return Math.max(1, e.done + e.invalid + e.dropped + e.running + e.queued);
  }
  function seg(e: ExpStatus) {
    const t = total(e);
    let x = 0;
    const out: { left: number; width: number; color: string; label: string }[] = [];
    for (const [n, color, label] of [
      [e.done, '#2b8a3e', 'done'],
      [e.invalid, 'var(--cause)', 'invalid'],
      [e.running, 'var(--accent)', 'running'],
      [e.dropped, 'var(--muted)', 'dropped'],
    ] as [number, string, string][]) {
      if (n > 0) out.push({ left: (x / t) * 100, width: (n / t) * 100, color, label });
      x += n;
    }
    return out;
  }
  function pct(a: number, b: number) {
    return Math.max(0, Math.min(100, (a / Math.max(b, 1e-9)) * 100));
  }
  function diskTone(h: HostRow): string {
    if (h.free == null) return 'var(--muted)';
    if (h.min_free != null && h.free < h.min_free) return 'var(--cause)';
    return '#2b8a3e';
  }
  function toggle(name: string) {
    picked = picked.includes(name) ? picked.filter((p) => p !== name) : [...picked, name];
  }
</script>

<main class="r-page">
  {#if noBench}
    <h1>Runs</h1>
    <p class="r-sub">No experiment results found. Run experiments with sdobench-bench, or start with --bench DIR.</p>
    <div class="r-card">
      <p>The viewer reads, in order: <code>--bench DIR</code>, <code>$SDOBENCH_BENCH_ROOT</code>, the root a running <code>sdobench-bench serve</code> recorded.</p>
      <pre class="r-pre">sdobench view --bench /path/to/bench-root
export SDOBENCH_BENCH_ROOT=/path/to/bench-root</pre>
    </div>
  {:else if error && !st}
    <h1>Runs</h1>
    <p class="r-err">{error}</p>
  {:else if !st}
    <p class="r-sub">Loading…</p>
  {:else}
    <div class="r-row">
      <h1>Experiments</h1>
      <span class="r-badge {live ? 'live' : ''}" title="Updates are pushed by the server when a status file changes">
        {live ? '● live' : '○ reconnecting'}
      </span>
      <span class="r-sub">{st.root} · read {ago(st.at, now)}</span>
      <span style="flex: 1"></span>
      <button class="r-btn primary" disabled={picked.length < 2} onclick={() => navigate(href.compare(picked))}>
        Compare {picked.length >= 2 ? picked.length : ''} selected
      </button>
    </div>
    {#if st.experiments.length === 0}
      <p class="r-sub">No experiment has been added to this root yet (<code>sdobench-bench add SPEC</code>).</p>
    {:else}
      <div class="r-scroll">
        <table class="r-table">
          <thead>
            <tr>
              <th title="Select two or more to compare"></th>
              <th>Experiment</th><th>App</th><th>Operator</th><th>State</th><th>Progress</th>
              <th class="num">Done</th><th class="num">Invalid</th><th class="num">Running</th><th class="num">Queued</th>
              <th class="num">Dropped</th><th>Invalid reasons</th>
            </tr>
          </thead>
          <tbody>
            {#each st.experiments as e (e.name)}
              <tr>
                <td><input type="checkbox" checked={picked.includes(e.name)} onchange={() => toggle(e.name)} aria-label="Compare {e.name}" /></td>
                <td><a href={href.experiment(e.name)} onclick={link}>{e.name}</a>
                  {#if e.spec_error}<div class="r-err" style="font-size: 11.5px">{e.spec_error}</div>{/if}
                  {#if e.error}<div class="r-err" style="font-size: 11.5px">{e.error}</div>{/if}</td>
                <td>{e.app.replace(/^examples\//, '')}</td>
                <td>{e.operator}</td>
                <td><span class="r-badge {stateTone(e.state)}">{e.state}{e.wave && e.state === 'active' ? ` · wave ${e.wave}` : ''}</span></td>
                <td style="min-width: 160px">
                  <div class="r-bar" title="{e.done} done, {e.invalid} invalid, {e.running} running, {e.queued} queued, {e.dropped} dropped">
                    {#each seg(e) as s}<span style="left: {s.left}%; width: {s.width}%; background: {s.color}"></span>{/each}
                  </div>
                  <div class="r-sub" style="font-size: 11px">{e.done + e.invalid} of {total(e)} ended</div>
                </td>
                <td class="num">{e.done}</td><td class="num">{e.invalid}</td><td class="num">{e.running}</td>
                <td class="num">{e.queued}</td><td class="num">{e.dropped}</td>
                <td class="wrap">{e.reasons.join(', ') || ''}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}

    <h2>Hosts</h2>
    <div class="r-scroll">
      <table class="r-table">
        <thead>
          <tr><th>Host</th><th class="num">Lanes busy</th><th class="num">Builds</th><th>Load (5 min)</th><th>Free disk</th><th>Last probe</th><th>In-flight markers</th><th>Error</th></tr>
        </thead>
        <tbody>
          {#each st.hosts as h (h.name)}
            <tr>
              <td>{h.name}</td>
              <td class="num">{h.busy}/{h.lanes}</td>
              <td class="num">{h.builds}/{h.max_builds}</td>
              <td>
                <div class="r-row" style="gap: 6px">
                  <div class="r-bar" style="min-width: 90px"><span style="left: 0; width: {pct(h.load5, h.max_load5)}%; background: {h.load5 > h.max_load5 ? 'var(--cause)' : 'var(--accent)'}"></span></div>
                  {h.load5.toFixed(0)}/{h.max_load5.toFixed(0)}
                </div>
              </td>
              <td>
                {#if h.free == null}<span class="r-muted" title="the host's probe reported no free space (an older binary)">unknown</span>
                {:else}
                  <span style="color: {diskTone(h)}">{bytes(h.free)}</span>
                  {#if h.min_free != null}<span class="r-muted"> (floor {bytes(h.min_free)})</span>{/if}
                {/if}
              </td>
              <td>{ago(h.at, now)}</td>
              <td class="wrap">{h.inflight.join(', ') || dash}</td>
              <td class="wrap r-err">{h.error ?? ''}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>

    <h2>Lanes</h2>
    {#if st.lanes.length === 0}
      <p class="r-sub">No lane file yet.</p>
    {:else}
      <div class="r-scroll">
        <table class="r-table">
          <thead>
            <tr><th>Lane</th><th>Doing</th><th>Since</th><th>Experiment</th><th>Fault</th><th>Run</th><th>Step</th><th>Reason</th></tr>
          </thead>
          <tbody>
            {#each st.lanes as l (l.host + l.lane)}
              <tr>
                <td>{l.host}/{l.lane}</td>
                <td>
                  <span class="r-badge {laneTone(l)}" title="bench state {l.state}{l.phase ? `, step phase ${l.phase}` : ''}">{l.display}</span>
                  {#if l.phase && l.display !== 'in run' && l.state !== 'running'}<span class="r-muted"> {l.phase}</span>{/if}
                </td>
                <td>{ago(l.phase_since || l.step_since || l.since, now)}</td>
                <td>{#if l.experiment}<a href={href.experiment(l.experiment)} onclick={link}>{l.experiment}</a>{/if}</td>
                <td class="wrap">{l.fault ? shortFault(l.fault) : ''}{l.sequence ? ` · q${l.sequence}` : ''}</td>
                <td>{#if l.position}r{l.position} a{l.attempt}{/if}</td>
                <td>{l.step ?? ''}{l.step_since ? ` · ${ago(l.step_since, now)}` : ''}</td>
                <td class="wrap">{l.gone ? 'cluster deleted. ' : ''}{l.reason ?? ''}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
      <p class="r-sub">Phases are the manager's last pass (at most one pass, about 10 s, old).</p>
    {/if}
  {/if}
</main>
