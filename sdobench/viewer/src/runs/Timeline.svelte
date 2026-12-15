<script lang="ts">
  import type { Timeline } from '../lib/runs';
  import { clock, secs } from './fmt';

  // One run on one clock: phases shaded, users per second, what sdobench saw
  // change, what the operator said, the operator's own events (its view).
  let { t, onpick }: { t: Timeline; onpick: (component: string | null, label: string) => void } = $props();

  // The SVG is drawn at its real pixel width (1 unit = 1 px), so the font sizes
  // below are the sizes on screen; a fixed viewBox would shrink them with the page.
  let width = $state(1000);
  const W = $derived(Math.max(640, Math.round(width)));
  const left = 196;
  const right = 16;
  const CH = 7.6; // average glyph width at the 13px label size, to fit a label into its room
  // fit shortens text to the room (px) it has, with an ellipsis; '' when not even a few letters fit.
  const fit = (text: string, room: number) => {
    const n = Math.floor(room / CH);
    if (text.length <= n) return text;
    return n >= 5 ? text.slice(0, n - 1) + '…' : '';
  };
  const ms = (iso: string) => Date.parse(iso);
  const t0 = $derived(ms(t.start));
  const t1 = $derived(Math.max(ms(t.end), t0 + 1000));
  const x = (iso: string) => left + ((ms(iso) - t0) / (t1 - t0)) * (W - left - right);
  const mark = (name: string) => t.marks.find((m) => m.name === name)?.at;
  const inject = $derived(mark('inject'));
  const rel = (iso: string) => (inject ? secs((ms(iso) - ms(inject)) / 1000) : clock(iso));

  type Lane = { key: string; label: string; h: number };
  const opLanes = $derived([...new Set(t.events.map((e) => e.lane))]);
  const lanes = $derived<Lane[]>([
    { key: 'users', label: 'users (failed / s)', h: 84 },
    { key: 'actions', label: t.folded ? 'changes seen (actions)' : 'changes seen (raw)', h: 34 },
    { key: 'said', label: 'operator said', h: 34 },
    ...opLanes.map((l) => ({ key: 'ev:' + l, label: l, h: 30 })),
  ]);
  const tops = $derived.by(() => {
    const out: Record<string, number> = {};
    let y = 32;
    for (const l of lanes) {
      out[l.key] = y;
      y += l.h + 8;
    }
    out.end = y;
    return out;
  });
  const H = $derived(tops.end + 14);

  const phases = $derived.by(() => {
    const p: { from: string; to: string; label: string; fill: string }[] = [];
    const g = mark('gate passed');
    const we = mark('window end');
    const un = mark('undo');
    const ud = mark('undone');
    const te = mark('tail end');
    if (inject && we) p.push({ from: inject, to: we, label: 'window', fill: 'var(--cause-bg)' });
    if (un && ud) p.push({ from: un, to: ud, label: 'undo', fill: 'var(--decoy-bg)' });
    if (ud && te) p.push({ from: ud, to: te, label: 'tail', fill: 'var(--hit-bg)' });
    if (g && inject && ms(g) < ms(inject)) p.push({ from: g, to: inject, label: 'gate', fill: 'var(--chip)' });
    return p;
  });

  const bars = $derived.by(() => {
    const u = t.users;
    if (!u) return [];
    const s = ms(u.start);
    const max = Math.max(1, ...u.failed);
    const out: { x: number; w: number; h: number; bad: boolean; tip: string }[] = [];
    const w = Math.max(1, ((1000 / (t1 - t0)) * (W - left - right)) - 0.3);
    u.total.forEach((n, i) => {
      const at = new Date(s + i * 1000).toISOString();
      const f = u.failed[i];
      if (n === 0 && !u.bad[i]) return;
      out.push({ x: x(at), w, h: Math.max(u.bad[i] ? 3 : 1, (f / max) * 76), bad: !!u.bad[i], tip: `${rel(at)}: ${f} of ${n} failed${u.bad[i] ? ' (bad second)' : ''}` });
    });
    return out;
  });
  // Labels beside the events and the operator's statements: each as long as the
  // room before the next one in its lane allows. The tooltip has the full text.
  const evLabels = $derived.by(() => {
    const out = new Map<object, string>();
    for (const lane of opLanes) {
      const es = t.events.filter((e) => e.lane === lane).sort((a, b) => ms(a.at) - ms(b.at));
      es.forEach((e, i) => {
        const from = (e.end ? x(e.end) : x(e.at)) + 9;
        const next = es[i + 1] ? x(es[i + 1].at) : W - right;
        out.set(e, fit(e.text, next - from - 8));
      });
    }
    return out;
  });
  const saidLabels = $derived.by(() => {
    const out = new Map<object, string>();
    const ss = [...t.statements].sort((a, b) => ms(a.seen) - ms(b.seen));
    ss.forEach((st, i) => {
      const next = ss[i + 1] ? x(ss[i + 1].seen) : W - right;
      out.set(st, fit(st.summary ?? st.event ?? '', next - x(st.seen) - 20));
    });
    return out;
  });
  const lineMarks = ['inject', 'first bad', 'recovered', 'undo', 'settled'];
  const lineColor: Record<string, string> = { inject: 'var(--cause)', 'first bad': 'var(--cause)', recovered: '#2b8a3e', undo: 'var(--decoy)', settled: 'var(--muted)' };

  let tip = $state<{ x: number; y: number; text: string } | null>(null);
  function show(ev: MouseEvent, text: string) {
    const r = (ev.currentTarget as SVGElement).ownerSVGElement!.getBoundingClientRect();
    tip = { x: ev.clientX - r.left + 10, y: ev.clientY - r.top + 10, text };
  }
  const ticks = $derived.by(() => {
    const span = (t1 - t0) / 1000;
    const step = [10, 30, 60, 120, 300, 600, 1200, 1800, 3600].find((s) => span / s <= 10) ?? 7200;
    const base = inject ? ms(inject) : t0;
    const out: { x: number; label: string }[] = [];
    for (let s = Math.ceil((t0 - base) / 1000 / step) * step; base + s * 1000 <= t1; s += step) {
      out.push({ x: x(new Date(base + s * 1000).toISOString()), label: inject ? (s >= 0 ? '+' : '') + secs(s) : clock(new Date(base + s * 1000).toISOString()) });
    }
    return out;
  });
