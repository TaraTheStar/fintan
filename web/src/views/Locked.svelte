<script>
  import { beginStartAgain, trouble } from '../lib/passkey.js';
  import { app, signOut, startAgain, unlock } from '../lib/state.svelte.js';
  import Outdated from './Outdated.svelte';

  let working = $state(false);
  let error = $state('');
  // A touch that was tried here and did not open anything.
  let tried = $state(false);
  let recoveryKey = $state('');
  // The box's sentence about starting again, once it has been asked for.
  let again = $state(null);

  async function go(key = '') {
    working = true;
    error = '';
    try {
      const out = await unlock(key);
      tried = !!out.locked;
    } catch (err) {
      error = err.message;
    } finally {
      working = false;
    }
  }

  async function askStartAgain() {
    error = '';
    try {
      again = await beginStartAgain();
    } catch (err) {
      error = err.message;
    }
  }

  async function doStartAgain() {
    working = true;
    error = '';
    try {
      await startAgain(again);
    } catch (err) {
      // A challenge is good for one attempt.
      again = null;
      error = err.message;
    } finally {
      working = false;
    }
  }
</script>

<!-- Signed in, and locked: the session is good and the box does not hold
     this person's key. Nothing of theirs is on this screen. -->
<div class="centre">
  <div class="card stack" data-testid="locked">
    <div class="wordmark">fintan</div>
    <Outdated />
    <p>Signed in as <strong>{app.box?.person}</strong>, and locked.</p>
    {#if app.box?.recovering}
      <p class="dim" data-testid="recovering">
        This device came by a link for getting back in after losing every other. It reads nothing yet, and nothing on
        another device changes that: it opens with your recovery key, typed here once.
      </p>
    {:else if app.lock === 'new'}
      <p class="dim">
        What you say here is sealed with a key that comes from your passkey, so that it cannot be read from the box
        without one of your devices. Touch your passkey once more to make that key.
      </p>
      {#if tried}<p class="bad small" data-testid="unlock-failed">That touch gave the box nothing to make a key from.</p>{/if}
    {:else if app.lock === 'other'}
      <p class="dim" data-testid="unlock-other">
        This device cannot open your conversations by itself yet. Unlock on another of your devices, then touch your
        passkey here: that one touch is all it needs from then on.
      </p>
      {#if tried}<p class="bad small" data-testid="unlock-failed">Not yet: no other device of yours has unlocked.</p>{/if}
    {:else}
      <p class="dim">
        What you have said here is sealed, and the box lets go of the key when you have been away, when you sign out,
        and when it restarts. Touch your passkey to carry on.
      </p>
    {/if}
    {#if trouble.noKey}
      <p class="bad small" data-testid="unlock-nokey">
        This device's passkey gives no secret, and this browser would not keep a key in its place, as a private window
        often will not. It can read while another of your devices is unlocked, and cannot unlock by itself.
      </p>
    {/if}
    <div class="row">
      {#if !app.box?.recovering}
        <button class="primary" data-testid="unlock" onclick={() => go()} disabled={working}>{working ? 'Waiting for your passkey…' : 'Unlock'}</button>
      {/if}
      <button class="quiet" onclick={signOut} disabled={working}>Sign out</button>
    </div>
    {#if error}<p class="bad small" data-testid="unlock-error">{error}</p>{/if}

    {#if app.lock === 'other'}
      <!-- For somebody who has no other device left. -->
      <details data-testid="lost" open={!!app.box?.recovering}>
        <summary class="small">I have lost my other devices</summary>
        <div class="stack" style:margin-top=".7rem">
          {#if app.box?.recoveryKey}
            <div class="field">
              <label for="rk">Your recovery key</label>
              <input id="rk" data-testid="recovery-typed" bind:value={recoveryKey} autocomplete="off" autocapitalize="characters" spellcheck="false" />
              <p class="dim small">The key you wrote down when you chose it. It is typed here once: this device then unlocks with its passkey.</p>
            </div>
            <div>
              <button data-testid="recovery-unlock" onclick={() => go(recoveryKey)} disabled={working || !recoveryKey.trim()}>
                {working ? 'Waiting for your passkey…' : 'Unlock with the recovery key'}
              </button>
            </div>
            <p class="dim small">Because you kept a recovery key, it is the only way back in without another of your devices. What you said here is not deleted to let anyone in.</p>
          {:else}
            <p class="dim small">You chose no recovery key, so nothing but one of your other devices can open what you said here.</p>
          {/if}
          {#if app.box?.recoveryKey}
            <!-- Starting again is refused to somebody who kept a key. -->
          {:else if again}
            <p class="what" data-testid="again-summary">{again.summary}</p>
            <div class="row">
              <button class="primary" data-testid="again-go" onclick={doStartAgain} disabled={working}>Delete them and start again</button>
              <button class="quiet" onclick={() => (again = null)} disabled={working}>Cancel</button>
            </div>
          {:else}
            <div><button class="quiet" data-testid="again-ask" onclick={askStartAgain} disabled={working}>Start again without what was said…</button></div>
          {/if}
        </div>
      </details>
    {/if}
  </div>
</div>
