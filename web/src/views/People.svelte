<script>
  import Intro from './Intro.svelte';
  import { api } from '../lib/api.js';
  import { app, guard, touch } from '../lib/state.svelte.js';

  let people = $state([]);
  // The models kept back until the operator offers them.
  let restricted = $state([]);
  // Whether this box runs code in containers at all.
  let containers = $state(false);
  let error = $state('');
  let name = $state('');
  let link = $state(null);

  async function load() {
    try {
      const out = await guard(() => api.get('/api/people'));
      people = out.people;
      restricted = out.restricted ?? [];
      containers = out.containers ?? false;
    } catch (err) {
      error = err.message;
    }
  }
  $effect(() => {
    load();
  });

  async function invite(e) {
    e.preventDefault();
    error = '';
    link = null;
    try {
      link = await touch('person.invite', { name });
      link.name = name;
      name = '';
    } catch (err) {
      error = err.message;
    }
  }

  // A link that gives somebody who has lost every device a new one.
  let back = $state(null);
  async function reinvite(p) {
    error = '';
    back = null;
    try {
      back = await touch('person.reinvite', { id: p.id });
      back.name = p.name;
    } catch (err) {
      error = err.message;
    }
  }

  // Offering widens what somebody can do, so it takes the passkey. Taking
  // back does not.
  async function offer(p, m) {
    error = '';
    try {
      await touch('model.offer', { person: p.id, model: m.name });
      await load();
    } catch (err) {
      error = err.message;
    }
  }
  // Running code spends this machine's memory, processors and disk, so it
  // is the operator's to give, with the passkey, and to take back without.
  async function giveContainers(p) {
    error = '';
    try {
      await touch('containers.give', { person: p.id });
      await load();
    } catch (err) {
      error = err.message;
    }
  }
  async function takeContainers(p) {
    error = '';
    try {
      await guard(() => api.post(`/api/people/${p.id}/containers/off`, {}));
      await load();
    } catch (err) {
      error = err.message;
    }
  }
  async function withdraw(p, m) {
    error = '';
    try {
      await guard(() => api.post(`/api/people/${p.id}/models/withdraw`, { model: m.name }));
      await load();
    } catch (err) {
      error = err.message;
    }
  }
</script>

<h1>People</h1>
<Intro>
  Who has a place on this box. You can see that they are here; you cannot see their personas, what they say, or what
  is remembered about them.
</Intro>
{#if error}<p class="bad small">{error}</p>{/if}
{#if restricted.length}
  <p class="dim small">
    {restricted.map((m) => m.label).join(', ')}: kept back on this box. You may use {restricted.length === 1 ? 'it' : 'them'}; anyone else may once you offer it to them.
  </p>
{/if}

<div class="card">
  {#each people as p (p.id)}
    <div class="item" data-testid="person">
      <div class="row">
        <h3 class="grow">{p.name}</h3>
        {#if p.operator}<span class="pill gold">operator</span>{/if}
        <span class="dim small">since {new Date(p.createdAt).toLocaleDateString()}</span>
        {#if p.id !== app.me.person.id}
          <button class="quiet" data-testid="person-reinvite" title={`For when ${p.name} has lost every device`} onclick={() => reinvite(p)}>New device…</button>
        {/if}
      </div>
      {#if p.unsealed}
        <p class="small gold" data-testid="person-unsealed">
          Has not signed in since conversations were sealed, so what {p.id === app.me.person.id ? 'you' : 'they'} said before is still readable on this box's disk. It is sealed the next time {p.id === app.me.person.id ? 'you' : 'they'} unlock.
        </p>
      {/if}
      {#if back && back.name === p.name}
        <div class="stack" style:margin-top=".6rem">
          <p class="small">Give this link to {p.name}. It works once, until {new Date(back.expiresAt).toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' })}, and signs out every device they have.</p>
          <div class="link-box" data-testid="reinvite-link">{back.link}</div>
          <p class="dim small">It gives them a device, not what they said: the device reads nothing until their recovery key is typed on it. Somebody who chose to keep no recovery key can instead delete what was said and start again.</p>
        </div>
      {/if}
      {#if containers}
        <div class="row small">
          {#if p.containers}
            <span class="grow" data-testid="containers-on">May run code in containers</span>
            <button class="quiet" data-testid="containers-take" onclick={() => takeContainers(p)}>Take back</button>
          {:else}
            <span class="grow dim" data-testid="containers-off">May not run code</span>
            <button class="quiet" data-testid="containers-give" onclick={() => giveContainers(p)}>Allow with passkey</button>
          {/if}
        </div>
      {/if}
      {#if !p.operator}
        {#each restricted as m (m.name)}
          <div class="row small">
            {#if p.models.includes(m.name)}
              <span class="grow">May use <b>{m.label}</b></span>
              <button class="quiet" data-testid="model-withdraw" onclick={() => withdraw(p, m)}>Take back</button>
            {:else}
              <span class="grow dim">Not offered <b>{m.label}</b></span>
              <button class="quiet" data-testid="model-offer" onclick={() => offer(p, m)}>Offer with passkey</button>
            {/if}
          </div>
        {/each}
      {/if}
    </div>
  {/each}
</div>

<form class="card" onsubmit={invite}>
  <h2>Invite somebody</h2>
  <div class="field" style:margin-top=".8rem">
    <label for="iname">Their name</label>
    <input id="iname" data-testid="invite-name" bind:value={name} required maxlength="64" autocomplete="off" />
  </div>
  <button class="primary" data-testid="invite-go">Invite with passkey</button>
</form>
{#if link}
  <div class="card stack">
    <p>Give this link to {link.name}. It works once, until {new Date(link.expiresAt).toLocaleDateString()}.</p>
    <div class="link-box" data-testid="invite-link">{link.link}</div>
    <p class="dim small">Whoever opens it first takes the place, so hand it over directly.</p>
  </div>
{/if}
