<script>
  import { app, approveTouch, cancelTouch } from '../lib/state.svelte.js';

  // Text too long for its box hides its end, and the end is where words
  // added to an otherwise ordinary character would be put. So the whole of
  // it has to have been on screen before it can be approved.
  let box = $state(null);
  let seen = $state(true);

  function check() {
    if (!box) return;
    if (box.scrollTop + box.clientHeight >= box.scrollHeight - 2) seen = true;
  }

  $effect(() => {
    if (!box) return;
    seen = box.scrollHeight <= box.clientHeight + 2;
  });
</script>

<!-- The sentence shown here is written by the box from what it will do, not
     by this page from what was typed. -->
<div class="veil" role="dialog" aria-modal="true" aria-labelledby="touch-title">
  <div class="card">
    <h2 id="touch-title" class="gold">Approve with your passkey</h2>
    <p class="what" data-testid="touch-summary">{app.touch.summary}</p>
    {#if app.touch.detail}
      <!-- The words being approved, as the box stored them. -->
      <pre class="approved" data-testid="touch-detail" bind:this={box} onscroll={check}>{app.touch.detail}</pre>
      {#if !seen}
        <p class="dim small" data-testid="touch-more">There is more below. Scroll to the end to read all of it before you approve.</p>
      {/if}
    {/if}
    <div class="row">
      <button class="primary" data-testid="touch-approve" onclick={approveTouch} disabled={app.touch.working || !seen}>
        {app.touch.working ? 'Waiting for your passkey…' : 'Approve'}
      </button>
      <button class="quiet" onclick={cancelTouch} disabled={app.touch.working}>Cancel</button>
    </div>
  </div>
</div>
