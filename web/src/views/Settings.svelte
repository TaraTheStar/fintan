<script>
  import { tick } from 'svelte';
  import { api } from '../lib/api.js';
  import { app, applyTheme, guard, touch } from '../lib/state.svelte.js';
  import Recovery from './Recovery.svelte';
  import * as notify from '../lib/push.js';

  // The hosts this person has let a container reach before. Shown only
  // where they may run code or have, and not on a device limited to some
  // personas.
  let hosts = $state([]);
  let containers = $state(false);
  let error = $state('');
  async function loadHosts() {
    if (app.me.device.narrowed) return;
    try {
      const out = await guard(() => api.get('/api/hosts'));
      hosts = out.hosts;
      containers = out.containers;
    } catch (err) {
      error = err.message;
    }
  }
  $effect(() => {
    loadHosts();
  });
  // This person's secrets, by name. A value goes to the box once, with the
  // passkey, and is never shown again; the fields are cleared as soon as it
  // has gone.
  let secrets = $state([]);
  let secretName = $state('');
  let secretValue = $state('');
  // A login is for one host and stays outside the container, so it is what
  // the form offers first. how is the way one is sent, or 'variable'.
  let secretHow = $state('bearer');
  let secretHost = $state('');
  let secretWho = $state('');
  const isSSH = $derived(secretHow === 'ssh');
  const isLogin = $derived(secretHow !== 'variable' && !isSSH);
  let secretError = $state('');
  async function loadSecrets() {
    if (app.me.device.narrowed) return;
    try {
      secrets = (await guard(() => api.get('/api/secrets'))).secrets;
    } catch (err) {
      secretError = err.message;
    }
  }
  $effect(() => {
    loadSecrets();
  });
  async function keepSecret(e) {
    e.preventDefault();
    secretError = '';
    try {
      const draft = { name: secretName.trim(), kind: isSSH ? 'ssh' : isLogin ? 'login' : 'variable' };
      if (isSSH) {
        // The box makes the key. What is approved here is the host, by the
        // key it shows the box now.
        draft.who = secretWho.trim();
        const found = await guard(() => api.post('/api/secrets/host-key', { host: secretHost.trim() }));
        draft.host = found.host;
        draft.hostKey = found.hostKey;
      } else {
        draft.value = secretValue;
      }
      if (isLogin) {
        draft.host = secretHost.trim();
        draft.scheme = secretHow;
        if (secretHow === 'basic' || secretHow === 'header') draft.who = secretWho.trim();
      }
      await touch('secret.add', draft);
      secretName = '';
      secretValue = '';
      secretHost = '';
      secretWho = '';
      await loadSecrets();
      if (draft.kind === 'ssh') {
        // The public half is what they need next, and the list it is in is
        // above the form they were filling in.
        await tick();
        document.querySelector(`[data-secret="${CSS.escape(draft.name)}"]`)?.scrollIntoView({ block: 'center' });
      }
    } catch (err) {
      secretError = err.message;
    }
  }
  async function removeSecret(x) {
    secretError = '';
    try {
      await guard(() => api.post('/api/secrets/remove', { name: x.name }));
      await loadSecrets();
    } catch (err) {
      secretError = err.message;
    }
  }

  // Emptying the kept directory deletes files, so it takes the passkey.
  let emptied = $state(false);
  async function emptyKept() {
    error = '';
    emptied = false;
    try {
      await touch('kept.empty', {});
      emptied = true;
    } catch (err) {
      error = err.message;
    }
  }
  async function forget(h) {
    error = '';
    try {
      await guard(() => api.post('/api/hosts/forget', { host: h.host }));
      await loadHosts();
    } catch (err) {
      error = err.message;
    }
  }

  const themes = [
    { id: 'system', name: 'System', note: "Follows this device's own setting" },
    { id: 'dark', name: 'Dark', note: '' },
    { id: 'light', name: 'Light', note: '' },
  ];

  // Notifications on this device (design §8.8). The choice is the device's
  // and is kept on the box, which is what sends them.
  let pushState = $state(null);
  let pushHeld = $state(true);
  let pushBusy = $state(false);
  let pushError = $state('');
  async function loadPush() {
    try {
      pushState = await guard(() => api.get('/api/push'));
      if (pushState.on && notify.supported()) pushHeld = await notify.held();
    } catch (err) {
      pushError = err.message;
    }
  }
  $effect(() => {
    loadPush();
  });
  async function pushOn() {
    pushBusy = true;
    pushError = '';
    try {
      pushState = await guard(() => notify.turnOn(pushState.key, pushState.on ? pushState.chosen : pushState.kinds));
      pushHeld = true;
    } catch (err) {
      pushError = err.message;
    } finally {
      pushBusy = false;
    }
  }
  async function pushOff() {
    pushBusy = true;
    pushError = '';
    try {
      pushState = await guard(() => notify.turnOff());
    } catch (err) {
      pushError = err.message;
    } finally {
      pushBusy = false;
    }
  }
  async function pushKind(kind, on) {
    pushError = '';
    const kinds = pushState.kinds.filter((k) => (k === kind ? on : pushState.chosen.includes(k)));
    try {
      pushState = await guard(() => api.post('/api/push/kinds', { kinds }));
    } catch (err) {
      pushError = err.message;
    }
  }
