<script lang="ts">
  import type { Entry, Transcript } from '../lib/view';
  import { fetchTranscript } from './api';
  import { clock } from './fmt';

  // A chat view of one sdobench.transcript/v1 file. Long tool output and
  // reasoning start folded. Everything is text.
  let { exp, run, file }: { exp: string; run: string; file: string } = $props();
  let tr = $state<Transcript | null>(null);
  let error = $state('');
  let limit = $state(3000);
  let open = $state(new Set<number>());

  $effect(() => {
    fetchTranscript(exp, run, file, limit).then(
      (t) => ((tr = t), (error = '')),
      (e) => (error = String(e.message ?? e)),
    );
  });
  const fold = (e: Entry) => (e.role === 'output' || e.role === 'reasoning') && e.text.split('\n').length > 12;
  function head(text: string) {
    return text.split('\n').slice(0, 12).join('\n');
  }
  function toggle(i: number) {
    const s = new Set(open);
    if (s.has(i)) s.delete(i);
    else s.add(i);
    open = s;
  }
</script>

{#if error}
  <p class="r-err">{error}</p>
{:else if !tr}
  <p class="r-sub">Loading…</p>
{:else}
  {#if tr.source}<p class="r-sub">from {tr.source}</p>{/if}
  <ol class="chat">
    {#each tr.entries as e, i}
      <li class="msg {e.role}">
        <div class="who">{e.role}{e.title ? ' · ' + e.title : ''}{e.at ? ' · ' + clock(e.at) : ''}</div>
        {#if fold(e) && !open.has(i)}
          <pre class="r-pre">{head(e.text)}</pre>
          <button class="more" onclick={() => toggle(i)}>show all {e.text.split('\n').length} lines</button>
        {:else}
          <pre class="r-pre">{e.text}</pre>
          {#if fold(e)}<button class="more" onclick={() => toggle(i)}>fold</button>{/if}
        {/if}
      </li>
    {/each}
  </ol>
  {#if tr.more}<button class="r-btn" onclick={() => (limit = limit * 3)}>Load more</button>{/if}
{/if}

<style>
  .chat {
    list-style: none;
    padding: 0;
    margin: 0;
    display: grid;
    gap: 6px;
    max-height: 70vh;
    overflow: auto;
  }
  .msg {
    border-radius: 8px;
    padding: 6px 10px;
    border: 1px solid var(--line);
    max-width: 92%;
  }
  .who {
    font-size: 11px;
    color: var(--muted);
    margin-bottom: 2px;
  }
  .user {
    background: var(--accent-soft);
    margin-left: auto;
  }
  .assistant {
    background: var(--surface);
  }
  .tool {
    background: var(--chip);
    font-family: ui-monospace, monospace;
  }
  .output {
    background: var(--bg);
  }
  .reasoning,
  .note {
    background: transparent;
    color: var(--muted);
    border-style: dashed;
  }
  .more {
    font-size: 11.5px;
    background: none;
    border: none;
    color: var(--accent);
    cursor: pointer;
    padding: 2px 0;
  }
</style>
