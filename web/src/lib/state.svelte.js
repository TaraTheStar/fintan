// SPDX-License-Identifier: AGPL-3.0-or-later

// The page's one store: who is signed in, what they can see, and what is
// arriving on the event stream.

import { api, ApiError } from './api.js';
import * as passkey from './passkey.js';

export const app = $state({
  // loading | join | signin | locked | ready
  phase: 'loading',
  box: null, // /api/state
  // Why a signed-in device is locked: new | touch | other
  lock: '',
  me: null, // /api/me
  route: { name: 'home' },
  joinToken: '',
  conversations: [],
  // id -> { conversation, messages, more, seq, loaded }
  transcripts: {},
  // id -> { text, tool, waiting, error, busy }
  live: {},
  notices: [],
  toast: null,
  // system | dark | light
  theme: 'system',
  // A turn finished while this tab was in the background.
  finishedUnseen: false,
  // The box now serves another page than this one, which was loaded before
  // it was updated.
  outdated: false,
  // The approval being shown: { summary, detail, begin, working, error, resolve, reject }
  touch: null,
});

export function personaName(id) {
  const p = app.me?.personas.find((x) => x.id === id);
  return p ? p.name : 'a persona this device cannot see';
}

// ---- routing ----

// Routes live in the fragment. The box serves one page, and a fragment is
// never sent to it, so a one-time link's token stays out of its logs.
function parseRoute() {
  const parts = location.hash.replace(/^#\/?/, '').split('/').filter(Boolean);
  if (parts[0] === 'join' && parts[1]) return { name: 'join', token: parts[1] };
  if (parts[0] === 'c' && parts[1]) return { name: 'chat', id: parts[1] };
  if (['notices', 'personas', 'memory', 'reminders', 'calendar', 'tasks', 'search', 'devices', 'people', 'settings'].includes(parts[0])) {
    return { name: parts[0], arg: parts[1] || '' };
  }
  return { name: 'home' };
}

// tokens writes a count of tokens the short way: 950, 12k, 1.2M.
// What the page calls a model, from the name a conversation keeps. The empty
// name is the box's default.
export function modelLabel(name) {
  const models = app.me?.models ?? [];
  const m = models.find((x) => (name ? x.name === name : x.default));
  return m ? m.label : name || '';
}

export function tokens(n) {
  if (n >= 1e6) return (n / 1e6).toFixed(1).replace(/\.0$/, '') + 'M';
  if (n >= 1000) return Math.round(n / 1000) + 'k';
  return String(n);
}

// ---- theme ----

// The theme is the system's unless the person picked one on this device.
// It is kept in the browser, not on the box: it is about this screen.
const themes = ['system', 'dark', 'light'];

function storedTheme() {
  try {
    const v = localStorage.getItem('fintan-theme');
    return themes.includes(v) ? v : 'system';
  } catch {
    return 'system';
  }
}

export function applyTheme(theme) {
  app.theme = theme;
  if (theme === 'system') delete document.documentElement.dataset.theme;
  else document.documentElement.dataset.theme = theme;
  try {
    if (theme === 'system') localStorage.removeItem('fintan-theme');
    else localStorage.setItem('fintan-theme', theme);
  } catch {
    // A browser that keeps nothing still shows the theme until it is closed.
  }
}

export function go(path) {
  location.hash = '#/' + path;
}

function onRoute() {
  const r = parseRoute();
  if (r.name === 'join') {
    // The token is taken out of the address bar and the history at once.
    app.joinToken = r.token;
    history.replaceState(null, '', location.pathname);
    app.phase = 'join';
    return;
  }
  app.route = r;
}

// ---- starting ----

// ours is the page this one is, as the box named it when it was loaded, and
// served the one the box names now. A page left open goes on running what it
// was loaded with, against a box that may no longer answer it as it expects.
let ours = '';
let served = '';

// askBox asks what a page may know before anybody is signed in. Every page
// left open comes through it after the box has been away, so it is where one
// learns that it is out of date.
export async function askBox() {
  const st = await api.get('/api/state');
  served = st.page || '';
  ours ||= served;
  app.outdated = served !== ours;
  return st;
}

// putOffReload takes the notice away until the box is updated again.
export function putOffReload() {
  ours = served;
  app.outdated = false;
}

export async function start() {
  applyTheme(storedTheme());
  window.addEventListener('hashchange', onRoute);
  onRoute();
  try {
    app.box = await askBox();
  } catch (err) {
    app.box = { error: err.message };
    return;
  }
  if (app.phase === 'join') return;
  if (!app.box.signedIn) app.phase = 'signin';
  else await arrive(app.box);
}

// arrive goes on from a ceremony, or from what the box said at the start:
// into the page if this person's key is open, and otherwise to the one
// screen a locked device has.
export async function arrive(out) {
  if (out && out.locked) lockNow(out.lock);
  else await enter();
}

// lockNow puts away everything the page was showing. A locked page shows
// nothing: what it held came from a key the box no longer has open.
function lockNow(why) {
  closeStream();
  app.me = null;
  app.conversations = [];
  app.transcripts = {};
  app.live = {};
  app.notices = [];
  app.toast = null;
  app.touch = null;
  app.lock = why || 'touch';
  app.phase = 'locked';
}

export async function unlock(recoveryKey = '') {
  const out = await passkey.unlock(recoveryKey);
  app.box = await askBox();
  await arrive(out);
  return out;
}

export async function startAgain(begin) {
  const out = await passkey.finishStartAgain(begin);
  app.box = await askBox();
  await arrive(out);
  return out;
}

// enter loads what a signed-in page needs and opens the stream.
export async function enter() {
  app.me = await api.get('/api/me');
  await Promise.all([refreshConversations(), refreshNotices()]);
  app.phase = 'ready';
  onRoute();
  openStream(app.me.seq);
}

export async function refreshMe() {
  app.me = await api.get('/api/me');
}

export async function signIn() {
  const out = await passkey.signIn();
  app.box = await askBox();
  await arrive(out);
}

export async function signOut() {
  closeStream();
  try {
    await api.post('/api/signout');
  } catch {
    // Signed out either way from this page's point of view.
  }
  leave();
}

function leave() {
  closeStream();
  app.me = null;
  app.conversations = [];
  app.transcripts = {};
  app.live = {};
  app.notices = [];
  // A reminder left showing belongs to whoever just left, and the next
  // person to sign in here must not be shown it.
  app.toast = null;
  app.touch = null;
  app.phase = 'signin';
}

// guard runs a call and, if the session has ended, returns to sign-in
// instead of showing an error on every panel.
export async function guard(fn) {
  try {
    return await fn();
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) {
      leave();
    }
    // Signed in, and the box has let go of the key: its person was away,
    // signed out everywhere else, or the box restarted.
    if (err instanceof ApiError && err.status === 423 && app.phase === 'ready') {
      let why = '';
      try {
        app.box = await askBox();
        why = app.box.lock;
      } catch {
        // The reason is a courtesy; being locked is not in doubt.
      }
      lockNow(why);
    }
    throw err;
  }
}

