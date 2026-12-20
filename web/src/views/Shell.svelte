<script>
  import { api } from '../lib/api.js';
  import { app, go, guard, personaName, refreshConversations, signOut } from '../lib/state.svelte.js';
  import Calendar from './Calendar.svelte';
  import Chat from './Chat.svelte';
  import Devices from './Devices.svelte';
  import Memory from './Memory.svelte';
  import Notices from './Notices.svelte';
  import Outdated from './Outdated.svelte';
  import People from './People.svelte';
  import Personas from './Personas.svelte';
  import Reminders from './Reminders.svelte';
  import Search from './Search.svelte';
  import Settings from './Settings.svelte';
  import Tasks from './Tasks.svelte';

  let error = $state('');
  let showEnded = $state(false);
  let menuOpen = $state(false);

  // Going anywhere puts the menu away.
  $effect(() => {
    app.route;
    menuOpen = false;
  });

  // A run of a task is listed under its task, not among the conversations.
  const chats = $derived(app.conversations.filter((c) => !c.task));
  const groups = $derived(
    app.me.personas.map((p) => ({
      persona: p,
      open: chats.filter((c) => c.persona === p.id && !c.endedAt),
      ended: chats.filter((c) => c.persona === p.id && c.endedAt),
    })),
  );
  const endedCount = $derived(chats.filter((c) => c.endedAt).length);
  const due = $derived(app.notices.filter((n) => n.kind === 'reminder').length);
  const near = $derived(app.notices.filter((n) => n.kind === 'event').length);
  const fromTasks = $derived(app.notices.length - due - near);

  async function newConversation(persona, disposable = false) {
    error = '';
    try {
      const out = await guard(() => api.post('/api/conversations', { persona, disposable }));
      await refreshConversations();
      go('c/' + out.conversation.id);
    } catch (err) {
      error = err.message;
    }
  }

  function dismissToast() {
    app.toast = null;
  }

  // The tab says when something is at work, and when it finished while the
  // tab was in the background, until its person comes back to it.
  $effect(() => {
    const working = Object.values(app.live).some((l) => l.busy);
    document.title = working ? '… fintan' : app.finishedUnseen ? '✓ fintan' : 'fintan';
  });
  $effect(() => {
    const seen = () => {
      if (!document.hidden) app.finishedUnseen = false;
    };
    document.addEventListener('visibilitychange', seen);
    return () => document.removeEventListener('visibilitychange', seen);
  });
</script>

<svelte:window onkeydown={(e) => e.key === 'Escape' && (menuOpen = false)} />

