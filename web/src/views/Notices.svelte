<script>
  import { api } from '../lib/api.js';
  import { app, guard, personaName, refreshNotices } from '../lib/state.svelte.js';
  import Intro from './Intro.svelte';

  // Every notice of every kind, newest first: the waiting ones, then the
  // ones marked done. A notification on a phone opens here.
  let all = $state([]);
  let error = $state('');

  async function load() {
    try {
      await refreshNotices();
      all = (await guard(() => api.get('/api/notices'))).notices;
    } catch (err) {
      error = err.message;
    }
  }
  $effect(() => {
    // A notice arriving changes the list.
    void app.notices.length;
    load();
  });

  async function done(id) {
    try {
      await guard(() => api.post(`/api/notices/${id}/read`));
      await load();
    } catch (err) {
      error = err.message;
    }
  }

  const kinds = { reminder: 'Reminder', event: 'Calendar', task: 'Task', proposal: 'Proposed task' };

  // Where a notice leads: the thing it was about.
  function lead(n) {
    if (n.kind === 'event') return { href: '#/calendar', text: 'the calendar' };
    if (n.kind === 'proposal') return { href: '#/tasks', text: 'the proposal' };
    if (n.kind === 'task' && n.conversation) return { href: `#/c/${n.conversation}`, text: 'the run' };
    if (n.conversation) return { href: `#/c/${n.conversation}`, text: 'the conversation' };
    if (n.kind === 'reminder') return { href: '#/reminders', text: 'reminders' };
    return { href: '#/tasks', text: 'tasks' };
  }

  const when = (s) => new Date(s).toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' });
  const waiting = $derived(all.filter((n) => !n.readAt));
  const earlier = $derived(all.filter((n) => n.readAt));
</script>

<h1>Notices</h1>
<Intro>
  Everything that came due, ran or was proposed, of every kind. A notification on a phone says only what kind of thing is waiting; the
  words are here.
</Intro>
{#if error}<p class="bad small">{error}</p>{/if}

<h2>Waiting</h2>
<div class="card" data-testid="notices-waiting">
  {#each waiting as n (n.id)}
    {@const to = lead(n)}
    <div class="item" data-testid="notice">
      <div class="row">
        <h3 class="grow">{n.title}</h3>
        <span class="dim small">{when(n.createdAt)}</span>
        <button class="quiet" data-testid="notice-done" onclick={() => done(n.id)}>Done</button>
      </div>
      {#if n.body}<div class="body">{n.body}</div>{/if}
      <div class="small dim">
        <span class="gold">{kinds[n.kind] || n.kind}</span>{#if n.persona}&nbsp;· {personaName(n.persona)}{/if} ·
        <a href={to.href}>{to.text}</a>
      </div>
    </div>
  {:else}
    <div class="dim small it">Nothing waiting.</div>
  {/each}
</div>

{#if earlier.length}
  <h2>Earlier</h2>
  <p class="dim">Marked done. The newest 200 notices of every kind are listed.</p>
  <div class="card" data-testid="notices-earlier">
    {#each earlier as n (n.id)}
      {@const to = lead(n)}
      <div class="item">
        <div class="row">
          <div class="grow">{n.title}</div>
          <span class="dim small">{when(n.createdAt)}</span>
        </div>
        {#if n.body}<div class="body dim">{n.body}</div>{/if}
        <div class="small dim">
          {kinds[n.kind] || n.kind}{#if n.persona}&nbsp;· {personaName(n.persona)}{/if} · <a href={to.href}>{to.text}</a>
        </div>
      </div>
    {/each}
  </div>
{/if}
