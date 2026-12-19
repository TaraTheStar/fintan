<script>
  import { api } from '../lib/api.js';
  import { app, guard, personaName, refreshNotices, touch } from '../lib/state.svelte.js';

  const pad = (n) => String(n).padStart(2, '0');
  // A day as the box writes one, on this device's clock.
  const dayOf = (d) => `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
  const fromDay = (s) => {
    const [y, m, d] = s.split('-').map(Number);
    return new Date(y, m - 1, d);
  };
  const zone = Intl.DateTimeFormat().resolvedOptions().timeZone || '';

  const today = dayOf(new Date());
  let month = $state(new Date(new Date().getFullYear(), new Date().getMonth(), 1));
  let picked = $state(today);
  let events = $state([]);
  let more = $state(false);
  let error = $state('');
  let query = $state('');
  let found = $state(null);
  // The event being written: null, or the fields of the form. id is 0 for
  // a new one.
  let form = $state(null);
  let saving = $state(false);
  let removing = $state('');
  // What was left out of a repeating event in the month shown, and the one
  // time of an event being moved by itself.
  let leftOut = $state([]);
  let one = $state(null);
  // What was removed and is still kept, so that it can be put back.
  let removed = $state([]);
  let keptDays = $state(30);
  // The outside calendars brought in by their links, and the form for one more.
  let links = $state([]);
  let linkLimit = $state(8);
  let adding = $state(null);
  let fetching = $state(0);

  // Weeks start where this device's language starts them, and on Monday
  // where it does not say.
  const firstDay = (() => {
    try {
      const loc = new Intl.Locale(navigator.language);
      const info = loc.getWeekInfo ? loc.getWeekInfo() : loc.weekInfo;
      return info ? info.firstDay % 7 : 1;
    } catch {
      return 1;
    }
  })();

  // The six weeks the month is drawn in.
  const cells = $derived.by(() => {
    const start = new Date(month);
    start.setDate(1 - ((start.getDay() - firstDay + 7) % 7));
    return Array.from({ length: 42 }, (_, i) => {
      const d = new Date(start);
      d.setDate(start.getDate() + i);
      return { day: dayOf(d), date: d.getDate(), out: d.getMonth() !== month.getMonth() };
    });
  });
  const weekdays = $derived(
    cells.slice(0, 7).map((c) => fromDay(c.day).toLocaleDateString([], { weekday: 'short' })),
  );

  // The days an occurrence covers, on this device's clock.
  function daysOf(e) {
    let first, last;
    if (e.allDay) {
      first = fromDay(e.start);
      last = fromDay(e.end);
    } else {
      const at = new Date(e.at);
      const ends = new Date(e.ends);
      first = new Date(at.getFullYear(), at.getMonth(), at.getDate());
      last = new Date(ends.getFullYear(), ends.getMonth(), ends.getDate());
      // Something that ends at midnight does not reach into the next day.
      if (ends > at && ends.getHours() === 0 && ends.getMinutes() === 0) last.setDate(last.getDate() - 1);
    }
    const out = [];
    for (const d = first; d <= last && out.length < 400; d.setDate(d.getDate() + 1)) out.push(dayOf(d));
    return out;
  }
  const byDay = $derived.by(() => {
    const map = {};
    for (const e of events) for (const d of daysOf(e)) (map[d] ||= []).push(e);
    return map;
  });
  const dayEvents = $derived(byDay[picked] || []);
  const dayLeftOut = $derived(leftOut.filter((e) => e.original.slice(0, 10) === picked));

  async function load() {
    const from = fromDay(cells[0].day);
    const to = fromDay(cells[41].day);
    to.setDate(to.getDate() + 1);
    try {
      const out = await guard(() =>
        api.get(`/api/calendar?from=${encodeURIComponent(from.toISOString())}&to=${encodeURIComponent(to.toISOString())}`),
      );
      events = out.events;
      leftOut = out.leftOut || [];
      more = out.more;
      const kept = await guard(() => api.get('/api/calendar-removed'));
      removed = kept.events;
      keptDays = kept.keptDays;
      const outside = await guard(() => api.get('/api/calendar-links'));
      links = outside.links;
      linkLimit = outside.limit;
      error = '';
    } catch (err) {
      error = err.message;
    }
  }
  $effect(() => {
    // Another month, or an alert arriving, is a reason to read again.
    void month;
    void app.notices.length;
    load();
  });

  function step(n) {
    month = new Date(month.getFullYear(), month.getMonth() + n, 1);
  }
  function show(day) {
    const d = fromDay(day);
    picked = day;
    if (d.getMonth() !== month.getMonth() || d.getFullYear() !== month.getFullYear()) {
      month = new Date(d.getFullYear(), d.getMonth(), 1);
    }
  }

  const clock = (s) => new Date(s).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
  const longDay = (s) => fromDay(s).toLocaleDateString([], { weekday: 'long', day: 'numeric', month: 'long', year: 'numeric' });
  const shortDay = (s) => fromDay(s).toLocaleDateString([], { weekday: 'short', day: 'numeric', month: 'short', year: 'numeric' });
  function when(e) {
    if (e.allDay) return e.start === e.end ? 'All day' : `${shortDay(e.start)} to ${shortDay(e.end)}`;
    const at = new Date(e.at);
    const ends = new Date(e.ends);
    if (e.at === e.ends) return clock(e.at);
    if (dayOf(at) === dayOf(ends)) return `${clock(e.at)} to ${clock(e.ends)}`;
    return `${shortDay(dayOf(at))} ${clock(e.at)} to ${shortDay(dayOf(ends))} ${clock(e.ends)}`;
  }
  function lead(m) {
    if (m === 0) return 'when it starts';
    if (m % 1440 === 0) return `${m / 1440} day${m === 1440 ? '' : 's'} before`;
    if (m % 60 === 0) return `${m / 60} hour${m === 60 ? '' : 's'} before`;
    return `${m} minutes before`;
  }
  const leads = [0, 10, 30, 60, 1440];

  function begin(e) {
    error = '';
    one = null;
    if (!e) {
      form = {
        id: 0, title: '', place: '', notes: '', allDay: false,
        start: `${picked}T09:00`, end: `${picked}T10:00`, tz: zone, repeat: '', every: 1, days: [], until: '', alert: '', kept: [],
      };
      return;
    }
    // One alert is a choice in the list. More than one, or an odd one, was
    // set by a persona and is kept as it is unless changed here.
    const plain = e.alerts.length === 1 && leads.includes(e.alerts[0]);
    form = {
      id: e.id, title: e.title, place: e.place || '', notes: e.notes || '', allDay: e.allDay,
      start: e.first, end: e.last, tz: e.tz, repeat: e.repeat || '', every: e.every || 1, days: e.days || [], until: e.until || '',
      alert: e.alerts.length === 0 ? '' : plain ? String(e.alerts[0]) : 'kept', kept: e.alerts,
    };
  }
  const repeatOn = [['mon', 'Mon'], ['tue', 'Tue'], ['wed', 'Wed'], ['thu', 'Thu'], ['fri', 'Fri'], ['sat', 'Sat'], ['sun', 'Sun']];
  // The day the event first happens on is always one of its days: the first
  // time is one of the times.
  function startsOn() {
    const [y, m, d] = form.start.slice(0, 10).split('-').map(Number);
    return ['sun', 'mon', 'tue', 'wed', 'thu', 'fri', 'sat'][new Date(y, m - 1, d).getDay()];
  }
  function toggleDay(day) {
    form.days = form.days.includes(day) ? form.days.filter((d) => d !== day) : [...form.days, day];
  }
  function repeatDays() {
    if (form.repeat !== 'weekly' || form.days.length === 0) return [];
    return [...new Set([...form.days, startsOn()])];
  }
  // Switching between a whole day and a time keeps the day.
  function setAllDay(on) {
    form.allDay = on;
    if (on) {
      form.start = form.start.slice(0, 10);
      form.end = (form.end || form.start).slice(0, 10);
    } else {
      form.start = `${form.start.slice(0, 10)}T09:00`;
      form.end = `${form.start.slice(0, 10)}T10:00`;
    }
  }

  async function save(ev) {
    ev.preventDefault();
    saving = true;
    error = '';
    const body = {
      title: form.title, place: form.place, notes: form.notes, allDay: form.allDay,
      start: form.start, end: form.end, tz: form.tz, repeat: form.repeat, until: form.repeat ? form.until : '',
      every: form.repeat ? Number(form.every) || 1 : 1, days: repeatDays(),
      alerts: form.alert === '' ? [] : form.alert === 'kept' ? form.kept : [Number(form.alert)],
    };
    try {
      const out = await guard(() => api.post(form.id ? `/api/calendar/${form.id}` : '/api/calendar', body));
      form = null;
      show(out.event.start.slice(0, 10));
      await load();
    } catch (err) {
      error = err.message;
    } finally {
      saving = false;
    }
  }

  // One time of a repeating event is named by the start its repeat gives it.
  const key = (e) => `${e.id}@${e.original || e.start}`;
  async function remove(e) {
    if (removing !== key(e)) {
      removing = key(e);
      return;
    }
    removing = '';
    try {
      await guard(() => api.del(`/api/calendar/${e.id}`));
      if (form?.id === e.id) form = null;
      if (one?.id === e.id) one = null;
      if (found) found = found.filter((f) => f.id !== e.id);
      await load();
    } catch (err) {
      error = err.message;
    }
  }
  // An outside calendar is added with a touch: the box fetches it from then
  // on with nobody there. The link is sent once and never comes back.
  async function addLink(ev) {
    ev.preventDefault();
    error = '';
    saving = true;
    try {
      await touch('calendar.link', { label: adding.label, url: adding.url });
      adding = null;
      await load();
    } catch (err) {
      if (err.message) error = err.message;
    } finally {
      saving = false;
    }
  }
  async function linkCall(l, path, body) {
    error = '';
    try {
      await guard(() => api.post(`/api/calendar-links/${l.id}/${path}`, body));
      await load();
    } catch (err) {
      error = err.message;
    }
  }
  async function fetchLink(l) {
    fetching = l.id;
    await linkCall(l, 'fetch', {});
    fetching = 0;
  }
  async function removeLink(l) {
    if (removing !== `link@${l.id}`) {
      removing = `link@${l.id}`;
      return;
    }
    removing = '';
    try {
      await guard(() => api.del(`/api/calendar-links/${l.id}`));
      await load();
    } catch (err) {
      error = err.message;
    }
  }
  // The alerts of one outside event: its calendar's, or its own.
  async function outsideAlert(e, value) {
    error = '';
    try {
      await guard(() => api.post(`/api/calendar/${e.id}/alerts`, value === 'link' ? { link: true } : { alerts: value === '' ? [] : [Number(value)] }));
      await load();
    } catch (err) {
      error = err.message;
    }
  }
  const alertChoice = (alerts) => (alerts.length === 0 ? '' : alerts.length === 1 && leads.includes(alerts[0]) ? String(alerts[0]) : 'kept');
  const ago = (s) => new Date(s).toLocaleString([], { day: 'numeric', month: 'short', hour: 'numeric', minute: '2-digit' });

  async function putBack(e) {
    error = '';
    try {
      const out = await guard(() => api.post(`/api/calendar-removed/${e.id}`));
      show(out.event.start.slice(0, 10));
      await load();
    } catch (err) {
      error = err.message;
    }
  }
  // Deleting for good cannot be undone, so it is asked twice.
  async function forget(e) {
    if (removing !== `forget@${e.id}`) {
      removing = `forget@${e.id}`;
      return;
    }
    removing = '';
    try {
      await guard(() => api.del(`/api/calendar-removed/${e.id}`));
      await load();
    } catch (err) {
      error = err.message;
    }
  }
  const dateOf = (s) => new Date(s).toLocaleDateString([], { day: 'numeric', month: 'short' });
  // Leaving out, moving or putting back one time, and leaving the rest.
  async function occurrence(e, body) {
    removing = '';
    error = '';
    try {
      await guard(() => api.post(`/api/calendar/${e.id}/occurrence`, { original: e.original, ...body }));
      one = null;
      await load();
      return true;
    } catch (err) {
      error = err.message;
      return false;
    }
  }
  function beginOne(e) {
    error = '';
    form = null;
    one = { id: e.id, title: e.title, original: e.original, allDay: e.allDay, start: e.start, end: e.end };
  }
  async function saveOne(ev) {
    ev.preventDefault();
    saving = true;
    const to = one.start.slice(0, 10);
    if (await occurrence(one, { action: 'move', start: one.start, end: one.end })) show(to);
    saving = false;
  }
  const originalWhen = (e) => (e.allDay ? shortDay(e.original) : `${shortDay(e.original.slice(0, 10))} ${e.original.slice(11)}`);

  async function search(ev) {
    ev.preventDefault();
    if (!query.trim()) {
      found = null;
      return;
    }
    try {
      found = (await guard(() => api.get(`/api/calendar?q=${encodeURIComponent(query)}`))).events;
    } catch (err) {
      error = err.message;
    }
  }

  async function read(id) {
    try {
      await guard(() => api.post(`/api/notices/${id}/read`));
      await refreshNotices();
    } catch (err) {
      error = err.message;
    }
  }
  const near = $derived(app.notices.filter((n) => n.kind === 'event'));
</script>

<h1>Calendar</h1>
{#if error}<p class="bad small" data-testid="calendar-error">{error}</p>{/if}

{#if near.length}
  <div class="card" data-testid="calendar-near">
    {#each near as n (n.id)}
      <div class="item">
        <div class="row">
          <h3 class="grow">{n.title}</h3>
          <button class="quiet" onclick={() => read(n.id)}>Done</button>
        </div>
        <div class="small dim">{n.body}</div>
      </div>
    {/each}
  </div>
{/if}

<div class="row">
  <button class="quiet" aria-label="The month before" onclick={() => step(-1)}>←</button>
  <h2 class="grow month" data-testid="calendar-month">{month.toLocaleDateString([], { month: 'long', year: 'numeric' })}</h2>
  <button class="quiet" onclick={() => show(today)}>Today</button>
  <button class="quiet" aria-label="The month after" onclick={() => step(1)}>→</button>
</div>

<div class="cal" role="grid" aria-label="The month">
  {#each weekdays as w (w)}<div class="wd small dim">{w}</div>{/each}
  {#each cells as c (c.day)}
    <button
      class="day"
      class:out={c.out}
      class:today={c.day === today}
      class:on={c.day === picked}
      data-day={c.day}
      aria-label={longDay(c.day)}
      aria-pressed={c.day === picked}
      onclick={() => show(c.day)}
    >
      <span class="num">{c.date}</span>
      {#each (byDay[c.day] || []).slice(0, 2) as e (e.id + e.start)}
        <span class="chip clip" class:allday={e.allDay} class:outside={e.from}>{e.title}</span>
      {/each}
      {#if (byDay[c.day] || []).length > 2}<span class="chip more">+{byDay[c.day].length - 2}</span>{/if}
    </button>
  {/each}
</div>
{#if more}<p class="small dim">There is more in this month than is shown.</p>{/if}

<div class="row">
  <h2 class="grow" data-testid="calendar-day">{longDay(picked)}</h2>
  <button data-testid="event-new" onclick={() => begin(null)}>Add an event</button>
</div>
<div class="card" data-testid="calendar-events">
  {#each dayEvents as e (e.id + e.start)}
    <div class="item" data-testid="calendar-event">
      <div class="row">
        <h3 class="grow">{e.title}</h3>
        {#if e.from}
          <span class="pill" data-testid="event-from">{e.from.label}</span>
        {:else}
        <button class="quiet" data-testid="event-edit" onclick={() => begin(e)}>Edit</button>
        {#if e.repeat}<button class="quiet" data-testid="event-move-one" onclick={() => beginOne(e)}>Move this one</button>{/if}
        {#if e.repeat && removing === key(e)}
          <button class="quiet danger" data-testid="event-remove-one" onclick={() => occurrence(e, { action: 'skip' })}>Only this one</button>
        {/if}
        <button class="quiet" class:danger={removing === key(e)} data-testid="event-remove" onclick={() => remove(e)}>
          {removing === key(e) ? (e.repeat ? 'Remove every time it repeats?' : 'Remove it?') : 'Remove'}
        </button>
        {/if}
      </div>
      <div class="small">
        {when(e)}{#if e.place}&nbsp;· {e.place}{/if}
      </div>
      {#if e.notes}<div class="body small">{e.notes}</div>{/if}
      {#if e.moved}
        <div class="small dim" data-testid="event-moved">
          This one was moved from {originalWhen(e)}.
          <button class="quiet" data-testid="event-restore" onclick={() => occurrence(e, { action: 'restore' })}>Put it back</button>
        </div>
      {/if}
      {#if e.from}
        <div class="row small dim">
          <span class="grow">
            From your outside calendar {e.from.label}; it is changed where that calendar is kept.{#if !e.from.busy}&nbsp;It leaves the time free.{/if}
          </span>
          <label for={`oa${e.id}`}>Tell me</label>
          <select id={`oa${e.id}`} data-testid="outside-alert" value={e.from.ownAlerts ? alertChoice(e.alerts) : 'link'} onchange={(ev) => outsideAlert(e, ev.currentTarget.value)}>
            <option value="link">as for all of {e.from.label}</option>
            <option value="">not at all</option>
            {#each leads as m (m)}<option value={String(m)}>{lead(m)}</option>{/each}
            {#if e.from.ownAlerts && alertChoice(e.alerts) === 'kept'}<option value="kept" disabled>{e.alerts.map(lead).join(' and ')}</option>{/if}
          </select>
        </div>
      {:else}
      <div class="small dim">
        {#if e.repeat}{e.recurs} · {/if}
        {#if e.alerts.length}told {e.alerts.map(lead).join(' and ')} · {/if}
        {#if e.persona}added by {personaName(e.persona)}{#if e.conversation}&nbsp;in <a href={`#/c/${e.conversation}`}>a conversation</a>{/if}{:else}added here{/if}
      </div>
      {/if}
    </div>
  {:else}
    <div class="dim small it">Nothing on this day.</div>
  {/each}
  {#each dayLeftOut as e (key(e))}
    <div class="item" data-testid="calendar-left-out">
      <div class="row">
        <span class="grow small dim">{e.title} was left out this once{#if !e.allDay}, at {e.original.slice(11)}{/if}.</span>
        <button class="quiet" data-testid="event-restore" onclick={() => occurrence(e, { action: 'restore' })}>Put it back</button>
      </div>
    </div>
  {/each}
</div>

{#if one}
  <form class="card" onsubmit={saveOne} data-testid="one-form">
    <h3>Move this one time</h3>
    <p class="small dim">{one.title}, the time that would be on {originalWhen(one)}. Every other time stays as it is.</p>
    <div class="field">
      <label for="ostart">It starts</label>
      <input id="ostart" type={one.allDay ? 'date' : 'datetime-local'} data-testid="one-start" bind:value={one.start} required />
    </div>
    <div class="field">
      <label for="oend">{one.allDay ? 'Its last day' : 'It ends'}</label>
      <input id="oend" type={one.allDay ? 'date' : 'datetime-local'} data-testid="one-end" bind:value={one.end} />
    </div>
    <div class="row">
      <button class="primary" data-testid="one-save" disabled={saving}>Move it</button>
      <button type="button" class="quiet" onclick={() => (one = null)}>Cancel</button>
    </div>
  </form>
{/if}

{#if form}
  <form class="card" onsubmit={save} data-testid="event-form">
    <h3>{form.id ? 'Edit the event' : 'A new event'}</h3>
    <div class="field">
      <label for="etitle">What it is</label>
      <input id="etitle" data-testid="event-title" bind:value={form.title} required maxlength="200" autocomplete="off" />
    </div>
    <div class="field checks">
      <label><input type="checkbox" data-testid="event-allday" checked={form.allDay} onchange={(e) => setAllDay(e.currentTarget.checked)} /> It lasts the whole day</label>
    </div>
    <div class="field">
      <label for="estart">{form.repeat ? 'It first starts' : 'It starts'}</label>
      <input id="estart" type={form.allDay ? 'date' : 'datetime-local'} data-testid="event-start" bind:value={form.start} required />
    </div>
    <div class="field">
      <label for="eend">{form.allDay ? 'Its last day' : 'It ends'}</label>
      <input id="eend" type={form.allDay ? 'date' : 'datetime-local'} data-testid="event-end" bind:value={form.end} />
    </div>
    {#if form.tz && form.tz !== zone && !form.allDay}
      <p class="small gold">These times are on the clock of {form.tz}, where the event was set.</p>
    {/if}
    <div class="field">
      <label for="eplace">Where</label>
      <input id="eplace" data-testid="event-place" bind:value={form.place} maxlength="200" autocomplete="off" />
    </div>
    <div class="field">
      <label for="enotes">Notes</label>
      <textarea id="enotes" data-testid="event-notes" bind:value={form.notes} maxlength="4000"></textarea>
    </div>
    <div class="field">
      <label for="erepeat">It repeats</label>
      <div class="row">
        <select id="erepeat" data-testid="event-repeat" bind:value={form.repeat}>
          <option value="">never</option>
          <option value="daily">by the day</option>
          <option value="weekly">by the week</option>
          <option value="monthly">by the month</option>
          <option value="yearly">by the year</option>
        </select>
        {#if form.repeat}
          <span class="small dim">every</span>
          <input class="every" type="number" min="1" max="99" aria-label="How many it steps over" data-testid="event-every" bind:value={form.every} />
          <span class="small dim">until</span>
          <input class="grow" type="date" aria-label="The last day it repeats on" data-testid="event-until" bind:value={form.until} />
        {/if}
      </div>
      {#if form.repeat === 'weekly'}
        <div class="row days" role="group" aria-label="The days of the week it falls on">
          {#each repeatOn as [day, name] (day)}
            <label class="small">
              <input
                type="checkbox"
                data-testid={`event-day-${day}`}
                checked={day === startsOn() || form.days.includes(day)}
                disabled={day === startsOn()}
                onchange={() => toggleDay(day)}
              />
              {name}
            </label>
          {/each}
        </div>
      {/if}
    </div>
    <div class="field">
      <label for="ealert">Tell me</label>
      <select id="ealert" data-testid="event-alert" bind:value={form.alert}>
        <option value="">not at all</option>
        {#each leads as m (m)}<option value={String(m)}>{lead(m)}</option>{/each}
        {#if form.kept.length && !(form.kept.length === 1 && leads.includes(form.kept[0]))}
          <option value="kept">{form.kept.map(lead).join(' and ')}</option>
        {/if}
      </select>
    </div>
    {#if form.id && form.repeat}
      <p class="small dim">A change here changes every time it repeats. A change to when it happens undoes any single time that was moved or left out.</p>
    {/if}
    <div class="row">
      <button class="primary" data-testid="event-save" disabled={saving}>{form.id ? 'Save' : 'Add'}</button>
      <button type="button" class="quiet" onclick={() => (form = null)}>Cancel</button>
    </div>
  </form>
{/if}

<h2>Find an event</h2>
<form class="row" onsubmit={search}>
  <input class="grow" data-testid="calendar-query" bind:value={query} placeholder="Words in its title, place or notes" autocomplete="off" />
  <button data-testid="calendar-search">Find</button>
</form>
{#if found}
  <div class="card" data-testid="calendar-found">
    {#each found as e (e.id)}
      <div class="item">
        <div class="row">
          <h3 class="grow">{e.title}</h3>
          <button class="quiet" onclick={() => show(e.start.slice(0, 10))}>Show the day</button>
        </div>
        <div class="small dim">
          {shortDay(e.start.slice(0, 10))}{#if e.repeat}&nbsp;· {e.recurs}{/if}{#if e.place}&nbsp;· {e.place}{/if}{#if e.from}&nbsp;· from {e.from.label}{/if}
        </div>
      </div>
    {:else}
      <div class="dim small it">No event holds those words.</div>
    {/each}
  </div>
{/if}

<div class="row">
  <h2 class="grow">Outside calendars</h2>
  {#if links.length < linkLimit && !adding}
    <button data-testid="link-new" onclick={() => (adding = { label: '', url: '' })}>Bring one in</button>
  {/if}
</div>
<p class="dim small">
  A calendar you keep somewhere else, brought in by the link it gives for subscribing. The box fetches it about every hour.
  Its events are shown here and to your personas, and are changed only where the calendar is kept. You can have {linkLimit}.
</p>
{#if adding}
  <form class="card" onsubmit={addLink} data-testid="link-form">
    <div class="field">
      <label for="llabel">What to call it</label>
      <input id="llabel" data-testid="link-label" bind:value={adding.label} required maxlength="60" autocomplete="off" placeholder="Work" />
    </div>
    <div class="field">
      <label for="lurl">Its link</label>
      <input id="lurl" data-testid="link-url" bind:value={adding.url} required autocomplete="off" spellcheck="false" placeholder="https://…" />
      <p class="small dim">
        Whoever has this link can read the calendar, so it is kept on the box and never shown again, here or to a persona. To change
        it, remove the calendar and bring it in again.
      </p>
    </div>
    <div class="row">
      <button class="primary" data-testid="link-save" disabled={saving}>Bring it in</button>
      <button type="button" class="quiet" onclick={() => (adding = null)}>Cancel</button>
    </div>
  </form>
{/if}
{#if links.length}
  <div class="card" data-testid="calendar-links">
    {#each links as l (l.id)}
      <div class="item" data-testid="calendar-link">
        <div class="row">
          <h3 class="grow">{l.label}</h3>
          <button class="quiet" data-testid="link-fetch" disabled={fetching === l.id} onclick={() => fetchLink(l)}>
            {fetching === l.id ? 'Fetching…' : 'Fetch now'}
          </button>
          <button class="quiet" class:danger={removing === `link@${l.id}`} data-testid="link-remove" onclick={() => removeLink(l)}>
            {removing === `link@${l.id}` ? 'Remove it and its events?' : 'Remove'}
          </button>
        </div>
        <div class="small dim">
          from {l.host} · {l.events} {l.events === 1 ? 'event' : 'events'} in the days kept{#if l.truncated}, which is not all of them: it holds more than are read{/if}
          · {#if l.fetchedAt}last read {ago(l.fetchedAt)}{:else}never read{/if}
        </div>
        {#if l.unknownZones?.length}
          <div class="small dim" data-testid="link-zones">
            It gives times in {l.unknownZones.length === 1 ? 'a zone' : 'zones'} it does not describe ({l.unknownZones.join(', ')}). Those are shown as if they
            were in yours, and may be hours out.
          </div>
        {/if}
        {#if l.problem}
          <div class="small bad" data-testid="link-problem">
            It could not be fetched{#if l.failingSince}&nbsp;since {ago(l.failingSince)}{/if}: {l.problem}. It is tried again every hour{#if l.events}, and what
              is shown may be out of date{/if}.
          </div>
        {/if}
        <div class="row small">
          <label for={`la${l.id}`}>Tell me of its events</label>
          <select id={`la${l.id}`} data-testid="link-alert" value={alertChoice(l.alerts)} onchange={(ev) => linkCall(l, 'alerts', { alerts: ev.currentTarget.value === '' ? [] : [Number(ev.currentTarget.value)] })}>
            <option value="">not at all</option>
            {#each leads as m (m)}<option value={String(m)}>{lead(m)}</option>{/each}
            {#if alertChoice(l.alerts) === 'kept'}<option value="kept" disabled>{l.alerts.map(lead).join(' and ')}</option>{/if}
          </select>
          <span class="dim">unless an event says otherwise</span>
        </div>
      </div>
    {/each}
  </div>
{/if}

{#if removed.length}
  <h2>Removed</h2>
  <p class="dim small">
    An event that is removed, by you or by a persona, is kept for {keptDays} days and then deleted. Only you can put one back, here.
  </p>
  <div class="card" data-testid="calendar-removed">
    {#each removed as e (e.id)}
      <div class="item" data-testid="removed-event">
        <div class="row">
          <h3 class="grow">{e.title}</h3>
          <button class="quiet" data-testid="removed-put-back" onclick={() => putBack(e)}>Put it back</button>
          <button class="quiet" class:danger={removing === `forget@${e.id}`} data-testid="removed-forget" onclick={() => forget(e)}>
            {removing === `forget@${e.id}` ? 'Delete it for good?' : 'Delete now'}
          </button>
        </div>
        <div class="small dim">
          {shortDay(e.start.slice(0, 10))}{#if e.repeat}&nbsp;· {e.recurs}{/if}{#if e.place}&nbsp;· {e.place}{/if}
          · removed {dateOf(e.removedAt)}, kept until {dateOf(e.keptUntil)}
        </div>
      </div>
    {/each}
  </div>
{/if}

<p class="dim small">
  Your calendar is yours: every one of your personas reads it and can add to it, and nobody else on this box sees it. It is kept
  on the box and shown here.
</p>
