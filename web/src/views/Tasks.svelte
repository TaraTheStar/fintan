<script>
  import Intro from './Intro.svelte';
  import { api } from '../lib/api.js';
  import { app, guard, personaName, refreshConversations, refreshNotices, touch } from '../lib/state.svelte.js';

  let tasks = $state([]);
  // Runs left behind by tasks that have since been removed.
  let removed = $state([]);
  let proposals = $state([]);
  let error = $state('');
  let saved = $state('');

  // editing is a task id, 'new', or ''.
  let editing = $state('');
  let persona = $state('');
  let name = $state('');
  let prompt = $state('');
  let form = $state('daily');
  let value = $state('');
  // What the task runs in a container: '', 'script' or 'shell'.
  let code = $state('');
  let script = $state('');
  let hosts = $state('');
  let keeps = $state(false);
  // The names of the secrets each run is given, and every one this person has.
  let handed = $state([]);
  let mySecrets = $state([]);
  // Whether this device may make a task that runs code.
  let mayCode = $state(false);

  const zone = Intl.DateTimeFormat().resolvedOptions().timeZone || '';
  const notices = $derived(app.notices.filter((n) => n.kind !== 'reminder'));

  async function load() {
    try {
      const out = await guard(() => api.get('/api/tasks'));
      tasks = out.tasks;
      proposals = out.proposals;
      removed = out.removed || [];
      mayCode = !!out.code;
      mySecrets = out.secrets || [];
    } catch (err) {
      error = err.message;
    }
  }
  $effect(() => {
    // A run finishing or a persona proposing arrives as a notice.
    void app.notices.length;
    load();
  });

  const pad = (n) => String(n).padStart(2, '0');
  // local renders an instant the way a datetime-local field holds it.
  function local(s) {
    const d = new Date(s);
    return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }

  function open(t) {
    error = '';
    saved = '';
    if (!t) {
      editing = 'new';
      persona = app.me.personas[0]?.id || '';
      name = '';
      prompt = '';
      form = 'daily';
      value = '07:30';
      code = '';
      script = '';
      hosts = '';
      keeps = false;
      handed = [];
      return;
    }
    editing = t.id;
    persona = t.persona;
    name = t.name;
    prompt = t.prompt;
    form = t.kind === 'once' ? 'at' : t.kind;
    value = t.kind === 'once' ? local(t.nextFire) : t.spec;
    code = t.code || '';
    script = t.script || '';
    hosts = (t.hosts || []).join('\n');
    keeps = !!t.keeps;
    // One the task has lost is left unticked: saving says what it is given now.
    handed = (t.secrets || []).filter((n) => !(t.missing || []).includes(n) && mySecrets.some((x) => x.name === n));
  }

  // What the task runs, as the box reads it. The script goes as written: the
  // approval shows it to the byte.
  function runs() {
    if (!code) return {};
    const out = { code, keeps, hosts: hosts.split(/[\s,]+/).filter(Boolean), secrets: handed };
    if (code === 'script') out.script = script;
    return out;
  }

  function pick(next) {
    form = next;
    value = { daily: '07:30', every: '1d', cron: '0 9 * * mon-fri', at: '' }[next];
  }

  // The schedule as the box reads it. Wall-clock forms carry this browser's
  // zone, so "07:30" means the person's morning and not the box's.
  function schedule() {
    const out = { [form]: value.trim() };
    if (form !== 'every') out.tz = zone;
    return out;
  }

  async function save(e) {
    e.preventDefault();
    error = '';
    try {
      if (editing === 'new') await touch('task.create', { persona, name, prompt, ...schedule(), ...runs() });
      else await touch('task.edit', { id: editing, name, prompt, ...schedule(), ...runs() });
      saved = `Saved ${name}.`;
      editing = '';
      await load();
    } catch (err) {
      error = err.message;
    }
  }

  // act runs one change and reloads, showing what went wrong if it did.
  async function act(fn) {
    error = '';
    saved = '';
    try {
      await fn();
      // Settling a proposal settles the notice about it.
      await Promise.all([load(), refreshNotices()]);
    } catch (err) {
      error = err.message;
    }
  }

  const approve = (p) => act(() => touch(p.task ? 'task.edit' : 'task.create', { proposal: p.id }));
  const dismiss = (p) => act(() => guard(() => api.del(`/api/task-proposals/${p.id}`)));
  const pause = (t) => act(() => guard(() => api.post(`/api/tasks/${t.id}/pause`)));
  const resume = (t) => act(() => touch('task.resume', { id: t.id }));
  const remove = (t) => act(() => guard(() => api.del(`/api/tasks/${t.id}`)));
  const runNow = (t) =>
    act(async () => {
      await guard(() => api.post(`/api/tasks/${t.id}/run`));
      saved = `${t.name} will run now. You are told when it has something to say.`;
    });
  const read = (n) =>
    act(async () => {
      await guard(() => api.post(`/api/notices/${n.id}/read`));
      await Promise.all([refreshNotices(), refreshConversations()]);
    });

  // How many of a task's runs are listed before the rest fold away.
  const recent = 3;

  // What a task's runs are given, with logins told from variables. A host a
  // run is signed in to is one it reaches, whether or not it was listed.
  const loginsOf = (t) => (t.uses || []).filter((x) => x.kind !== 'variable');
  const handedTo = (t) => (t.secrets || []).filter((n) => !loginsOf(t).some((x) => x.name === n));
  const reachedBy = (t) => [...new Set([...(t.hosts || []), ...loginsOf(t).map((x) => x.reaches)])];

  // How a run ended, in a few words, or what it said.
  function outcome(r) {
    if (r.busy) return 'running now';
    return { quiet: 'nothing to report', failed: 'did not finish', stopped: 'stopped' }[r.outcome] || r.said || 'said nothing';
  }

  const when = (s) => new Date(s).toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' });
