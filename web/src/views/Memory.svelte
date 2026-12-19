<script>
  import Intro from './Intro.svelte';
  import { api } from '../lib/api.js';
  import { app, guard, touch } from '../lib/state.svelte.js';

  let about = $state([]);
  let memory = $state({});
  let error = $state('');
  let title = $state('');
  let body = $state('');

  async function load() {
    error = '';
    try {
      about = (await guard(() => api.get('/api/about'))).records;
      const out = {};
      for (const p of app.me.personas) {
        out[p.id] = (await guard(() => api.get(`/api/personas/${p.id}/memory`))).records;
      }
      memory = out;
    } catch (err) {
      error = err.message;
    }
  }
  $effect(() => {
    load();
  });

  async function add(e) {
    e.preventDefault();
    error = '';
    try {
      await touch('about.add', { title, body });
      title = '';
      body = '';
      await load();
    } catch (err) {
      error = err.message;
    }
  }

  // Removing cannot be undone, so it takes the passkey. The approval shows
  // the words that will go.
  async function remove(action, params) {
    error = '';
    try {
      await touch(action, params);
      await load();
    } catch (err) {
      error = err.message;
    }
  }

  const when = (s) => new Date(s).toLocaleDateString();
</script>

<h1>Memory</h1>
{#if error}<p class="bad small">{error}</p>{/if}
<p class="dim small" data-testid="memory-readable">
  Everything on this page is kept readable on the box's disk, and so are your reminders and the words of your tasks.
  Your conversations are sealed with your passkey; these are not, so that reminders and tasks can run while you are
  away. Whoever can read the box's disk can read them.
</p>

<h2>About me</h2>
<Intro>
  What every one of your personas knows about you. You write it; they read it and cannot change it. Because all of
  them read it in every conversation, adding to it takes your passkey. So does removing from it, since that cannot be
  undone.
</Intro>
<div class="card">
  {#each about as r (r.id)}
    <div class="item">
      <div class="row">
        <h3 class="grow">{r.title}</h3>
        {#if !app.me.device.narrowed}<button class="quiet" data-testid="about-remove" onclick={() => remove('about.remove', { id: r.id })}>Remove</button>{/if}
      </div>
      {#if r.body}<div class="body small">{r.body}</div>{/if}
    </div>
  {:else}
    <div class="dim small it">Nothing yet.</div>
  {/each}
</div>
{#if !app.me.device.narrowed}
  <form class="card" onsubmit={add}>
    <div class="field">
      <label for="at">What it is about</label>
      <input id="at" data-testid="about-title" bind:value={title} required maxlength="200" placeholder="What to call me" />
    </div>
    <div class="field">
      <label for="ab">Details</label>
      <textarea id="ab" data-testid="about-body" bind:value={body} rows="3" maxlength="4000"></textarea>
    </div>
    <button class="primary" data-testid="about-add">Add with passkey</button>
  </form>
{/if}

{#snippet records(p, list, empty)}
  <div class="card">
    {#each list as r (r.id)}
      <div class="item">
        <div class="row">
          <h3 class="grow">{r.title}</h3>
          <span class="dim small">{when(r.createdAt)}</span>
          <button class="quiet" data-testid="memory-forget" onclick={() => remove('memory.remove', { persona: p.id, id: r.id })}>Forget</button>
        </div>
        {#if r.body}<div class="body small">{r.body}</div>{/if}
        {#if r.conversation}<a class="small" href={`#/c/${r.conversation}`}>from this conversation</a>{/if}
      </div>
    {:else}
      <div class="dim small it">{empty}</div>
    {/each}
  </div>
{/snippet}

{#each app.me.personas as p (p.id)}
  {@const all = memory[p.id] ?? []}
  <h2>What {p.name} remembers</h2>
  {@render records(p, all.filter((r) => r.kind !== 'working'), 'Nothing yet. A persona remembers what you ask it to, or what it judges worth keeping.')}
  <h2>What {p.name} has learned while working</h2>
  <Intro>
    Notes {p.name} wrote for itself about how things work: a tool, a site, a method. It is shown the titles of the
    newest in every conversation and every run of a task, so it knows what it has learned. You did not approve them;
    forget any that is wrong.
  </Intro>
  <div data-testid="memory-working">
    {@render records(p, all.filter((r) => r.kind === 'working'), 'Nothing yet.')}
  </div>
{/each}