</script>

<div class="tl" bind:clientWidth={width}>
  <svg viewBox="0 0 {W} {H}" width={W} height={H} role="img" aria-label="Run timeline">
    {#each phases as p}
      <rect x={x(p.from)} y="20" width={Math.max(1, x(p.to) - x(p.from))} height={H - 36} fill={p.fill} opacity="0.55" />
      <text x={x(p.from) + 4} y="16" class="ph">{p.label}</text>
    {/each}
    {#each ticks as tk}
      <line x1={tk.x} x2={tk.x} y1="20" y2={H - 16} class="grid" />
      <text x={tk.x} y={H - 2} class="tick">{tk.label}</text>
    {/each}
    {#each lanes as l}
      <text x="4" y={tops[l.key] + l.h / 2 + 5} class="lane"><title>{l.label}</title>{fit(l.label, left - 12)}</text>
      <line x1={left} x2={W - right} y1={tops[l.key] + l.h} y2={tops[l.key] + l.h} class="base" />
    {/each}

    {#if !t.users}
      <text x={left + 6} y={tops.users + 66} class="none">no per-second series in this record (older SDOBench)</text>
    {/if}
    {#each bars as b}
      <rect role="presentation" x={b.x} y={tops.users + 84 - b.h} width={b.w} height={b.h} fill={b.bad ? 'var(--cause)' : 'var(--edge)'}
        onmouseenter={(ev) => show(ev, b.tip)} onmouseleave={() => (tip = null)} />
    {/each}

    {#if !t.observed}
      <text x={left + 6} y={tops.actions + 22} class="none">namespace not observed</text>
    {/if}
    {#each t.actions as a}
      <g role="button" tabindex="0" class="pick" onclick={() => onpick(a.target, `${a.op} ${a.object}`)}
        onkeydown={(ev) => ev.key === 'Enter' && onpick(a.target, a.op)}
        onmouseenter={(ev) => show(ev, `${rel(a.at)} ${a.op} ${a.object}${a.revert ? ' (put back an earlier state)' : ''}${a.churn ? ' (background churn)' : ''}`)}
        onmouseleave={() => (tip = null)}>
        <rect x={x(a.at) - 4} y={tops.actions + 7} width="8" height="20" rx="2"
          fill={a.churn ? 'var(--chip)' : a.revert ? 'var(--decoy)' : 'var(--accent)'} />
      </g>
    {/each}

    {#each t.statements as s}
      <g role="button" tabindex="0" class="pick" onclick={() => onpick(s.component ?? null, s.summary ?? s.event ?? '')}
        onkeydown={(ev) => ev.key === 'Enter' && onpick(s.component ?? null, '')}
        onmouseenter={(ev) => show(ev, `first seen ${rel(s.seen)} (${s.source}${s.event ? ': ' + s.event : ''})${s.claimed ? `\nclaimed ${rel(s.claimed)}` : ''}${s.component ? `\ncause: ${s.component} / ${s.mechanism ?? ''}` : ''}${s.reach ? `\nreach: ${s.reach}` : ''}${s.summary ? `\n${s.summary}` : ''}`)}
        onmouseleave={() => (tip = null)}>
        <path d="M {x(s.seen)} {tops.said + 7} l 8 10 l -8 10 l -8 -10 z" fill="var(--journey)" />
        <text x={x(s.seen) + 12} y={tops.said + 22} class="ev">{saidLabels.get(s) ?? ''}</text>
      </g>
    {/each}

    {#each t.events as e}
      {@const y = tops['ev:' + e.lane]}
      <g role="button" tabindex="0" class="pick" onclick={() => onpick(e.component ?? null, e.text)}
        onkeydown={(ev) => ev.key === 'Enter' && onpick(e.component ?? null, e.text)}
        onmouseenter={(ev) => show(ev, `${rel(e.at)}${e.end ? ' to ' + rel(e.end) : ''}\n${e.text}${e.component ? `\n${e.component}` : ''}`)}
        onmouseleave={() => (tip = null)}>
        {#if e.end}
          <rect x={x(e.at)} y={y + 6} width={Math.max(4, x(e.end) - x(e.at))} height="18" rx="3" fill="var(--hit)" opacity="0.8" />
        {:else}
          <circle cx={x(e.at)} cy={y + 15} r="6" fill="var(--hit)" />
        {/if}
        <text x={(e.end ? x(e.end) : x(e.at)) + 9} y={y + 20} class="ev">{evLabels.get(e) ?? ''}</text>
      </g>
    {/each}

    {#each t.marks.filter((m) => lineMarks.includes(m.name)) as m, i}
      <line x1={x(m.at)} x2={x(m.at)} y1="20" y2={H - 16} stroke={lineColor[m.name]} stroke-width="1.5" stroke-dasharray={m.name === 'inject' ? '' : '4 3'} />
      <text x={x(m.at) > W - 110 ? x(m.at) - 4 : x(m.at) + 4} y={tops.users + 14 + (i % 3) * 16} class="mk" fill={lineColor[m.name]} text-anchor={x(m.at) > W - 110 ? 'end' : 'start'}>{m.name}</text>
    {/each}
  </svg>
  {#if tip}<div class="tip" style="left: {tip.x}px; top: {tip.y}px">{tip.text}</div>{/if}
</div>

<style>
  .tl {
    position: relative;
    min-width: 0;
  }
  svg {
    display: block;
    font-family: system-ui, sans-serif;
  }
  .lane {
    font-size: 13px;
    fill: var(--muted);
  }
  .ev {
    font-size: 13px;
    fill: var(--text);
    pointer-events: none;
  }
  .ph {
    font-size: 13px;
    fill: var(--muted);
  }
  .tick {
    font-size: 12px;
    fill: var(--muted);
    text-anchor: middle;
  }
  .mk {
    font-size: 13px;
    font-weight: 600;
    paint-order: stroke;
    stroke: var(--surface);
    stroke-width: 3px;
  }
  .none {
    font-size: 13px;
    fill: var(--muted);
    font-style: italic;
  }
  .grid {
    stroke: var(--line);
  }
  .base {
    stroke: var(--line);
  }
  .pick {
    cursor: pointer;
    outline: none;
  }
  .tip {
    position: absolute;
    pointer-events: none;
    white-space: pre-wrap;
    max-width: 380px;
    background: var(--surface);
    border: 1px solid var(--line);
    border-radius: 6px;
    padding: 6px 8px;
    font-size: 13px;
    box-shadow: 0 4px 14px rgb(0 0 0 / 0.15);
    z-index: 5;
  }
</style>
