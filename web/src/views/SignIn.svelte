<script>
  import { app, signIn } from '../lib/state.svelte.js';
  import { supported } from '../lib/passkey.js';
  import CertWarning from './CertWarning.svelte';
  import Outdated from './Outdated.svelte';

  let working = $state(false);
  let error = $state('');

  async function go() {
    working = true;
    error = '';
    try {
      await signIn();
    } catch (err) {
      error = err.message;
    } finally {
      working = false;
    }
  }
</script>

<div class="centre">
  <div class="card stack">
    <div class="wordmark">fintan</div>
    <Outdated />
    <CertWarning certificate={app.box?.certificate} />
    {#if app.box?.fresh}
      <p>Nobody has joined this box yet.</p>
      <p class="dim small">
        Whoever set it up has a one-time link, printed when the box started. Opening that link here makes the first
        person. A new one comes from <code>fintan setup-link</code>.
      </p>
    {:else if !supported()}
      <p class="bad">This browser cannot use passkeys, and fintan signs in with nothing else.</p>
    {:else}
      <p class="dim">Sign in with the passkey this device made when it joined.</p>
      <div><button class="primary" data-testid="signin" onclick={go} disabled={working}>{working ? 'Waiting for your passkey…' : 'Sign in'}</button></div>
      {#if error}<p class="bad small">{error}</p>{/if}
      <p class="dim small">
        A new device joins with a link made on a device that is already signed in, under Devices.
      </p>
    {/if}
  </div>
</div>
