<script>
  import { onMount } from 'svelte';
  import { api } from '../lib/api.js';
  import { join, supported } from '../lib/passkey.js';
  import { app, arrive, askBox } from '../lib/state.svelte.js';
  import CertWarning from './CertWarning.svelte';

  let link = $state(null);
  let error = $state('');
  let working = $state(false);
  let personName = $state('');
  let personaName = $state('');
  let deviceName = $state(guessDevice());

  function guessDevice() {
    const ua = navigator.userAgent;
    if (/iPhone/.test(ua)) return 'iPhone';
    if (/iPad/.test(ua)) return 'iPad';
    if (/Android/.test(ua)) return /Mobile/.test(ua) ? 'Android phone' : 'Android tablet';
    if (/Mac/.test(ua)) return 'Mac';
    if (/Windows/.test(ua)) return 'Windows computer';
    if (/Linux/.test(ua)) return 'Linux computer';
    return '';
  }

  // Whoever is already signed in on this browser. Joining replaces that
  // sign-in, and a link somebody else made would otherwise turn this browser
  // into their device without a word.
  let already = $state('');

  onMount(async () => {
    if (app.box?.signedIn) already = app.box.person || '';
    try {
      link = await api.post('/api/link', { token: app.joinToken });
      if (link.kind === 'invite') personName = link.name || '';
    } catch (err) {
      error = err.status === 404 || err.status === 410 ? 'This link has been used or has expired. Ask for a new one.' : err.message;
    }
  });

  async function submit(e) {
    e.preventDefault();
    working = true;
    error = '';
    try {
      const out = await join(app.joinToken, { personName, personaName, deviceName });
      app.joinToken = '';
      app.box = await askBox();
      await arrive(out);
    } catch (err) {
      error = err.message;
    } finally {
      working = false;
    }
  }
</script>

<div class="centre">
  <form class="card" onsubmit={submit}>
    <div class="wordmark">fintan</div>
    <div class="stack">
      <CertWarning certificate={app.box?.certificate} />
      {#if !link && !error}
        <p class="status">Checking the link…</p>
      {:else if !link}
        <p class="bad">{error}</p>
      {:else if !supported()}
        <p class="bad">This browser cannot use passkeys, and fintan signs in with nothing else.</p>
      {:else}
        {#if link.kind === 'setup'}
          <p>You are the first person on this box, which makes you its operator: the one who invites everybody else.</p>
        {:else if link.kind === 'invite'}
          <p>You have been invited to this box. What you say here is yours: nobody else on it can read it.</p>
        {:else if link.kind === 'recover'}
          <p>
            This gives <strong>{link.name}</strong> a new device, for getting back in after losing the others. Going
            on signs out every other device of theirs.
          </p>
        {:else}
          <p>This adds this device for <strong>{link.name}</strong>.</p>
        {/if}

        {#if already}
          <p class="bad" data-testid="join-already">
            This browser is signed in as <strong>{already}</strong>. Going on signs it out of that and
            {#if link.kind === 'device' || link.kind === 'recover'}makes it a device of {link.name}{:else}into the new person{/if}.
            If somebody sent you this link and that is not what you meant, close this page.
          </p>
        {/if}

        <div>
          {#if link.kind === 'setup' || link.kind === 'invite'}
            <div class="field">
              <label for="pn">Your name</label>
              <input id="pn" bind:value={personName} required maxlength="64" autocomplete="off" />
            </div>
            <div class="field">
              <label for="an">A name for your first persona</label>
              <input id="an" bind:value={personaName} required maxlength="64" autocomplete="off" placeholder="Wren" />
              <p class="dim small">A persona is who you talk to. You can give it a character, and make others, later.</p>
            </div>
          {/if}
          <div class="field">
            <label for="dn">A name for this device</label>
            <input id="dn" bind:value={deviceName} required maxlength="64" autocomplete="off" />
          </div>
        </div>
        <p class="dim small">
          Next, your browser will ask to make a passkey. It stays on this device and is how you sign in and approve
          changes. There is no password.
        </p>
        <div><button class="primary" data-testid="join" disabled={working}>{working ? 'Waiting for your passkey…' : 'Make a passkey and join'}</button></div>
        {#if error}<p class="bad small">{error}</p>{/if}
      {/if}
    </div>
  </form>
</div>
