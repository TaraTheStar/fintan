<script>
  import { app, refreshMe, renewPasskey } from '../lib/state.svelte.js';

  // gate is true when this is the step every device with a P-256 passkey
  // takes once, before anything else.
  let { gate = false } = $props();
  let working = $state(false);
  let failed = $state('');

  async function go() {
    working = true;
    failed = '';
    try {
      await renewPasskey();
    } catch (err) {
      failed = err.message;
    } finally {
      working = false;
    }
  }
</script>

{#snippet body()}
  <p class="dim">
    This device's passkey signs with P-256, an elliptic curve that may be weakened, so that somebody who copied the box
    could one day approve things as you. A passkey that signs with ML-DSA is not open to that.
  </p>
  <p class="dim">
    Your passkey approves first, then your passkey manager makes the new one, and the old one stops working here. Many
    passkey managers cannot make one yet; this device then keeps the passkey it has.
  </p>
  {#if failed}
    <p class="gold small" data-testid="renew-failed">
      No post-quantum passkey was made, so this device keeps its passkey and still approves as before. {failed} You can
      try again from Devices.
    </p>
    {#if gate}<div><button class="primary" data-testid="renew-done" onclick={refreshMe}>Go on</button></div>{/if}
  {:else}
    <div><button class="primary" data-testid="renew" disabled={working} onclick={go}>Make a post-quantum passkey</button></div>
  {/if}
{/snippet}

{#if gate}
  <div class="page" data-testid="renew-gate">
    <div class="inner stack">
      <div class="wordmark">fintan</div>
      <h1>A post-quantum passkey for {app.me.device.name}</h1>
      {@render body()}
    </div>
  </div>
{:else}
  <div class="stack">{@render body()}</div>
{/if}