export async function refreshConversations() {
  const out = await guard(() => api.get('/api/conversations'));
  app.conversations = out.conversations;
}

// A notice can arrive on the stream while the list is being fetched, and
// the list that comes back may have been read before it was filed. Counting
// arrivals says when that happened, and the list is fetched again.
let noticesArrived = 0;

export async function refreshNotices() {
  const before = noticesArrived;
  const out = await guard(() => api.get('/api/notices?unread=1'));
  if (before !== noticesArrived) return refreshNotices();
  app.notices = out.notices;
}

// ---- approvals ----

// touch asks the person to approve one action with their passkey. It shows
// the box's own sentence about what will happen and waits for them to
// agree; the passkey prompt opens from that click.
export async function touch(action, params) {
  const begin = await guard(() => passkey.beginTouch(action, params));
  return new Promise((resolve, reject) => {
    app.touch = { summary: begin.summary, detail: begin.detail || '', begin, working: false, error: '', resolve, reject };
  });
}

export async function approveTouch() {
  const t = app.touch;
  if (!t || t.working) return;
  t.working = true;
  t.error = '';
  try {
    const out = await passkey.finishTouch(t.begin);
    app.touch = null;
    t.resolve(out);
  } catch (err) {
    // A challenge is good for one attempt. After a failure the approval is
    // started again from the form, with a fresh sentence.
    app.touch = null;
    t.reject(err);
  }
}

// renewPasskey takes this device through making a post-quantum passkey in
// place of its own: the passkey it has approves, then the new one is made.
// A try that makes none is recorded, so Devices can say it was tried.
export async function renewPasskey() {
  try {
    const out = await touch('passkey.renew', {});
    await passkey.renew(out.renew);
  } catch (err) {
    await api.post('/api/passkey/renew/tried', {}).catch(() => {});
    throw err;
  }
  await refreshMe();
}

