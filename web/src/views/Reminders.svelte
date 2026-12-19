<script>
  import { api } from '../lib/api.js';
  import { app, guard, personaName, refreshNotices } from '../lib/state.svelte.js';

  let reminders = $state([]);
  // Reminders that came due and were marked done, newest first.
  let past = $state([]);
  let error = $state('');

  async function load() {
    try {
      reminders = (await guard(() => api.get('/api/reminders'))).reminders;
      await refreshNotices();
      past = (await guard(() => api.get('/api/notices'))).notices.filter((n) => n.kind === 'reminder' && n.readAt);
    } catch (err) {
      error = err.message;
    }
  }
  $effect(() => {
    // A reminder coming due changes both lists.
    void app.notices.length;
    load();
  });

  async function cancel(id) {
    try {
      await guard(() => api.del(`/api/reminders/${id}`));
      await load();
    } catch (err) {
      error = err.message;
    }
  }

  async function read(id) {
    try {
      await guard(() => api.post(`/api/notices/${id}/read`));
      await load();
    } catch (err) {
      error = err.message;
    }
  }

  const when = (s) => new Date(s).toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' });
</script>

<h1>Reminders</h1>
{#if error}<p class="bad small">{error}</p>{/if}

<h2>Came due</h2>
<div class="card">
  {#each app.notices.filter((n) => n.kind === 'reminder') as n (n.id)}
    <div class="item">
      <div class="row">
        <h3 class="grow">{n.title}</h3>
        <span class="dim small">{when(n.createdAt)}</span>
        <button class="quiet" onclick={() => read(n.id)}>Done</button>
      </div>
      <div class="body">{n.body}</div>
      <div class="small dim">
        {personaName(n.persona)}{#if n.conversation}&nbsp;· <a href={`#/c/${n.conversation}`}>the conversation</a>{/if}
      </div>
    </div>
  {:else}
    <div class="dim small it">Nothing waiting.</div>
  {/each}
</div>

<h2>Coming up</h2>
<p class="dim">Set by asking a persona. The words delivered are the words that were set.</p>
<div class="card">
  {#each reminders as r (r.id)}
    <div class="item">
      <div class="row">
        <div class="grow body">{r.body}</div>
        <button class="quiet" onclick={() => cancel(r.id)}>Cancel</button>
      </div>
      <div class="small dim">
        {when(r.nextFire)}{#if r.recurrence}&nbsp;· {r.recurrence}{/if} · {personaName(r.persona)}
      </div>
    </div>
  {:else}
    <div class="dim small it">None set.</div>
  {/each}
</div>

{#if past.length}
  <h2>Earlier</h2>
  <p class="dim">Reminders that came due and were marked done. The newest {past.length === 1 ? 'one is' : `${past.length} are`} kept here.</p>
  <div class="card" data-testid="past-reminders">
    {#each past as n (n.id)}
      <div class="item">
        <div class="row">
          <div class="grow body">{n.body}</div>
          <span class="dim small">{when(n.createdAt)}</span>
        </div>
        <div class="small dim">
          {personaName(n.persona)}{#if n.conversation}&nbsp;· <a href={`#/c/${n.conversation}`}>the conversation</a>{/if}
        </div>
      </div>
    {/each}
  </div>
{/if}
