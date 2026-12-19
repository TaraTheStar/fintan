<script>
  import { api } from '../lib/api.js';
  import { app, guard, refreshMe, touch } from '../lib/state.svelte.js';

  // gate is true when this is the step every person takes once, as their
  // key is made, and false when it is the part of Settings that changes it.
  let { gate = false } = $props();

  let error = $state('');
  // A recovery key that has just been made, shown until it is typed back.
  let shown = $state('');
  let typed = $state('');
  // A link that adds the second device.
  let link = $state(null);
  let changing = $state(false);
  // How many of this person's devices open their conversations alone.
  let able = $state(null);

  const choice = $derived(app.me.recovery.choice);

  async function countAble() {
    try {
      const out = await guard(() => api.get('/api/devices'));
      able = out.devices.filter((d) => d.unlocks).length;
    } catch {
      able = null;
    }
  }
  $effect(() => {
    if (!gate) countAble();
  });

  async function choose(what) {
    error = '';
    try {
      const out = await touch('recovery.choose', { choice: what });
      if (what === 'key') {
        shown = out.key;
        typed = '';
        await refreshMe();
        return;
      }
      if (what === 'passkey') link = out;
      shown = '';
      changing = false;
      // The link is on screen now; the page moves on when its person does.
      if (what !== 'passkey' || !gate) await refreshMe();
    } catch (err) {
      error = err.message;
    }
  }

  async function confirm(e) {
    e.preventDefault();
    error = '';
    try {
      await guard(() => api.post('/api/recovery/confirm', { key: typed }));
      shown = '';
      typed = '';
      changing = false;
      await refreshMe();
    } catch (err) {
      error = err.message;
    }
  }

  const said = { passkey: 'A second passkey', key: 'A recovery key', none: 'Nothing' };
</script>

{#snippet options()}
  <div class="card" data-testid="recovery-options">
    <div class="item">
      <h3>A second passkey <span class="pill gold">recommended</span></h3>
      <p class="small dim">
        Another device of yours: a phone, a laptop, a security key. Either one then opens everything, and there is
        nothing to write down or to lose.
      </p>
      <div><button class="primary" data-testid="recovery-passkey" onclick={() => choose('passkey')}>Add a second passkey</button></div>
    </div>
    <div class="item">
      <h3>A recovery key</h3>
      <p class="small dim">
        For somebody with one device. A key is shown once for you to write down, and is typed only if you lose every
        device. Whoever holds it and the box's disk can read everything you say here, so where you keep it is the whole
        of its safety.
      </p>
      <p class="small gold" data-testid="recovery-key-warning">
        Lose the key and every device, and nothing opens your account again: not your conversations, and not what your
        personas remember, your calendar or your tasks either. Nobody can start it afresh for you, the operator included.
      </p>
      <div><button data-testid="recovery-key" onclick={() => choose('key')}>Make a recovery key</button></div>
    </div>
    <div class="item">
      <h3>Neither</h3>
      <p class="small dim">
        If you lose every device that can unlock, what you have said here is lost. Nobody can open it for you, the
        operator included. What your personas remember is not sealed and stays.
      </p>
      <div><button class="quiet" data-testid="recovery-none" onclick={() => choose('none')}>Go on with no way back</button></div>
    </div>
  </div>
{/snippet}

{#snippet keyShown()}
  <form class="card stack" onsubmit={confirm} data-testid="recovery-shown">
    <p>This is your recovery key. It is shown this once.</p>
    <div class="link-box" data-testid="recovery-words">{shown}</div>
    <p class="small dim">
      Write it down and keep it away from the box. Whoever holds it and the box's disk can read everything you say here.
      It does nothing until you type it back, which shows that what you wrote down is right.
    </p>
    <p class="small gold">
      Keep it where losing your phone does not lose it too. With the key and every device gone, nothing opens your
      account again and nobody can start it afresh.
    </p>
    <div class="field">
      <label for="rkc">Type it back</label>
      <input id="rkc" data-testid="recovery-confirm" bind:value={typed} autocomplete="off" autocapitalize="characters" spellcheck="false" />
    </div>
    <div class="row">
      <button class="primary" data-testid="recovery-confirm-go" disabled={!typed.trim()}>That is my key</button>
      <button type="button" class="quiet" onclick={() => (shown = '')}>Choose something else</button>
    </div>
  </form>
{/snippet}

{#snippet linkShown()}
  <div class="card stack">
    <p>Open this link on the other device. It works once, until {new Date(link.expiresAt).toLocaleTimeString([], { timeStyle: 'short' })}.</p>
    <div class="link-box" data-testid="recovery-link">{link.link}</div>
    <p class="dim small">Anyone who opens it first becomes a device of yours, so send it only to yourself.</p>
    {#if gate}<div><button class="primary" data-testid="recovery-done" onclick={refreshMe}>Go on</button></div>{/if}
  </div>
{/snippet}

{#if gate}
  <div class="page" data-testid="recovery">
    <div class="inner stack">
      <div class="wordmark">fintan</div>
      <h1>If you lose this device</h1>
      <p class="dim">
        What you say here is sealed with a key that only your devices can open, so that it cannot be read from the box.
        Choose now what gets you back in if this device is lost. You can change it later in Settings.
      </p>
      {#if error}<p class="bad small" data-testid="recovery-error">{error}</p>{/if}
      {#if shown}
        {@render keyShown()}
      {:else if link}
        {@render linkShown()}
      {:else}
        {#if app.me.recovery.pending}
          <p class="small gold">A recovery key was made and never typed back. If you no longer have it, make another.</p>
        {/if}
        {@render options()}
      {/if}
    </div>
  </div>
{:else}
  <h2>If you lose your devices</h2>
  <p class="dim">
    What you say here is sealed with a key that only your devices can open. This is what gets you back in if you lose
    them.
  </p>
  {#if error}<p class="bad small" data-testid="recovery-error">{error}</p>{/if}
  <div class="card">
    <div class="item">
      <div class="row wrap">
        <h3 class="grow" data-testid="recovery-chosen">{said[choice] ?? 'Not chosen'}</h3>
        {#if !changing && !shown}<button class="quiet" data-testid="recovery-change" onclick={() => ((changing = true), (link = null))}>Change</button>{/if}
      </div>
      <div class="small dim">
        {#if choice === 'passkey'}
          {#if able === 1}
            <span class="bad">Only one of your devices can unlock so far. Until a second can, losing it loses what you have said.</span>
          {:else if able}
            {able} of your devices can unlock by themselves. Losing one leaves the others.
          {/if}
        {:else if choice === 'key'}
          A recovery key that you wrote down. It is typed only on a new device, after losing every other. If the key
          is lost as well, nothing opens your account again.
        {:else if choice === 'none'}
          Losing every device that can unlock loses what you have said here.
        {/if}
        {#if app.me.recovery.pending && !shown}
          <span class="gold">A recovery key was made and never typed back, so it opens nothing.</span>
        {/if}
      </div>
    </div>
  </div>
  {#if shown}
    {@render keyShown()}
  {:else if changing}
    {@render options()}
    <div><button class="quiet" onclick={() => (changing = false)}>Leave it as it is</button></div>
  {/if}
  {#if link}{@render linkShown()}{/if}
{/if}