</script>

{#snippet runsCode(t)}
  {#if t.code}
    <div class="small" data-testid="task-code">
      <span class="gold">{t.code === 'script' ? 'Runs a script in a container' : 'Has a shell in a container'}</span>
      <span class="dim">
        · {reachedBy(t).length ? `reaches ${reachedBy(t).join(', ')}` : 'no network'}
        · {t.keeps ? 'keeps a directory between runs' : 'keeps nothing between runs'}
        {#if loginsOf(t).length}· signed in to {loginsOf(t).map((x) => `${x.host} with ${x.name}`).join(', ')}{/if}
        {#if handedTo(t).length}· handed {handedTo(t).join(', ')}{/if}
      </span>
    </div>
    {#if t.missing?.length}
      <div class="small bad" data-testid="task-missing">
        It was given {t.missing.join(', ')}, which you have removed since. It runs nothing until you edit it.
      </div>
    {/if}
    {#if t.code === 'script'}
      <details>
        <summary class="small dim">The script</summary>
        <pre class="script" data-testid="task-script">{t.script}</pre>
      </details>
    {/if}
  {/if}
{/snippet}

{#snippet side(label, t)}
  <div data-testid={`side-${label.toLowerCase()}`}>
    <div class="small gold">{label}</div>
    <strong>{t.name}</strong>
    <div class="small dim">{t.recurrence}</div>
    <div class="body">{t.prompt}</div>
    {@render runsCode(t)}
  </div>
{/snippet}

{#snippet run(r)}
  <div class="run small">
    <a data-testid="task-run-link" href={`#/c/${r.conversation}`}>{when(r.at)}</a>
    {#if r.name}<span>{r.name} · {personaName(r.persona)}</span>{/if}
    <span class="dim clip grow" class:bad={r.outcome === 'failed'}>{outcome(r)}</span>
  </div>
{/snippet}

<h1>Tasks</h1>
<Intro>
  A task is something a persona does by itself at a time you set: you write what it is to do, and it tells you when it
  has something to say. It runs with nobody there, so it can only read the web and its memory and add to its memory{#if mayCode},
    unless you give it a script to run or a shell, in a container made for each run{/if}.
  Making one, changing one, or setting a stopped one going again takes your passkey. Stopping one never does.
</Intro>
{#if error}<p class="bad small" data-testid="task-error">{error}</p>{/if}
{#if saved}<p class="ok small">{saved}</p>{/if}

{#if notices.length}
  <h2>To read</h2>
  <div class="card">
    {#each notices as n (n.id)}
      <div class="item" data-testid="task-notice">
        <div class="row">
          <h3 class="grow">{n.title}</h3>
          <span class="dim small">{when(n.createdAt)}</span>
          <button onclick={() => read(n)}>Done</button>
        </div>
        <div class="body">{n.body}</div>
        <div class="small dim">
          {personaName(n.persona)}{#if n.conversation}&nbsp;·
            <a href={`#/c/${n.conversation}`}>{n.kind === 'task' ? 'the run' : 'the conversation'}</a>{/if}
        </div>
      </div>
    {/each}
  </div>
{/if}

{#if proposals.length}
  <h2>Proposed</h2>
  <p class="dim">A persona suggested these. None of them does or changes anything unless you approve it.</p>
  <div class="card">
    {#each proposals as p (p.id)}
      <div class="item" data-testid="task-proposal">
        <div class="row">
          <h3 class="grow">{p.name}</h3>
          {#if !p.stale}<button class="primary" data-testid="proposal-approve" onclick={() => approve(p)}>Approve with passkey</button>{/if}
          <button class="quiet" data-testid="proposal-dismiss" onclick={() => dismiss(p)}>Dismiss</button>
        </div>
        {#if p.stale}
          <div class="small bad" data-testid="proposal-stale">
            The task has been changed since {personaName(p.persona)} proposed this, so it cannot be approved. Ask again if you
            still want it.
          </div>
        {:else if p.task}
          {@const now = tasks.find((t) => t.id === p.task)}
          <div class="small" data-testid="proposal-changes">
            {personaName(p.persona)} would change {p.changes}.
          </div>
          <div class="sides">
            {#if now}{@render side('Now', now)}{/if}
            {@render side('Proposed', p)}
          </div>
        {:else}
          <div class="body">{p.prompt}</div>
          {@render runsCode(p)}
          <div class="small dim">{personaName(p.persona)} · {p.recurrence}</div>
        {/if}
      </div>
    {/each}
  </div>
{/if}

<h2>Yours</h2>
<div class="card">
  {#each tasks as t (t.id)}
    <!-- Folded, a task still says all that may need its person: whether it is
         going, how it last went, and that it cannot run. -->
    <details class="item fold" data-testid="task">
      <summary data-testid="task-fold">
        <h3>{t.name}</h3>
        <span class="small dim">
          {personaName(t.persona)} · {t.recurrence}
          {#if t.paused}
            · <span class="gold" data-testid="task-stopped"
              >{t.failures >= 3 ? 'stopped after three failed runs' : t.once ? 'has run' : 'stopped'}</span
            >
          {:else}
            · next {when(t.nextFire)}
          {/if}
        </span>
        {#if t.missing?.length}
          <span class="small bad">Runs nothing until you edit it</span>
        {:else if t.runs.length}
          <span class="small dim clip last" class:bad={t.runs[0].outcome === 'failed'} data-testid="task-last"
            >{when(t.runs[0].at)}: {outcome(t.runs[0])}</span
          >
        {/if}
      </summary>
      <div class="row wrap actions">
        {#if t.paused}
          {#if !t.once}<button data-testid="task-resume" onclick={() => resume(t)}>Set going with passkey</button>{/if}
        {:else}
          {#if !t.once}<button class="quiet" data-testid="task-run" onclick={() => runNow(t)}>Run now</button>{/if}
          <button class="quiet" data-testid="task-pause" onclick={() => pause(t)}>Stop</button>
        {/if}
        <button class="quiet" data-testid="task-edit" onclick={() => open(t)}>Edit</button>
        <button class="quiet" data-testid="task-remove" onclick={() => remove(t)}>Remove</button>
      </div>
      <div class="body">{t.prompt}</div>
      {@render runsCode(t)}
      {#if t.runs.length}
        <div class="runs" data-testid="task-runs">
          {#each t.runs.slice(0, recent) as r (r.conversation)}{@render run(r)}{/each}
          {#if t.runs.length > recent}
            <details>
              <summary class="small dim">{t.runs.length - recent} earlier {t.runs.length - recent === 1 ? 'run' : 'runs'}</summary>
              {#each t.runs.slice(recent) as r (r.conversation)}{@render run(r)}{/each}
            </details>
          {/if}
        </div>
      {/if}
    </details>
  {:else}
    <div class="dim small it">None yet.</div>
  {/each}
</div>

{#if removed.length}
  <h2>Runs of removed tasks</h2>
  <p class="dim">A removed task's runs stay until you delete them, each from its own page.</p>
  <div class="card">
    <div class="item runs">
      {#each removed as r (r.conversation)}{@render run(r)}{/each}
    </div>
  </div>
{/if}

{#if editing}
  <form class="card" onsubmit={save}>
    <h2>{editing === 'new' ? 'A new task' : 'Change task'}</h2>
    {#if editing === 'new'}
      <div class="field" style:margin-top=".8rem">
        <label for="tpersona">Persona</label>
        <select id="tpersona" data-testid="task-persona" bind:value={persona}>
          {#each app.me.personas as p (p.id)}<option value={p.id}>{p.name}</option>{/each}
        </select>
      </div>
    {/if}
    <div class="field" style:margin-top={editing === 'new' ? null : '.8rem'}>
      <label for="tname">Name</label>
      <input id="tname" data-testid="task-name" bind:value={name} required maxlength="64" autocomplete="off" />
    </div>
    <div class="field">
      <label for="tprompt">What it is to do</label>
      <textarea
        id="tprompt"
        data-testid="task-prompt"
        bind:value={prompt}
        rows="6"
        required
        maxlength="4000"
        placeholder="Written as you would ask it. Say what to look at and what is worth telling you."
      ></textarea>
    </div>
    <div class="field">
      <label for="tform">When</label>
      <div class="row">
        <select id="tform" data-testid="task-form" value={form} onchange={(e) => pick(e.currentTarget.value)}>
          <option value="daily">Every day at</option>
          <option value="every">Every</option>
          <option value="at">Once, at</option>
          <option value="cron">On a cron schedule</option>
        </select>
        {#if form === 'daily'}
          <input class="grow" type="time" data-testid="task-value" bind:value required />
        {:else if form === 'at'}
          <input class="grow" type="datetime-local" data-testid="task-value" bind:value required />
        {:else}
          <input class="grow" data-testid="task-value" bind:value required autocomplete="off" />
        {/if}
      </div>
      <div class="small dim">
        {#if form === 'every'}An interval such as 6h or 1d. No more often than every 15 minutes.
        {:else if form === 'cron'}Five fields, read in {zone || "the box's time zone"}. No more often than every 15 minutes.
        {:else}Read in {zone || "the box's time zone"}.{/if}
      </div>
    </div>
    {#if mayCode || code}
      <div class="field">
        <label for="tcode">Code</label>
        <select id="tcode" data-testid="task-code-kind" bind:value={code}>
          <option value="">Runs none</option>
          <option value="script">Runs a script you write here</option>
          <option value="shell">Gives the persona a shell</option>
        </select>
        <div class="small dim">
          {#if code === 'script'}
            The script runs in a container made for each run, and the persona reads what it printed. It cannot change
            what runs.
          {:else if code === 'shell'}
            The persona writes and runs what it decides to, in a container made for each run. What it reads during a
            run can steer what it runs.
          {:else}The persona reads the web and its memory, and runs nothing.{/if}
        </div>
      </div>
      {#if code === 'script'}
        <div class="field">
          <label for="tscript">The script</label>
          <textarea
            id="tscript"
            class="mono"
            data-testid="task-script-text"
            bind:value={script}
            rows="8"
            required
            maxlength="16384"
            spellcheck="false"
            placeholder="#!/bin/sh"
          ></textarea>
        </div>
      {/if}
      {#if code}
        <div class="field">
          <label for="thosts">Hosts it may reach</label>
          <textarea
            id="thosts"
            class="mono"
            data-testid="task-hosts"
            bind:value={hosts}
            rows="2"
            spellcheck="false"
            placeholder="None: no network"
          ></textarea>
          <div class="small dim">
            One to a line, each named exactly. A run reaches these and nothing else, and can send them anything in its
            container. Adding one later is changing the task.
          </div>
        </div>
        <label class="row small">
          <input type="checkbox" data-testid="task-keeps" bind:checked={keeps} />
          <span>Give it a directory of its own that one run leaves for the next</span>
        </label>
        {#if mySecrets.length}
          <div class="field">
            <span class="label">Secrets each run is given</span>
            {#each mySecrets as x (x.name)}
              <label class="row small">
                <input type="checkbox" data-testid="task-secret" value={x.name} bind:group={handed} />
                <code>{x.name}</code>
                <span class="dim">{x.kind === 'variable' ? 'as a variable' : `signs in to ${x.host}`}</span>
              </label>
            {/each}
            <div class="small dim">
              The task keeps a copy of each that the box can read with nobody there.
              {#if code === 'shell'}The persona can read a variable, and cannot read a login.{/if}
            </div>
          </div>
        {/if}
      {/if}
    {/if}
    {#if error}<p class="bad small">{error}</p>{/if}
    <div class="row">
      <button class="primary" data-testid="task-save">Save with passkey</button>
      <button type="button" class="quiet" onclick={() => (editing = '')}>Cancel</button>
    </div>
  </form>
{:else if app.me.personas.length}
  <div><button data-testid="task-new" onclick={() => open(null)}>New task</button></div>
{/if}
