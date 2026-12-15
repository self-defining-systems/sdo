<script lang="ts">
  import type { Problem, View } from '../lib/view';
  import { fileURL } from './api';
  import TranscriptView from './TranscriptView.svelte';

  // The operator's own panels (view.json), in its order. Tables and
  // transcripts only; a broken panel is a box saying why.
  let { exp, run, view, problems, onfile }: { exp: string; run: string; view: View; problems: Problem[]; onfile: (path: string) => void } = $props();
  let shown = $state(new Set<number>([0]));
  function toggle(i: number) {
    const s = new Set(shown);
    if (s.has(i)) s.delete(i);
    else s.add(i);
    shown = s;
  }
</script>

{#each view.panels as p, i}
  <section class="r-card panel">
    <button class="head" onclick={() => toggle(i)} aria-expanded={shown.has(i)}>
      <span>{shown.has(i) ? '▾' : '▸'}</span> <b>{p.title}</b> <span class="r-sub">{p.type === 'table' ? `${p.rows?.length ?? 0} rows` : p.type}</span>
    </button>
    {#if shown.has(i)}
      {#if p.type === 'error'}
        <p class="r-err">This panel broke the view contract: {p.error}</p>
      {:else if p.type === 'table'}
        <div class="r-scroll" style="max-height: 50vh">
          <table class="r-table">
            <thead><tr>{#each p.columns ?? [] as c}<th>{c}</th>{/each}</tr></thead>
            <tbody>
              {#each p.rows ?? [] as row}
                <tr>
                  {#each row as c}
                    <td class={c.num != null ? 'num' : 'wrap'}>
                      {#if c.file}<a href={fileURL(exp, run, 'operator/' + c.file)} onclick={(e) => (e.preventDefault(), onfile('operator/' + c.file!))}>{c.text}</a>
                      {:else}{c.text}{/if}
                    </td>
                  {/each}
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {:else if p.type === 'transcript' && p.file}
        <TranscriptView {exp} {run} file={p.file} />
      {/if}
    {/if}
  </section>
{/each}
{#if problems.length}
  <details class="r-card panel">
    <summary class="r-err">{problems.length} problems in the operator's view.json</summary>
    <ul>{#each problems as pr}<li><code>{pr.where}</code>: {pr.why}</li>{/each}</ul>
  </details>
{/if}

<style>
  .panel {
    margin: 8px 0;
  }
  .head {
    all: unset;
    cursor: pointer;
    display: flex;
    gap: 6px;
    align-items: baseline;
    width: 100%;
    margin-bottom: 4px;
  }
</style>