export function cancelTouch() {
  const t = app.touch;
  if (!t || t.working) return;
  app.touch = null;
  t.reject(new Error('Not approved.'));
}

// ---- conversations ----

// since is when this page first saw the turn at work, steps the tools it has
// used since, and halted whether it was stopped or failed.
const idle = Object.freeze({ text: '', thinking: '', tool: '', waiting: false, condensing: false, error: '', busy: false, since: 0, steps: 0, halted: false, timings: null });

// begin marks a turn as under way, once.
function begin(l) {
  l.busy = true;
  if (!l.since) {
    l.since = Date.now();
    l.steps = 0;
    l.halted = false;
  }
}

// finished is the line that closes a turn worth remarking on, or nothing.
function finished(steps, ms, at) {
  if (!steps && ms < 20000) return [];
  const tools = steps ? ` · ${steps} tool ${steps === 1 ? 'call' : 'calls'}` : '';
  return [{ id: seamID--, role: 'done', content: `Finished${tools} · ${took(ms)}`, at }];
}

// seconds writes a short length of time to a tenth of a second, where the
// difference between 0.4 s and 2 s is the point.
function seconds(ms) {
  return ms < 10000 ? `${(ms / 1000).toFixed(1)} s` : took(ms);
}

// timingsShort is the line shown under an answer: how long the model server
// took to start, and how fast it wrote.
export function timingsShort(d) {
  const parts = [`started in ${seconds(d.first_ms || 0)}`];
  if (d.reported && d.wrote && d.wrote_ms) parts.push(`${Math.round((d.wrote * 1000) / d.wrote_ms)} tokens a second`);
  return parts.join(' · ');
}

// timingsLong says where the time went, in the model server's own figures
// where it gave them. The wait to start is everything before the first
// word: loading the model, other requests at the server, and reading.
export function timingsLong(d) {
  const out = [`The first word came ${seconds(d.first_ms || 0)} after asking; the whole reply took ${seconds(d.total_ms || 0)}.`];
  if (d.reported) {
    const reused = d.reused ? `, and reused ${tokens(d.reused)} it had read before` : '';
    out.push(`The model read ${tokens(d.read || 0)} tokens in ${seconds(d.read_ms || 0)}${reused}.`);
    if (d.wrote) out.push(`It wrote ${tokens(d.wrote)} tokens, thinking included, in ${seconds(d.wrote_ms || 0)}.`);
    const loading = (d.first_ms || 0) - (d.read_ms || 0);
    if (loading >= 5000) out.push(`About ${seconds(loading)} of the wait was before it began reading: loading the model, or waiting behind something else.`);
  } else {
    out.push('The model server did not say more.');
  }
  return out.join(' ');
}

// took writes a length of time the way a person would say it.
export function took(ms) {
  const s = Math.round(ms / 1000);
  if (s < 60) return `${s} s`;
  return s % 60 ? `${Math.floor(s / 60)} min ${s % 60} s` : `${s / 60} min`;
}

// liveOf reads a conversation's live state without creating it, so it is
// safe to call while rendering.
export function liveOf(id) {
  return app.live[id] ?? idle;
}

function ensureLive(id) {
  if (!app.live[id]) app.live[id] = { ...idle };
  return app.live[id];
}

export async function loadTranscript(id) {
  const out = await guard(() => api.get(`/api/conversations/${id}`));
  app.transcripts[id] = {
    conversation: out.conversation,
    messages: out.messages,
    more: out.more,
    seq: out.seq,
    loaded: true,
    // { used, limit, window } in tokens, or undefined for a finished conversation
    context: out.context,
    // A count that moves when what its container may reach, or is waiting
    // to, has changed.
    network: app.transcripts[id]?.network ?? 0,
    // The same for what its persona asks to have forgotten.
    forgetting: app.transcripts[id]?.forgetting ?? 0,
  };
  const l = ensureLive(id);
  if (out.conversation.busy) begin(l);
  else l.busy = false;
  if (!l.busy) {
    // A turn this page watched begin has ended without the page hearing
    // it, as happens when the connection drops for a while. It is told
    // from what the page counted, if it ended in an answer: a turn cut
    // off by the box going down did not finish.
    const last = out.messages[out.messages.length - 1];
    if (l.since && !l.halted && last && last.role === 'assistant' && (last.content || '').trim()) {
      app.transcripts[id].messages.push(...finished(l.steps, Date.now() - l.since, new Date().toISOString()));
    }
    l.since = 0;
    l.text = '';
    l.tool = '';
    l.waiting = false;
  }
  return app.transcripts[id];
}

