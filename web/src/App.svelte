<script>
  import { onMount } from 'svelte';
  import { app, start } from './lib/state.svelte.js';
  import Join from './views/Join.svelte';
  import Locked from './views/Locked.svelte';
  import Recovery from './views/Recovery.svelte';
  import Renew from './views/Renew.svelte';
  import SignIn from './views/SignIn.svelte';
  import Shell from './views/Shell.svelte';
  import Touch from './views/Touch.svelte';

  onMount(start);
</script>

{#if app.box?.error}
  <div class="centre">
    <div class="card stack">
      <div class="wordmark">fintan</div>
      <p class="bad">{app.box.error}</p>
      <p class="dim small">If this device is away from home, check that it can reach the box.</p>
    </div>
  </div>
{:else if app.phase === 'join'}
  <Join />
{:else if app.phase === 'signin'}
  <SignIn />
{:else if app.phase === 'locked'}
  <Locked />
{:else if app.phase === 'ready'}
  <!-- Each person chooses what gets them back in once, as their key is
       made. A device limited to some personas does not choose for them. -->
  {#if app.me.recovery.choice === '' && !app.me.device.narrowed}
    <Recovery gate />
  <!-- A device whose passkey signs with P-256 is taken once through making
       one that signs with ML-DSA in its place. -->
  {:else if !app.me.device.postQuantum && !app.me.device.pqTried}
    <Renew gate />
  {:else}
    <Shell />
  {/if}
{:else}
  <div class="centre"><div class="status">Opening…</div></div>
{/if}

{#if app.touch}
  <Touch />
{/if}