<div class="shell" class:has-main={app.route.name !== 'home'}>
  <div class="toasts">
  <Outdated />
  {#if app.toast}
    <div class="toast" role="status" data-testid="toast">
      <p class="grow small">
        <b class="gold">{app.toast.title}</b>
        {app.toast.body}
        {#if app.toast.kind === 'reminder'}
          <a href="#/reminders" onclick={dismissToast}>See reminders</a>
        {:else if app.toast.kind === 'event'}
          <a href="#/calendar" onclick={dismissToast}>See the calendar</a>
        {:else}
          <a href="#/tasks" onclick={dismissToast}>See tasks</a>
        {/if}
      </p>
      <button class="quiet" onclick={dismissToast} aria-label="Dismiss">×</button>
    </div>
  {/if}
  </div>
  <aside class="side">
    <header>
      <div class="row">
        <a class="wordmark grow" href="#/" aria-label="fintan">fintan</a>
        <button class="quiet menu-button" data-testid="menu" aria-expanded={menuOpen} aria-controls="menu" onclick={() => (menuOpen = true)}>
          Menu{#if app.notices.length}&nbsp;<span class="count">({app.notices.length})</span>{/if}
        </button>
        <button class="quiet signout" onclick={signOut}>Sign out</button>
      </div>
      <div class="dim small clip">{app.me.person.name} · {app.me.device.name}</div>
      {#if app.me.device.narrowed}
        <div class="small gold">This device is limited to some of your personas.</div>
      {/if}
    </header>

    <div class="convs">
      {#if error}<p class="bad small">{error}</p>{/if}
      {#if app.me.personas.length === 0}
        <p class="dim small">This device reaches none of your personas.</p>
      {/if}
      {#each groups as g (g.persona.id)}
        <h3>
          <span class="clip">{g.persona.name}</span>
          <button
            class="quiet"
            data-testid="new-disposable"
            title={`A conversation with ${g.persona.name} that keeps nothing: no tools, and deleted when you end it or leave it idle`}
            onclick={() => newConversation(g.persona.id, true)}>+ disposable</button
          >
          <button class="quiet" data-testid="new-conversation" title={`New conversation with ${g.persona.name}`} onclick={() => newConversation(g.persona.id)}>+ new</button>
        </h3>
        {#each g.open as c (c.id)}
          <a class="conv" class:on={app.route.name === 'chat' && app.route.id === c.id} href={`#/c/${c.id}`}>
            <div class="title clip">{#if app.live[c.id]?.busy}<span class="pulse" title="Working" data-testid="conv-working"></span>{/if}{c.title || c.preview || 'New conversation'}</div>
            {#if c.disposable}<div class="preview clip gold" data-testid="conv-disposable">disposable{#if c.title && c.preview}&nbsp;· <span class="dim">{c.preview}</span>{/if}</div>
            {:else if c.title && c.preview}<div class="preview clip">{c.preview}</div>{/if}
          </a>
        {/each}
        {#if showEnded}
          {#each g.ended as c (c.id)}
            <a class="conv ended" class:on={app.route.name === 'chat' && app.route.id === c.id} href={`#/c/${c.id}`}>
              <div class="title clip">{c.title || c.preview || 'Conversation'}</div>
              <div class="preview">ended</div>
            </a>
          {/each}
        {/if}
      {/each}
      {#if endedCount > 0}
        <p><button class="quiet small" onclick={() => (showEnded = !showEnded)}>{showEnded ? 'Hide' : 'Show'} {endedCount} ended</button></p>
      {/if}
    </div>

    <nav id="menu" class:open={menuOpen}>
      <div class="menu-head">
        <span class="wordmark grow">fintan</span>
        <button class="quiet" data-testid="menu-close" onclick={() => (menuOpen = false)}>Close</button>
      </div>
      <a href="#/notices" class:on={app.route.name === 'notices'} data-testid="menu-notices">
        notices{#if app.notices.length}&nbsp;<span class="count">({app.notices.length})</span>{/if}
      </a>
      <a href="#/search" class:on={app.route.name === 'search'}>search</a>
      <a href="#/calendar" class:on={app.route.name === 'calendar'}>
        calendar{#if near}&nbsp;<span class="count">({near})</span>{/if}
      </a>
      <a href="#/reminders" class:on={app.route.name === 'reminders'}>
        reminders{#if due}&nbsp;<span class="count">({due})</span>{/if}
      </a>
      <a href="#/tasks" class:on={app.route.name === 'tasks'}>
        tasks{#if fromTasks}&nbsp;<span class="count">({fromTasks})</span>{/if}
      </a>
      <a href="#/memory" class:on={app.route.name === 'memory'}>memory</a>
      <a href="#/personas" class:on={app.route.name === 'personas'}>personas</a>
      <a href="#/devices" class:on={app.route.name === 'devices'}>devices</a>
      {#if app.me.person.operator && !app.me.device.narrowed}
        <a href="#/people" class:on={app.route.name === 'people'}>people</a>
      {/if}
      <a href="#/settings" class:on={app.route.name === 'settings'}>settings</a>
      <button class="quiet signout-row" data-testid="menu-signout" onclick={signOut}>Sign out</button>
    </nav>
  </aside>

  <main class="main">
    {#if app.route.name === 'chat'}
      {#key app.route.id}
        <Chat id={app.route.id} />
      {/key}
    {:else if app.route.name === 'home'}
      <div class="centre">
        <div class="stack">
          <p class="status">Pick a conversation, or start one.</p>
          <p class="dim small">Answers come from <code>{app.me.model}</code>, running where this box's operator pointed it.</p>
        </div>
      </div>
    {:else}
      <div class="page">
        <div class="inner stack">
          <div><a class="back button quiet" href="#/">← back</a></div>
          {#if app.route.name === 'notices'}<Notices />
          {:else if app.route.name === 'search'}<Search />
          {:else if app.route.name === 'reminders'}<Reminders />
          {:else if app.route.name === 'calendar'}<Calendar />
          {:else if app.route.name === 'tasks'}<Tasks />
          {:else if app.route.name === 'memory'}<Memory />
          {:else if app.route.name === 'personas'}<Personas />
          {:else if app.route.name === 'devices'}<Devices />
          {:else if app.route.name === 'people'}<People />
          {:else if app.route.name === 'settings'}<Settings />
          {/if}
        </div>
      </div>
    {/if}
  </main>
</div>
