<script lang="ts">
  // Clip shows the start of a long text and folds the rest away.
  let { text, max = 220 }: { text: string; max?: number } = $props();
  let open = $state(false);
  const long = $derived(text.length > max + 40);
  const head = $derived.by(() => {
    if (!long) return text;
    const cut = text.slice(0, max);
    const sp = cut.lastIndexOf(' ');
    return cut.slice(0, sp > max * 0.6 ? sp : max);
  });
</script>

<p class="clip">
  {open || !long ? text : head + '…'}
  {#if long}<button class="more" onclick={() => (open = !open)}>{open ? 'less' : 'more'}</button>{/if}
</p>

<style>
  .clip {
    margin: 4px 0;
  }
  .more {
    font: inherit;
    font-size: 12px;
    background: none;
    border: none;
    padding: 0 2px;
    color: var(--accent);
    cursor: pointer;
    text-decoration: underline;
  }
</style>
