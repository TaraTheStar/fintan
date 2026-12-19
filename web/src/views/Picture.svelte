<script>
  // One picture, small, and large within the page when it is pressed. What
  // is shown is the copy the box made, which is the one the model is given.
  let { src, name, width, height, most = 176 } = $props();

  let dialog = $state(null);
  let open = $state(false);
  let failed = $state(false);

  // Its room is kept before it arrives, so nothing moves when it does.
  const tall = $derived(Math.min(most, height || most));

  $effect(() => {
    if (open && dialog) dialog.showModal();
  });
</script>

<button type="button" class="picture" data-testid="picture" aria-label={`Open ${name}`} title={name} onclick={() => (open = true)}>
  {#if failed}
    <span class="dim small">{name} cannot be shown</span>
  {:else}
    <img {src} {width} {height} alt={name} style:height={`${tall}px`} onerror={() => (failed = true)} />
  {/if}
</button>

{#if open}
  <!-- Pressing anywhere puts it away, as does Escape, which the browser does. -->
  <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_noninteractive_element_interactions -->
  <dialog class="viewer" data-testid="viewer" aria-label={name} bind:this={dialog} onclick={() => dialog.close()} onclose={() => (open = false)}>
    <img {src} {width} {height} alt={name} />
    <button type="button" class="close" data-testid="viewer-close" onclick={() => dialog.close()}>Close</button>
  </dialog>
{/if}
