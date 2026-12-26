<script>
  import { tick, untrack } from 'svelte';
  import { api } from '../lib/api.js';
  import { render } from '../lib/markdown.js';
  import Picture from './Picture.svelte';
  import PushOffer from './PushOffer.svelte';
  import { app, go, guard, liveOf, loadOlder, loadTranscript, personaName, refreshConversations, send, timingsLong, timingsShort, tokens, touch } from '../lib/state.svelte.js';

  let { id } = $props();

  let error = $state('');
  let draft = $state('');
  let log = $state(null);
  let renaming = $state(false);
  let showActions = $state(false);
  let title = $state('');

  const t = $derived(app.transcripts[id]);
  const live = $derived(liveOf(id));
  const conv = $derived(t?.conversation);
  const ended = $derived(!!conv?.endedAt);

  // Which models may answer.
  const models = $derived(app.me?.models ?? []);

  // How much of the model's window this conversation fills.
  const ctx = $derived(t?.context);
  const fill = $derived(ctx && ctx.limit ? Math.min(1, ctx.used / ctx.limit) : 0);
  let showContext = $state(false);

  // The clock beside "working": it ticks only while a turn is running.
  let now = $state(Date.now());
  $effect(() => {
    if (!live.busy) return;
    now = Date.now();
    const tick = setInterval(() => (now = Date.now()), 1000);
    return () => clearInterval(tick);
  });
  const elapsed = $derived.by(() => {
    const s = Math.max(0, Math.floor((now - (live.since || now)) / 1000));
    return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`;
  });
  let keep = $state('');

  $effect(() => {
    loadTranscript(id).then(scrollDown, (err) => (error = err.status === 404 ? 'This conversation does not exist, or this device cannot see it.' : err.message));
  });

  // Follow the answer as it arrives, unless the person has scrolled up to
  // read something.
  $effect(() => {
    void live.text;
    void live.thinking;
    void t?.messages.length;
    if (log && log.scrollHeight - log.scrollTop - log.clientHeight < 160) scrollDown();
  });

  async function scrollDown() {
    await tick();
    if (log) log.scrollTop = log.scrollHeight;
  }

  async function submit(e) {
    e?.preventDefault();
    const text = draft.trim();
    const sent = picked;
    if (!ready || live.busy || ended) return;
    error = '';
    draft = '';
    picked = [];
    try {
      await send(id, text, sent.map((p) => p.id));
      scrollDown();
    } catch (err) {
      draft = text;
      picked = [...sent, ...picked];
      error = err.message;
    }
  }

  // Carries on a turn that used every tool call one message allows. What its
  // tools returned is already in the conversation, so this is all it takes.
  async function goOn() {
    if (live.busy || ended) return;
    error = '';
    try {
      await send(id, 'Go on.');
      scrollDown();
    } catch (err) {
      error = err.message;
    }
  }

  // The pictures that go with the next message. Each is sent to the box when
  // it is picked, so that what is shown here is the copy the model will be
  // given, and it waits there until the message is sent.
  let picked = $state([]);
  let picker = $state(null);
  let pickedSoFar = 0;
  const ready = $derived((draft.trim() || picked.length) && picked.every((p) => p.id));
  const picture = (p) => `/api/conversations/${id}/pictures/${p.number}`;

  // Which models can see is the operator's to say. Where none can there is
  // no button, and where this one cannot the button says so.
  const sees = $derived(!!models.find((m) => (conv?.model ? m.name === conv.model : m.default))?.images);
  const someSee = $derived(models.some((m) => m.images));
  const blind = () => {
    const others = models.filter((m) => m.images).map((m) => m.label);
    return `The model answering here cannot see pictures.${others.length ? ` ${others.join(', ')} can: choose it under More.` : ''}`;
  };

  async function pick(files) {
    error = '';
    if (!sees) {
      error = blind();
      return;
    }
    const { most, maxSize } = app.me.pictures;
    if (picked.length + files.length > most) {
      error = `A message takes at most ${most} pictures.`;
      return;
    }
    const to = id;
    // One after another: the box reads one at a time.
    const waiting = files.map((file) => ({ key: ++pickedSoFar, file }));
    picked = [...picked, ...waiting.map(({ key }) => ({ key }))];
    for (const { key, file } of waiting) {
      const here = () => to === id && picked.some((p) => p.key === key);
      if (!here()) continue; // taken off before its turn came
      try {
        if (file.size > maxSize) throw new Error(`${file.name || 'That picture'} is larger than ${size(maxSize)}, the most one picture may be.`);
        const got = await guard(() => api.upload(`/api/conversations/${to}/pictures`, file));
        if (here()) picked = picked.map((p) => (p.key === key ? { key, ...got } : p));
        else letGo(to, got.id);
      } catch (err) {
        if (!here()) continue;
        picked = picked.filter((p) => p.key !== key);
        error = err.message;
      }
    }
  }
  function choose(e) {
    const files = [...e.currentTarget.files];
    e.currentTarget.value = '';
    pick(files);
  }
  // A copied picture is pasted as one. A copy that has words in it too, as
  // from a document, is pasted as words.
  function paste(e) {
    const files = [...(e.clipboardData?.files ?? [])].filter((f) => f.type.startsWith('image/'));
    if (!files.length || e.clipboardData.types.includes('text/plain')) return;
    e.preventDefault();
    pick(files);
  }
  // The box lets go of it after an hour whether or not this arrives.
  const letGo = (conversation, picture) => api.post(`/api/conversations/${conversation}/pictures/waiting/${picture}/drop`).catch(() => {});
  function takeOff(p) {
    picked = picked.filter((x) => x.key !== p.key);
    error = '';
    if (p.id) letGo(id, p.id);
  }
  // Leaving the conversation leaves what was picked for it.
  $effect(() => {
    const was = id;
    return () => {
      for (const p of untrack(() => picked)) if (p.id) letGo(was, p.id);
      picked = [];
    };
  });

  // stop abandons the answer in flight. The conversation stays open, and
  // what had been written stays in it.
  async function stop() {
    error = '';
    try {
      await guard(() => api.post(`/api/conversations/${id}/stop`));
    } catch (err) {
      error = err.message;
    }
  }

  // condense asks for the older part of the conversation to be summarised
  // for the model now, keeping what its person says to keep.
  async function condense(e) {
    e.preventDefault();
    error = '';
    try {
      await guard(() => api.post(`/api/conversations/${id}/compact`, { keep: keep.trim() }));
      keep = '';
      showContext = false;
    } catch (err) {
      error = err.message;
    }
  }

  function onKey(e) {
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) submit(e);
  }

  async function act(fn) {
    error = '';
    try {
      await guard(fn);
      await Promise.all([loadTranscript(id), refreshConversations()]);
    } catch (err) {
      error = err.message;
    }
  }

  // Offered only where there is a choice to make.
  const setModel = (model) => act(() => api.post(`/api/conversations/${id}/model`, { model }));

  // Ending a disposable conversation deletes it, so there is nothing left
  // here to show.
  async function end() {
    if (!conv?.disposable) return act(() => api.post(`/api/conversations/${id}/end`));
    error = '';
    try {
      await guard(() => api.post(`/api/conversations/${id}/end`));
      delete app.transcripts[id];
      await refreshConversations();
      go('');
    } catch (err) {
      error = err.message;
    }
  }
  const clear = () => act(() => api.post(`/api/conversations/${id}/clear`));

  async function saveTitle(e) {
    e.preventDefault();
    renaming = false;
    await act(() => api.post(`/api/conversations/${id}/title`, { title }));
  }

  // Memories the persona has asked to have forgotten. Removing one cannot
  // be undone, so it takes the passkey as it does on the Memory page.
  let toForget = $state([]);
  async function loadForgetting() {
    const out = await api.get(`/api/conversations/${id}/forgetting`);
    toForget = out.records;
  }
  $effect(() => {
    void t?.forgetting;
    void live.busy;
    if (!conv || ended || conv.disposable) {
      toForget = [];
      return;
    }
    loadForgetting().catch(() => {});
  });
  async function settleForgetting(answer) {
    error = '';
    try {
      await answer();
      await loadForgetting();
    } catch (err) {
      error = err.message;
    }
  }
  const forgetIt = (r) => settleForgetting(() => touch('memory.remove', { persona: r.persona, id: r.id }));
  const keepIt = (r) => settleForgetting(() => guard(() => api.del(`/api/conversations/${id}/forgetting/${r.id}`)));

  // What this conversation's container may reach on the network, and what
  // is waiting for an answer. It starts with nothing.
  let net = $state(null);
  let showNetwork = $state(false);
  // The hosts left unticked in what is waiting.
  let unticked = $state({});
  // Asked again when the box says it changed and when a turn ends, which
  // is also when the operator allowing this person containers shows up.
  $effect(() => {
    void t?.network;
    void live.busy;
    if (!conv || ended || conv.disposable) {
      net = null;
      return;
    }
    api.get(`/api/conversations/${id}/network`).then(
      (out) => (net = out.container ? out : null),
      () => {},
    );
  });
  const asked = $derived(net?.asked ?? []);
  const granted = $derived(net?.granted ?? []);
  const chosen = $derived(asked.filter((h) => !unticked[h.host]).map((h) => h.host));

  // Letting a container reach a host is the one thing here that widens
  // what it can do, so it takes the passkey, and the approval names every
  // host again. Declining and taking back do not.
  async function allowHosts() {
    error = '';
    try {
      net = await touch('network.grant', { conversation: id, hosts: chosen });
      unticked = {};
    } catch (err) {
      error = err.message;
    }
  }
  async function declineHosts() {
    error = '';
    try {
      net = await guard(() => api.post(`/api/conversations/${id}/network/decline`, { hosts: asked.map((h) => h.host) }));
      unticked = {};
    } catch (err) {
      error = err.message;
    }
  }
  async function takeBack(h) {
    error = '';
    try {
      net = await guard(() => api.post(`/api/conversations/${id}/network/withdraw`, { host: h.host }));
    } catch (err) {
      error = err.message;
    }
  }

  // Giving the container a secret lets the persona use it, and a variable
  // lets it be read, so it takes the passkey. Taking one back does not.
  const given = $derived(net?.secrets ?? []);
  const logins = $derived(given.filter((x) => x.kind === 'login'));
  const keys = $derived(given.filter((x) => x.kind === 'ssh'));
  const handed = $derived(given.filter((x) => x.kind === 'variable'));
  // A login or a key brings its host with it, so the two lists may share one.
  const reached = $derived(new Set([...(net?.granted ?? []).map((h) => h.name), ...given.map((x) => x.reaches).filter(Boolean)]).size);
  const otherSecrets = $derived(net?.otherSecrets ?? []);
  let handOver = $state('');
  async function handSecret() {
    error = '';
    try {
      net = await touch('secret.grant', { conversation: id, names: [handOver] });
      handOver = '';
    } catch (err) {
      error = err.message;
    }
  }
  async function takeSecret(name) {
    error = '';
    try {
      net = await guard(() => api.post(`/api/conversations/${id}/secrets/withdraw`, { name }));
    } catch (err) {
      error = err.message;
    }
  }

  // The files in this conversation's container, and in its person's kept
  // directory, each opened one folder at a time. A file or a folder comes
  // out only as a download: what is in it was written by code, and this
  // page never shows it.
  let showFiles = $state(false);
  let files = $state({ '/work': null, '/keep': null });
  let open = $state({ '/work': '/work', '/keep': '/keep' });
  let sending = $state(false);
  async function openFolder(top, folder) {
    open[top] = folder;
    try {
      const got = await guard(() => api.get(`/api/conversations/${id}/files?folder=${encodeURIComponent(folder)}`));
      // Another folder may have been opened since this one was asked for.
      if (open[top] === folder) files[top] = { ...got, folder };
    } catch (err) {
      if (open[top] !== folder) return;
      // A command may have removed the folder that was open.
      if (err.status === 404 && folder !== top) return openFolder(top, top);
      error = err.message;
    }
  }
  async function loadFiles() {
    error = '';
    await Promise.all(Object.keys(open).map((top) => openFolder(top, open[top])));
  }
  // The way back up from a folder: each one above it, and itself.
  const trail = (top, folder) => {
    const parts = folder.slice(top.length).split('/').filter(Boolean);
    return [{ name: top, path: top }, ...parts.map((name, i) => ({ name, path: `${top}/${parts.slice(0, i + 1).join('/')}` }))];
  };
  const fileAt = (what, path) => `/api/conversations/${id}/files/${what}?path=${encodeURIComponent(path)}`;
  function toggleFiles() {
    showFiles = !showFiles;
    if (showFiles) loadFiles();
  }
  async function attach(e) {
    const picked = [...e.currentTarget.files];
    e.currentTarget.value = '';
    error = '';
    sending = true;
    try {
      for (const f of picked) {
        const most = files['/work']?.maxAttach;
        if (most && f.size > most) throw new Error(`${f.name} is larger than ${size(most)}, the most one file may be.`);
        await guard(() => api.upload(`/api/conversations/${id}/files?name=${encodeURIComponent(f.name)}`, f));
      }
    } catch (err) {
      error = err.message;
    }
    sending = false;
    const failed = error;
    open['/work'] = '/work'; // where what was attached is
    await loadFiles();
    error ||= failed;
  }
  // Deleting a kept file or folder removes it from every conversation, so it takes
  // the passkey.
  async function deleteKept(f) {
    error = '';
    try {
      await touch(f.folder ? 'kept.delete-folder' : 'kept.delete', { conversation: id, path: f.path });
      await loadFiles();
    } catch (err) {
      error = err.message;
    }
  }
  const size = (n) => (n >= 1 << 20 ? `${(n / (1 << 20)).toFixed(1)} MB` : n >= 1024 ? `${Math.round(n / 1024)} kB` : `${n} bytes`);

  // Deleting cannot be undone, so it takes the passkey. The approval says
  // what goes with the conversation.
  async function remove() {
    error = '';
    try {
      await touch('conversation.delete', { id });
      delete app.transcripts[id];
      await refreshConversations();
      go('');
    } catch (err) {
      error = err.message;
    }
  }

  // When each thing was said, in the reader's own time and manner of
  // writing it. The day is written once, where it changes.
  const clock = (at) => {
    const d = new Date(at);
    return at && !isNaN(d) ? d.toLocaleTimeString([], { timeStyle: 'short' }) : '';
  };
  const dayOf = (at) => {
    const d = new Date(at);
    return at && !isNaN(d) ? d.toDateString() : '';
  };
  const dayName = (at) => {
    const d = new Date(at);
    const year = d.getFullYear() === new Date().getFullYear() ? {} : { year: 'numeric' };
    return d.toLocaleDateString([], { weekday: 'long', day: 'numeric', month: 'long', ...year });
  };
  const messages = $derived(t?.messages ?? []);
  // The last reminder or alert set here, under which this device is offered
  // notifications if it would not otherwise be told.
  const offerAt = $derived(
    messages.findLast((m) => m.role === 'tool' && ((m.tool === 'remind' && m.content.startsWith('Arranged')) || (m.tool === 'calendar' && m.content.includes('Your person will be told'))))?.id,
  );
</script>

<!-- Where the time of the model call behind a message went: one line, opened for the rest. -->
{#snippet timings(m)}{#if m.timings}<details class="timings" data-testid="timings"><summary>{timingsShort(m.timings)}</summary><p>{timingsLong(m.timings)}</p></details>{/if}{/snippet}
{#snippet pictures(m)}{#if m.pictures?.length}<span class="pictures">{#each m.pictures as p (p.number)}<Picture src={picture(p)} name={`Picture ${p.number}${p.origin ? `, ${p.origin}` : ''}`} width={p.width} height={p.height} />{/each}</span>{/if}{/snippet}

<section class="chat">
  <header>
    <a class="back button quiet" href="#/" aria-label="Back">←</a>
    <div class="grow">
      {#if renaming}
        <form class="row" onsubmit={saveTitle}>
          <input bind:value={title} maxlength="120" aria-label="Title" />
          <button class="primary">Save</button>
        </form>
      {:else}
        <h2 class="clip">{conv?.title || 'Conversation'}</h2>
        <div class="who clip">{conv ? personaName(conv.persona) : ''}{conv?.disposable ? ' · disposable' : ''}{ended ? ' · ended' : ''}</div>
      {/if}
    </div>
    {#if ctx && !ended && !renaming}
      <button
        class="quiet meter"
        class:near={fill >= 0.8}
        data-testid="meter"
        aria-expanded={showContext}
        title="How much of the model's window this conversation fills"
        onclick={() => (showContext = !showContext)}
      >
        <span>{tokens(ctx.used)}{ctx.limit ? ` / ${tokens(ctx.limit)}` : ''}</span>
        {#if ctx.limit}<span class="bar"><span style:width={`${Math.round(fill * 100)}%`}></span></span>{/if}
      </button>
    {/if}
    {#if net && !renaming}
      <button
        class="quiet meter"
        data-testid="network"
        aria-expanded={showNetwork}
        title="What this conversation's container may reach on the network"
        onclick={() => (showNetwork = !showNetwork)}
      >
        <span>{reached ? `${reached} ${reached === 1 ? 'host' : 'hosts'}` : 'no network'}</span>
      </button>
    {/if}
    {#if net && !renaming}
      <button class="quiet meter" data-testid="files" aria-expanded={showFiles} title="The files in this conversation's container" onclick={toggleFiles}>
        <span>files</span>
      </button>
    {/if}
    {#if conv && !renaming}
      <button class="quiet more" data-testid="conv-more" aria-expanded={showActions} aria-controls="conv-actions" onclick={() => (showActions = !showActions)}>More</button>
      <!-- Choosing any of them puts the list away again. -->
      <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
      <div class="actions" id="conv-actions" class:open={showActions} onclick={(e) => e.target.tagName !== 'SELECT' && (showActions = false)}>
        {#if models.length > 1 && !ended && !conv.task}
          <select
            class="model"
            data-testid="conv-model"
            aria-label="The model that answers"
            title="The model that answers this conversation"
            value={conv.model ?? ''}
            disabled={live.busy}
            onchange={(e) => { showActions = false; setModel(e.currentTarget.value); }}
          >
            {#each models as m (m.name)}
              <option value={m.default ? '' : m.name}>{m.label}</option>
            {/each}
          </select>
        {/if}
        <button class="quiet" onclick={() => { title = conv.title; renaming = true; }}>Rename</button>
        {#if !ended}
          <button class="quiet" title="The persona starts fresh from here; what was said stays on the page" onclick={clear} disabled={live.busy}>Fresh start</button>
          {#if conv.disposable}
            <button class="quiet del" data-testid="conv-dispose" title="Finish this conversation and delete everything said in it" onclick={end}>End and delete</button>
          {:else}
            <button class="quiet" data-testid="conv-end" title="Finish this conversation. It stays readable." onclick={end}>End</button>
          {/if}
        {/if}
        {#if !conv.disposable}
          <button class="quiet del" data-testid="conv-delete" onclick={remove} disabled={live.busy}>Delete</button>
        {/if}
      </div>
    {/if}
  </header>

  {#if showContext && ctx && !ended}
    <div class="context" data-testid="context">
      <div class="inner">
        {#if ctx.limit}
          <p>
            The model is reading about <b>{ctx.used.toLocaleString()}</b> tokens of this conversation, {Math.round(fill * 100)}% of the way to
            <b>{ctx.limit.toLocaleString()}</b>. At that point the older parts are condensed into a summary by themselves. The model's window is
            {ctx.window.toLocaleString()}; the rest is kept free for its answer.
          </p>
          {#if !conv.task}
            <form class="col" onsubmit={condense}>
              <label for="keep" class="small dim">Condense now. The model keeps the recent part word for word and a summary of the rest; this page keeps everything.</label>
              <textarea id="keep" data-testid="keep" bind:value={keep} rows="2" maxlength="2000" placeholder="Anything the summary must hold on to (optional)"></textarea>
              <div class="row">
                <button class="primary" data-testid="condense" disabled={live.busy}>Condense now</button>
                <button type="button" class="quiet" onclick={() => (showContext = false)}>Close</button>
              </div>
            </form>
          {/if}
        {:else}
          <p>
            The model is reading about <b>{ctx.used.toLocaleString()}</b> tokens of this conversation. This box was not told the model's window
            (<code>context_window</code> in its configuration), so nothing is ever condensed and there is no limit to show.
          </p>
        {/if}
      </div>
    </div>
  {/if}

  {#if showNetwork && net}
    <div class="context" data-testid="network-panel">
      <div class="inner">
        {#if granted.length}
          <p>The container in this conversation may reach these, {logins.length || keys.length ? 'and the hosts it is signed in to below' : 'and nothing else'}. It ends with the conversation.</p>
          {#each granted as h (h.host)}
            <div class="row small">
              <code class="grow" data-testid="host-granted">{h.name}</code>
              <button class="quiet" data-testid="host-take-back" onclick={() => takeBack(h)}>Take back</button>
            </div>
          {/each}
        {:else if logins.length || keys.length}
          <p>The container in this conversation reaches only the hosts it is signed in to.</p>
        {:else}
          <p>
            The container in this conversation has no network. {conv ? personaName(conv.persona) : 'The persona'} can ask for hosts, and you are
            shown each one here before anything reaches it.
          </p>
        {/if}
        {#if logins.length}
          <p>It is signed in as you here. The login stays outside it, and to add it the box reads what they send each other.</p>
          {#each logins as x (x.name)}
            <div class="row small">
              <span class="grow" data-testid="login-given"><code>{x.host}</code> with {x.name}</span>
              <button class="quiet" data-testid="login-take-back" onclick={() => takeSecret(x.name)}>Take back</button>
            </div>
          {/each}
        {/if}
        {#if keys.length}
          <p>It can sign in over SSH here. The key stays outside it.</p>
          {#each keys as x (x.name)}
            <div class="row small">
              <span class="grow" data-testid="key-given"><code>{x.host}</code> with {x.name}</span>
              <button class="quiet" data-testid="key-take-back" onclick={() => takeSecret(x.name)}>Take back</button>
            </div>
          {/each}
        {/if}
        {#if handed.length}
          <p>Each command there is handed these secrets of yours as variables. {conv ? personaName(conv.persona) : 'The persona'} can read them.</p>
          {#each handed as x (x.name)}
            <div class="row small">
              <code class="grow" data-testid="secret-handed">${x.name}</code>
              <button class="quiet" data-testid="secret-take-back" onclick={() => takeSecret(x.name)}>Take back</button>
            </div>
          {/each}
        {/if}
        {#if given.length || otherSecrets.length}
          {#if !given.length}<p>It is given none of your secrets.</p>{/if}
          {#if otherSecrets.length && net.canGrant}
            <div class="row small">
              <select class="grow" data-testid="secret-choose" bind:value={handOver} aria-label="A secret to give it">
                <option value="">Give it a secret…</option>
                {#each otherSecrets as x (x.name)}
                  <option value={x.name}>{x.name}{x.kind === 'variable' ? ', as a variable' : `, signs in to ${x.host}`}</option>
                {/each}
              </select>
              <button data-testid="secret-hand" disabled={!handOver || live.busy} onclick={handSecret}>Give with passkey</button>
            </div>
          {/if}
        {/if}
        <div class="row"><button type="button" class="quiet" onclick={() => (showNetwork = false)}>Close</button></div>
      </div>
    </div>
  {/if}

  {#if showFiles && net}
    <div class="context files" data-testid="files-panel">
      <div class="inner">
        <p>
          Files in this conversation's container. Those under <code>/work</code> go when the conversation ends, or after 30 days with nothing done in it; those under <code>/keep</code> are
          in every conversation of yours until you delete them.
        </p>
        {#each Object.entries(files) as [top, list] (top)}
          {#if list}
            <div class="folder" data-testid={`folder-${top.slice(1)}`}>
              <div class="row small host">
                <span class="grow trail" data-testid="folder-trail">
                  {#each trail(top, list.folder) as step, i (step.path)}
                    {#if i}<span class="dim">/</span>{/if}
                    {#if step.path === list.folder}
                      <code>{step.name}</code>
                    {:else}
                      <button class="name" data-testid="folder-up" onclick={() => openFolder(top, step.path)}><code>{step.name}</code></button>
                    {/if}
                  {/each}
                </span>
                {#if list.files.length}
                  <a class="button quiet" data-testid="folder-download" href={fileAt('download-folder', list.folder)} download title="This folder and everything in it, as one .tar.gz file">Download folder</a>
                {/if}
              </div>
              <div class="entries">
              {#each list.files as f (f.path)}
                <div class="row small host">
                  {#if f.folder}
                    <button class="name grow" data-testid="folder" onclick={() => openFolder(top, f.path)}><code>{f.name}/</code></button>
                    {#if f.kept && list.canDelete}
                      <button class="quiet del" data-testid="folder-delete" onclick={() => deleteKept(f)} disabled={live.busy}>Delete…</button>
                    {/if}
                  {:else}
                    <code class="grow" data-testid="file">{f.name}</code>
                    <span class="dim">{size(f.size)}</span>
                    <a class="button quiet" data-testid="file-download" href={fileAt('download', f.path)} download={f.name}>Download</a>
                    {#if f.kept && list.canDelete}
                      <button class="quiet del" data-testid="file-delete" onclick={() => deleteKept(f)} disabled={live.busy}>Delete…</button>
                    {/if}
                  {/if}
                </div>
              {:else}
                <p class="dim small">{list.folder === top ? 'Nothing here yet.' : 'This folder is empty.'}</p>
              {/each}
              </div>
              {#if list.more}
                <p class="dim small" data-testid="folder-more">There is more in this folder than is listed here: at most 500 folders, and the 500 newest files. Download the folder to have all of it.</p>
              {/if}
            </div>
          {/if}
        {/each}
        <div class="row">
          <label class="button" class:disabled={sending || live.busy}>
            {sending ? 'Sending…' : 'Attach a file'}
            <input type="file" multiple hidden data-testid="file-attach" onchange={attach} disabled={sending || live.busy} />
          </label>
          <button type="button" class="quiet" onclick={loadFiles}>Refresh</button>
          <button type="button" class="quiet" onclick={() => (showFiles = false)}>Close</button>
        </div>
        <p class="dim small">
          An attached file arrives in <code>/work</code>; tell {conv ? personaName(conv.persona) : 'the persona'} its name.
          {sees ? 'It can look at a picture there.' : 'The model answering here cannot see pictures, so it can only work on one with commands.'} What you download was
          written by code: open it as you would a file from anywhere else.
        </p>
      </div>
    </div>
  {/if}

  {#if asked.length}
    <div class="context" data-testid="network-asked">
      <div class="inner">
        <p>
          The container in this conversation wants to reach {asked.length === 1 ? 'this host' : 'these hosts'}. Code running in it can send
          anything in the container to a host you allow.
        </p>
        {#each asked as h (h.host)}
          <label class="row small host">
            {#if net.canGrant}
              <input type="checkbox" data-testid="host-tick" checked={!unticked[h.host]} onchange={(e) => (unticked[h.host] = !e.currentTarget.checked)} />
            {/if}
            <code data-testid="host-asked">{h.name}</code>
            <span class="grow dim">
              {h.tried ? 'tried and was refused' : `asked for by ${conv ? personaName(conv.persona) : 'the persona'}`} ·
              {h.known ? 'you have allowed it before' : 'new to you'}
            </span>
          </label>
        {/each}
        <div class="row">
          {#if net.canGrant}
            <button class="primary" data-testid="hosts-allow" disabled={!chosen.length} onclick={allowHosts}>Allow with passkey</button>
          {:else}
            <span class="dim small grow">This device is limited to some of your personas, so it cannot allow a host. Use one that reaches all of them.</span>
          {/if}
          <button class="quiet" data-testid="hosts-decline" onclick={declineHosts}>Not now</button>
        </div>
      </div>
    </div>
  {/if}

  {#if toForget.length}
    <div class="context files" data-testid="forgetting">
      <div class="inner">
        <p>{conv ? personaName(conv.persona) : 'The persona'} asks to forget {toForget.length === 1 ? 'this' : 'these'}. It cannot be brought back.</p>
        {#each toForget as r (r.id)}
          <div data-testid="forget-ask">
            <strong>{r.title}</strong> <span class="dim small">{new Date(r.createdAt).toLocaleDateString()}</span>
            {#if r.body}<div class="body small">{r.body}</div>{/if}
            <div class="row">
              <button class="primary" data-testid="forget-allow" onclick={() => forgetIt(r)}>Forget with passkey</button>
              <button class="quiet" data-testid="forget-keep" onclick={() => keepIt(r)}>Keep it</button>
            </div>
          </div>
        {/each}
      </div>
    </div>
  {/if}

  <div class="log" bind:this={log}>
    <div class="inner">
      {#if t?.more}
        <div><button class="quiet" onclick={() => loadOlder(id)}>Show earlier messages</button></div>
      {:else if conv?.disposable}
        <div class="seam day" data-testid="disposable-note">
          Disposable. {conv ? personaName(conv.persona) : 'The persona'} has no tools here and remembers nothing from it. It is deleted when you end it,
          after four hours with nothing said, or if the box restarts.
        </div>
      {/if}
      {#each messages as m, i (m.id)}
        {#if dayOf(m.at) && (i === 0 || dayOf(m.at) !== dayOf(messages[i - 1].at))}
          <div class="seam day" data-testid="day">{dayName(m.at)}</div>
        {/if}
        {#if m.role === 'user'}
          <div class="msg user">{@render pictures(m)}{m.content}{#if clock(m.at)}<time class="when" datetime={m.at}>{clock(m.at)}</time>{/if}</div>
        {:else if m.role === 'assistant'}
          <!-- render() reduces the markup to a short list of harmless elements -->
          <div class="msg assistant md">{@html render(m.content)}</div>
          {#if clock(m.at)}<time class="when" datetime={m.at}>{clock(m.at)}{#if m.model && models.length > 1}&nbsp;· {m.model}{/if}</time>{/if}
          {@render timings(m)}
        {:else if m.role === 'tool'}
          <details class="msg tool">
            <summary>used {m.tool || 'a tool'}</summary>
            <pre>{m.content}</pre>
          </details>
          {#if m.id === offerAt && !conv?.disposable}<PushOffer />{/if}
          <!-- What it looked at is in the open: its person sees what it saw. -->
          {@render pictures(m)}
          {@render timings(m)}
        {:else if m.role === 'thinking'}
          <details class="msg tool thinking">
            <summary>thought</summary>
            <pre>{m.content}</pre>
          </details>
        {:else if m.role === 'done'}
          <div class="seam done" data-testid="finished">{m.content}</div>
        {:else if m.role === 'cleared'}
          <div class="seam">fresh start: the persona does not see what is above this line</div>
        {:else if m.role === 'note'}
          <div class="seam">
            {m.content}
            {#if m.goOn && i === messages.length - 1 && !live.busy && !ended}
              <button class="quiet" data-testid="go-on" onclick={goOn}>Go on</button>
            {/if}
          </div>
        {/if}
      {/each}
      {#if live.thinking}
        <!-- Closed unless its person opens it; it stays as they left it while the thinking arrives. -->
        <details class="msg tool thinking" data-testid="thinking">
          <summary>thinking…</summary>
          <pre>{live.thinking}</pre>
        </details>
      {/if}
      {#if live.text}
        <div class="msg assistant md" data-testid="streaming">{@html render(live.text)}</div>
      {/if}
      {#if live.error}<div class="notice-bar bad">{live.error}</div>{/if}
      {#if error}<div class="notice-bar bad">{error}</div>{/if}
    </div>
  </div>

  {#if live.busy}
    <!-- Outside the log, so it shows however far up its person has scrolled. -->
    <div class="working" data-testid="busy" role="status">
      <div class="inner">
        <span class="pulse" aria-hidden="true"></span>
        <span class="grow">
          {#if live.condensing}Condensing the earlier parts
          {:else if live.tool}Using {live.tool}
          {:else if live.waiting}Waiting for the model, which is answering somebody else
          {:else if live.text}Writing
          {:else if live.thinking}Thinking
          {:else}Waiting for the model server
          {/if}
        </span>
        <span class="dim">{#if live.steps}{live.steps} tool {live.steps === 1 ? 'call' : 'calls'} · {/if}{elapsed}</span>
      </div>
    </div>
  {/if}
  {#if conv && !ended && conv.task}
    <!-- A run of a task takes no messages. While it is going it can be stopped. -->
    <div class="composer">
      <div class="inner">
        <span class="grow dim small">This is a run of a task. It answers its task and nobody else.</span>
        {#if live.busy}<button type="button" data-testid="stop" onclick={stop}>Stop</button>{/if}
      </div>
    </div>
  {:else if conv && !ended}
    <form class="composer" onsubmit={submit}>
      {#if picked.length}
        <div class="picked" data-testid="picked">
          {#each picked as p, i (p.key)}
            <div class="one">
              {#if p.id}
                <Picture src={`/api/conversations/${id}/pictures/waiting/${p.id}`} name={`picture ${i + 1} to send`} width={p.width} height={p.height} most={72} />
              {:else}
                <span class="reading dim small" role="status">Reading…</span>
              {/if}
              <button type="button" class="quiet" data-testid="picture-off" aria-label={`Take off picture ${i + 1}`} title="Take it off" onclick={() => takeOff(p)}>×</button>
            </div>
          {/each}
        </div>
      {/if}
      <div class="inner">
        {#if someSee}
          <button type="button" class="quiet icon" data-testid="picture-pick" data-sees={sees} aria-label="Add a picture" title="Send a picture with your message" onclick={() => (sees ? picker.click() : (error = blind()))}>
            <svg viewBox="0 0 24 24" aria-hidden="true"><rect x="3" y="4.5" width="18" height="15" rx="2.5" /><circle cx="8.5" cy="9.5" r="1.6" /><path d="M3.5 17l5-5 4 4 2.5-2.5 5.5 5.5" /></svg>
          </button>
          <!-- The formats are named, and not any image: a phone that keeps
               its photos in another then hands over a JPEG. -->
          <input type="file" accept="image/jpeg,image/png,image/webp,image/gif" multiple hidden data-testid="picture-file" bind:this={picker} onchange={choose} />
        {/if}
        <textarea data-testid="composer" bind:value={draft} onpaste={paste} onkeydown={onKey} rows="1" placeholder={`Say something to ${personaName(conv.persona)}`}></textarea>
        {#if live.busy}
          <button type="button" data-testid="stop" title="Stop this answer. What has been written stays." onclick={stop}>Stop</button>
        {:else}
          <button class="primary" data-testid="send" disabled={!ready}>Send</button>
        {/if}
      </div>
    </form>
  {/if}
</section>
