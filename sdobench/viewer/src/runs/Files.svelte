<script lang="ts">
  import type { FileInfo } from '../lib/runs';
  import { fetchText, fileURL } from './api';
  import { bytes } from './fmt';

  // The run directory's files (sdobench's and what the operator's collect
  // copied, without what its view hides). Text opens inline; everything
  // downloads. sdobench never interprets them.
  let { exp, run, files, open = $bindable(null) }: { exp: string; run: string; files: FileInfo[]; open: string | null } = $props();
  let q = $state('');
  let body = $state('');
  let error = $state('');
  const list = $derived(files.filter((f) => !q || f.path.toLowerCase().includes(q.toLowerCase())));

  $effect(() => {
    if (!open) return;
    body = '';
    error = '';
    fetchText(fileURL(exp, run, open)).then(
      (t) => (body = open!.endsWith('.json') ? pretty(t) : t),
      (e) => (error = String(e.message ?? e)),
    );
  });
  function pretty(t: string) {
    try {
      return JSON.stringify(JSON.parse(t), null, 2);
    } catch {
      return t;
    }
  }
</script>

<div class="files">
  <div>
    <input class="r-btn" type="search" placeholder="Filter {files.length} files" bind:value={q} style="width: 100%; box-sizing: border-box" />
    <div class="r-scroll" style="max-height: 60vh; margin-top: 6px">
      <table class="r-table">
        <tbody>
          {#each list as f (f.path)}
            <tr class:sel={open === f.path}>
              <td class="wrap">{#if f.text}<a href={fileURL(exp, run, f.path)} onclick={(e) => (e.preventDefault(), (open = f.path))}>{f.path}</a>{:else}{f.path}{/if}</td>
              <td class="num">{bytes(f.size)}</td>
              <td><a href={fileURL(exp, run, f.path, true)} title="download">↓</a></td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  </div>
  <div class="r-card viewer">
    {#if !open}
      <p class="r-sub">Select a text file to view it here.</p>
    {:else}
      <div class="r-row"><b>{open}</b><span style="flex: 1"></span><a href={fileURL(exp, run, open, true)}>download</a><button class="r-btn" onclick={() => (open = null)}>close</button></div>
      {#if error}<p class="r-err">{error}</p>{:else}<pre class="r-pre body">{body}</pre>{/if}
    {/if}
  </div>
</div>

<style>
  .files {
    display: grid;
    grid-template-columns: minmax(280px, 1fr) 2fr;
    gap: 12px;
  }
  .viewer {
    min-width: 0;
  }
  .body {
    max-height: 60vh;
    overflow: auto;
    margin-top: 6px;
  }
  tr.sel td {
    background: var(--sel);
  }
  @media (max-width: 900px) {
    .files {
      grid-template-columns: 1fr;
    }
  }
</style>