</script>

<h1>Settings</h1>

<h2>This device</h2>
<p class="dim">Kept in this browser and nowhere else. Another device of yours has its own.</p>
<div class="card">
  <div class="item">
    <h3>Theme</h3>
    <div class="row" role="radiogroup" aria-label="Theme" style:margin-top=".5rem">
      {#each themes as t (t.id)}
        <button
          type="button"
          role="radio"
          aria-checked={app.theme === t.id}
          class:primary={app.theme === t.id}
          data-testid={`theme-${t.id}`}
          title={t.note}
          onclick={() => applyTheme(t.id)}>{t.name}</button
        >
      {/each}
    </div>
    <div class="small dim" style:margin-top=".5rem">
      {app.theme === 'system' ? "Following this device's own setting." : `Always ${app.theme} here, whatever the device is set to.`}
    </div>
  </div>
</div>

<h2>Notifications on this device</h2>
<p class="dim">
  A notification says only what kind of thing is waiting, never its words. Opening one opens the list of everything waiting. Each device chooses
  for itself.
</p>
<div class="card" data-testid="push">
  <div class="item">
    {#if !notify.supported()}
      <p class="dim small">This browser cannot be sent notifications.</p>
    {:else if notify.needsHomeScreen()}
      <p class="dim small">
        On an iPhone, notifications come only to fintan opened from the Home Screen: in Safari, Share, then Add to Home Screen, then open it from
        there and turn them on.
      </p>
    {:else if pushState}
      <div class="row">
        <h3 class="grow">
          {#if pushState.on && !pushState.gone && pushHeld}On{:else}Off{/if}
        </h3>
        {#if pushState.on && !pushState.gone && pushHeld}
          <button class="quiet" data-testid="push-off" disabled={pushBusy} onclick={pushOff}>Turn off</button>
        {:else}
          <button class="primary" data-testid="push-on" disabled={pushBusy} onclick={pushOn}>{pushState.on ? 'Turn on again' : 'Turn on'}</button>
        {/if}
      </div>
      {#if pushState.on && pushState.gone}
        <p class="small gold">This browser's push service stopped taking them, so none have been sent since. Turn them on again.</p>
      {:else if pushState.on && !pushHeld}
        <p class="small gold">This browser no longer holds what it was given to receive them, perhaps after its data was cleared. Turn them on again.</p>
      {/if}
      {#if pushState.on && !pushState.gone && pushHeld}
        <div class="checks stack" style:margin-top=".5rem">
          {#each pushState.kinds as k (k)}
            <label>
              <input
                type="checkbox"
                data-testid={`push-kind-${k}`}
                checked={pushState.chosen.includes(k)}
                onchange={(e) => pushKind(k, e.currentTarget.checked)}
              />
              {notify.kindNames[k] || k}
            </label>
          {/each}
        </div>
      {/if}
    {/if}
    {#if pushError}<p class="bad small">{pushError}</p>{/if}
  </div>
</div>

{#if containers || hosts.length}
  <h2>Hosts you have allowed</h2>
  <p class="dim">
    Hosts you have let a container reach in some conversation. Being here opens nothing: each conversation starts with no network and asks
    again. It only says, when one asks, that you have allowed that host before.
  </p>
  {#if error}<p class="bad small">{error}</p>{/if}
  <div class="card">
    {#each hosts as h (h.host)}
      <div class="item">
        <div class="row">
          <code class="grow" data-testid="known-host">{h.name}</code>
          <button class="quiet" data-testid="known-host-forget" onclick={() => forget(h)}>Forget</button>
        </div>
      </div>
    {:else}
      <div class="item dim">None yet.</div>
    {/each}
  </div>
{/if}

{#if containers || secrets.length}
  <h2>Secrets</h2>
  <p class="dim">
    A token or password a container of yours needs to sign in somewhere. Each is sealed to your devices, and nothing is given one until you
    approve that for a conversation or a task. A task that is given one keeps a copy the box can read with nobody there. Removing a secret
    removes every copy.
  </p>
  {#if secretError}<p class="bad small" data-testid="secret-error">{secretError}</p>{/if}
  <div class="card">
    {#each secrets as x (x.name)}
      <div class="item" data-secret={x.name}>
        <div class="row">
          <code class="grow" data-testid="secret">{x.name}</code>
          <button class="quiet del" data-testid="secret-remove" onclick={() => removeSecret(x)}>Remove</button>
        </div>
        <div class="small dim" data-testid="secret-kind">
          {#if x.kind === 'login'}
            Signs in to {x.host}, {x.how}. No container holds it.
          {:else if x.kind === 'ssh'}
            Signs in over SSH as {x.host}. No container holds it. Add this public half there:
          {:else}
            Handed over as a variable.
          {/if}
        </div>
        {#if x.kind === 'ssh'}
          <pre class="script" data-testid="secret-public">{x.public}</pre>
          <div class="small dim">The host has to show the key <code class="long" data-testid="secret-host-key">{x.hostKey}</code></div>
        {/if}
        {#if x.tasks.length}
          <div class="small dim" data-testid="secret-tasks">A copy is held for {x.tasks.join(', ')}.</div>
        {/if}
      </div>
    {:else}
      <div class="item dim">None yet.</div>
    {/each}
  </div>
  <form class="card" onsubmit={keepSecret}>
    <div class="field">
      <label for="show">What it is</label>
      <select id="show" data-testid="secret-how" bind:value={secretHow}>
        <option value="bearer">A token for one host</option>
        <option value="basic">A user and password for one host</option>
        <option value="header">A key one host wants in a header</option>
        <option value="certificate">A client certificate for one host</option>
        <option value="ssh">An SSH key for one host, made here</option>
        <option value="variable">A variable a command reads</option>
      </select>
      <div class="small dim">
        {#if isLogin}
          The box adds it to what a container sends that host over HTTPS. Code in the container can use it there and is never given it.
        {:else if isSSH}
          The box makes the key and signs with it. Code in a container can sign in there, and cannot read the key. You get the public half to
          add at the host.
        {:else}
          Code in the container can read it, and send it to any host the container reaches. Choose this only for what cannot be a login.
        {/if}
      </div>
    </div>
    {#if isLogin || isSSH}
      <div class="field">
        <label for="shost">Host</label>
        <input id="shost" class="mono" data-testid="secret-host" bind:value={secretHost} required autocomplete="off" spellcheck="false" placeholder={isSSH ? 'github.com' : 'api.github.com'} />
        <div class="small dim">
          {isSSH ? 'The box asks it for its key now, and shows you the fingerprint to approve.' : 'Named exactly. It is sent there and nowhere else.'}
        </div>
      </div>
    {/if}
    {#if secretHow === 'basic' || secretHow === 'header' || isSSH}
      <div class="field">
        <label for="swho">{secretHow === 'header' ? 'Header' : 'User'}</label>
        <input
          id="swho"
          class="mono"
          data-testid="secret-who"
          bind:value={secretWho}
          required
          autocomplete="off"
          spellcheck="false"
          placeholder={secretHow === 'header' ? 'X-Api-Key' : isSSH ? 'git' : ''}
        />
        {#if secretHow === 'basic'}<div class="small dim">Git over HTTPS takes a token as the password.</div>{/if}
      </div>
    {/if}
    <div class="field">
      <label for="sname">Name</label>
      <input
        id="sname"
        class="mono"
        data-testid="secret-name"
        bind:value={secretName}
        required
        maxlength="64"
        autocomplete="off"
        spellcheck="false"
        placeholder="GH_TOKEN"
      />
      <div class="small dim">{isLogin || isSSH ? 'What you will know it by' : 'The variable a command reads it from'}: letters, digits and _.</div>
    </div>
    {#if !isSSH}
      <div class="field">
        <label for="svalue">Value</label>
        {#if secretHow === 'certificate'}
          <textarea
            id="svalue"
            class="mono"
            rows="5"
            data-testid="secret-value"
            bind:value={secretValue}
            required
            maxlength="16384"
            autocomplete="off"
            spellcheck="false"
            placeholder="-----BEGIN CERTIFICATE-----"
          ></textarea>
          <div class="small dim">The certificate and its private key, both in PEM, one after the other. The key must have no passphrase.</div>
        {:else}
          <input id="svalue" type="password" data-testid="secret-value" bind:value={secretValue} required autocomplete="off" />
        {/if}
        <div class="small dim">Shown to nobody after this, you included.</div>
      </div>
    {/if}
    <div><button class="primary" data-testid="secret-keep">{isSSH ? 'Make with passkey' : 'Keep with passkey'}</button></div>
  </form>
{/if}

{#if containers}
  <h2>Kept files</h2>
  <p class="dim">
    The files under <code>/keep</code>, which are in the container of each of your conversations. One file is downloaded or deleted from a
    conversation's files.
  </p>
  <div class="card">
    <div class="item row">
      <span class="grow">{emptied ? 'Emptied.' : 'Delete every kept file'}</span>
      <button class="quiet del" data-testid="kept-empty" onclick={emptyKept}>Empty with passkey</button>
    </div>
  </div>
{/if}

{#if !app.me.device.narrowed}
  <Recovery />
{/if}

<!-- The licence has whoever serves a changed fintan offer its source to the
     people who use it. -->
<p class="small dim" data-testid="about-build">
  fintan {app.me.version}, free software under the GNU Affero General Public License.
  <a href={app.me.source} target="_blank" rel="noopener noreferrer">Its source</a>.
</p>