export async function loadOlder(id) {
  const t = app.transcripts[id];
  if (!t || !t.more || t.messages.length === 0) return;
  const out = await guard(() => api.get(`/api/conversations/${id}?before=${t.messages[0].id}`));
  t.messages = [...out.messages, ...t.messages];
  t.more = out.more;
}

export async function send(id, text, pictures = []) {
  const l = ensureLive(id);
  l.error = '';
  begin(l);
  try {
    await guard(() => api.post(`/api/conversations/${id}/messages`, { text, pictures }));
  } catch (err) {
    l.busy = false;
    l.since = 0;
    throw err;
  }
}

// ---- the event stream ----

let source = null;

function closeStream() {
  clearTimeout(reopen);
  if (source) source.close();
  source = null;
}

// lastSeq is the newest event this page has been sent, which is where a
// stream it has to open again picks up from.
let lastSeq = 0;
let reopen = 0;
// dropped says the stream has ended since it was last open.
let dropped = false;

function openStream(from) {
  closeStream();
  lastSeq = from || 0;
  const opened = (source = new EventSource(`/api/events?from=${lastSeq}`));
  source.onmessage = (msg) => {
    let ev;
    try {
      ev = JSON.parse(msg.data);
    } catch {
      return;
    }
    if (ev.seq > lastSeq) lastSeq = ev.seq;
    onEvent(ev);
  };
  // A box that was away may have come back with another page. Where another
  // device has unlocked it since, nothing else here would ask.
  source.onopen = () => {
    if (dropped) askBox().catch(() => {});
    dropped = false;
  };
  source.onerror = async () => {
    dropped = true;
    // The browser reconnects by itself after a dropped connection. What it
    // cannot tell is that the session is gone, so that is asked.
    try {
      const st = await askBox();
      if (!st.signedIn && app.phase === 'ready') {
        leave();
        return;
      }
      if (st.locked && app.phase === 'ready') {
        app.box = st;
        lockNow(st.lock);
        return;
      }
    } catch {
      // The box is unreachable; the browser keeps trying.
    }
    // An answer that was not a stream, such as an error page from something
    // in front of the box, makes the browser give up for good. The page
    // would then look alive and hear nothing, so it opens the stream again.
    if (source === opened && opened.readyState === EventSource.CLOSED && app.phase === 'ready') {
      clearTimeout(reopen);
      reopen = setTimeout(() => {
        if (source === opened && app.phase === 'ready') openStream(lastSeq);
      }, 3000);
    }
  };
}

let seamID = -1;

function onEvent(ev) {
  if (ev.kind === 'notice') {
    noticesArrived++;
    const n = ev.data || {};
    app.notices = [{ kind: 'reminder', ...n, createdAt: ev.at }, ...app.notices.filter((x) => x.id !== n.id)];
    app.toast = { title: n.title || 'Reminder', body: n.body || '', conversation: n.conversation || '', kind: n.kind || 'reminder' };
    return;
  }
  const id = ev.conversation;
  if (!id) return;
  const l = ensureLive(id);
  const t = app.transcripts[id];
  // The transcript already holds everything up to the position it was read
  // at; an older event would show a message twice.
  const fresh = t && t.loaded && ev.seq > t.seq;
  const d = ev.data || {};
  const at = ev.at;
  // The model's thinking is kept on the page beside what it led to, and
  // nowhere else: reloading the page loses it.
  const settleThinking = () => {
    if (l.thinking.trim() && fresh) t.messages.push({ id: seamID--, role: 'thinking', content: l.thinking, at });
    l.thinking = '';
  };
  switch (ev.kind) {
    case 'user_message':
      begin(l);
      l.error = '';
      if (fresh) t.messages.push({ id: seamID--, role: 'user', content: d.text || '', pictures: d.pictures, at });
      break;
    case 'waiting':
      l.waiting = true;
      break;
    case 'reasoning_delta':
      l.waiting = false;
      begin(l);
      l.thinking += d.text || '';
      break;
    case 'assistant_delta':
      l.waiting = false;
      begin(l);
      l.text += d.text || '';
      break;
    case 'stopped':
      l.halted = true;
      settleThinking();
      if (fresh) {
        const why = d.reason === 'repeating' ? 'The model began repeating itself and was stopped.'
          : d.reason === 'rounds' ? 'This used every tool call one message allows.'
          : 'Stopped.';
        // Work cut off by the limit carries on from where it was, so the
        // note offers to send the message that says so.
        t.messages.push({ id: seamID--, role: 'note', content: why, at, goOn: d.reason === 'rounds' });
      }
      break;
    case 'timings':
      // Where the time of the model call that just ended went. It belongs
      // to what that call produced, which arrives next: an answer, or the
      // first tool it reached for.
      if (fresh) l.timings = d;
      break;
    case 'assistant_done':
      settleThinking();
      l.text = '';
      l.waiting = false;
      if (fresh && (d.text || '').trim()) {
        t.messages.push({ id: seamID--, role: 'assistant', content: d.text, at, model: modelLabel(t.conversation.model), timings: l.timings });
        l.timings = null;
      }
      break;
    case 'tool_start':
      settleThinking();
      // What a persona says before it reaches for a tool belongs where it
      // was said. Left as the answer in flight, it would sit under every
      // tool call that follows and read as the latest thing.
      if (l.text.trim() && fresh) {
        t.messages.push({ id: seamID--, role: 'assistant', content: l.text, at, model: modelLabel(t.conversation.model), timings: l.timings });
        l.timings = null;
      }
      l.text = '';
      l.waiting = false;
      begin(l);
      l.steps++;
      l.tool = d.name || 'a tool';
      break;
    case 'tool_end':
      l.tool = '';
      if (fresh) {
        t.messages.push({ id: seamID--, role: 'tool', tool: d.name || '', content: d.output || '', pictures: d.pictures, at, timings: l.timings });
        l.timings = null;
      }
      break;
    case 'error':
      l.halted = true;
      l.error = d.message || 'Something went wrong.';
      break;
    case 'cleared':
      if (fresh) t.messages.push({ id: seamID--, role: 'cleared', content: '', at });
      break;
    case 'gone':
      // The box deleted it: a disposable conversation left idle, or ended
      // on another device.
      delete app.transcripts[id];
      refreshConversations().catch(() => {});
      if (app.route.name === 'chat' && app.route.id === id) go('');
      return;
    case 'model':
      // Its person chose another model, here or on another device, or the
      // one it was on is no longer theirs and it went back to the default.
      if (fresh) {
        t.conversation.model = d.model || undefined;
        if (d.reverted) {
          t.messages.push({
            id: seamID--,
            role: 'note',
            content: `The model this conversation was on is no longer offered to you. It is answered by ${d.label} from here.`,
            at,
          });
        }
      }
      break;
    case 'network':
      // It carries no host: the page asks for what it may be shown.
      if (t) t.network = (t.network ?? 0) + 1;
      break;
    case 'forgetting':
      // It carries no memory: the page asks.
      if (t) t.forgetting = (t.forgetting ?? 0) + 1;
      break;
    case 'context':
      if (fresh) t.context = { used: d.used || 0, limit: d.limit || 0, window: d.window || 0 };
      break;
    case 'compacting':
      begin(l);
      l.condensing = true;
      break;
    case 'compacted':
      if (fresh) {
        let note = 'Earlier parts of this conversation were condensed for the model. Nothing was removed from this page.';
        if (d.reason === 'nothing') note = 'There was nothing old enough to condense.';
        else if (d.before && d.after) note += ` About ${tokens(d.before)} tokens became ${tokens(d.after)}.`;
        t.messages.push({ id: seamID--, role: 'note', content: note, at });
      }
      break;
    case 'turn_done':
      settleThinking();
      // A turn that took a while, or went off and did things, ends with a
      // line saying so: the answer alone does not show that nothing more is
      // coming. The box sends the figures only for a turn that ran to its
      // end; a stopped or failed one has already said how it ended.
      if (fresh && d.ms !== undefined) t.messages.push(...finished(d.tools || 0, d.ms, at));
      if (l.since && typeof document !== 'undefined' && document.hidden) app.finishedUnseen = true;
      l.since = 0;
      l.busy = false;
      l.condensing = false;
      l.text = '';
      l.tool = '';
      l.waiting = false;
      l.timings = null;
      refreshConversations().catch(() => {});
      break;
  }
}
