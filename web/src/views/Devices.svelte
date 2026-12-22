<script>
  import Intro from './Intro.svelte';
  import { api } from '../lib/api.js';
  import { app, guard, refreshMe, renewPasskey, signOut, touch } from '../lib/state.svelte.js';

  let devices = $state([]);
  let error = $state('');
  let link = $state(null);
  // The device whose reach is being edited, and the choice so far.
  let reachOf = $state('');
  let all = $state(true);
  let chosen = $state({});

  async function load() {
    try {
      devices = (await guard(() => api.get('/api/devices'))).devices;
    } catch (err) {
      error = err.message;
    }
  }
  $effect(() => {
    load();
  });

  async function add() {
    error = '';
    link = null;
    try {
      link = await touch('device.add', {});
    } catch (err) {
      error = err.message;
    }
  }

  async function remove(d) {
    error = '';
    try {
      const out = await touch('device.remove', { id: d.id });
      if (out.self) return signOut();
      await load();
    } catch (err) {
      error = err.message;
    }
  }

  // Only this device's own passkey can be replaced from here: the new one
  // is made by the authenticator in front of its person. It is offered,
  // never pressed: a browser cannot tell beforehand whether its
  // authenticator can make one, and few can.
  async function renew() {
    error = '';
    try {
      await renewPasskey();
    } catch (err) {
      error = `No post-quantum passkey was made, so this device keeps its passkey and still approves as before. ${err.message}`;
      await refreshMe().catch(() => {});
    }
    await load();
  }

  function editReach(d) {
    reachOf = d.id;
    all = !d.narrowed;
    chosen = Object.fromEntries(app.me.personas.map((p) => [p.id, !d.narrowed || d.personas.includes(p.id)]));
  }

  // Taking reach away needs no passkey; giving it does. The box decides
  // which this is, and the page follows what it says.
  async function saveReach(d) {
    error = '';
    const personas = app.me.personas.filter((p) => chosen[p.id]).map((p) => p.id);
    const widens = all ? d.narrowed : d.narrowed && personas.some((id) => !d.personas.includes(id));
    try {
      if (all && !d.narrowed) {
        reachOf = '';
        return;
      }
      if (widens) await touch('device.widen', all ? { id: d.id, all: true } : { id: d.id, personas });
      else await guard(() => api.post(`/api/devices/${d.id}/narrow`, { personas }));
      reachOf = '';
      await Promise.all([load(), refreshMe()]);
    } catch (err) {
      error = err.message;
    }
  }

  // How a device opens its person's conversations by itself, if it does.
  function unlocksBy(d) {
    if (d.recovering)
      return 'Came by a link the operator made for getting back in after losing every device. It reads nothing until your recovery key is typed on it. If you did not ask for it, remove it.';
    const kept = "Clearing a browser's data for this site loses the key it keeps; unlocking anywhere else, then touching the passkey there, sets it going again.";
    if (d.unlocks === 'passkey') {
      const first = 'Opens your conversations with its passkey.';
      if (!d.browsers) return first;
      const one = d.browsers === 1;
      return `${first} ${one ? 'One browser it is used in gets' : `${d.browsers} browsers it is used in get`} no secret from the passkey and ${one ? 'keeps a key of its' : 'keep a key of their'} own instead. ${kept}`;
    }
    if (d.unlocks === 'device') {
      const first = `Opens your conversations with a key its browser keeps, because its passkey gives no secret. ${kept}`;
      return d.prfAsked
        ? first
        : `${first} Its passkey was made before this box asked for a secret, and some security keys give one only from a passkey made while asking: made again, it may give one.`;
    }
    if (d.prf === '') return 'Not used since conversations were sealed. Sign in on it while another of your devices is unlocked, and it can then open them by itself.';
    return 'Cannot open your conversations by itself yet. Touch its passkey while another of your devices is unlocked.';
  }

  // What its passkey answered when last asked for a secret.
  const answers = {
    yes: 'gave a secret',
    enabled: 'was made able to give a secret',
    no: 'gave no secret',
    ignored: 'was asked for a secret and the browser did not answer',
  };

  const when = (s) => new Date(s).toLocaleDateString();
  const names = (d) => app.me.personas.filter((p) => d.personas.includes(p.id)).map((p) => p.name).join(', ') || 'none';
</script>

<h1>Devices</h1>
<Intro>
  Each device has its own passkey. A device you carry around can be limited to some of your personas, so that losing
  it does not open the rest.
</Intro>
{#if error}<p class="bad small">{error}</p>{/if}

<div class="card">
  {#each devices as d (d.id)}
    <div class="item">
      <div class="row wrap">
        <h3 class="grow">{d.name} {#if d.current}<span class="pill gold">this device</span>{/if}</h3>
        {#if !app.me.device.narrowed}<button class="quiet" data-testid="device-reach" onclick={() => editReach(d)}>Reach</button>{/if}
        <button class="quiet" onclick={() => remove(d)}>Remove</button>
      </div>
      <div class="small dim">
        {d.narrowed ? `limited to: ${names(d)}` : 'reaches all your personas'} · added {when(d.createdAt)} · last used {when(d.lastSeenAt)}
      </div>
      <div class="small dim" data-testid="device-secret">
        {unlocksBy(d)}
        {#if answers[d.prf]}Its passkey {answers[d.prf]}.{/if}
      </div>
      <div class="small dim" data-testid="device-pq">
        {d.postQuantum
          ? 'Its passkey is post-quantum: it signs with ML-DSA.'
          : 'Its passkey is not post-quantum: it signs with P-256.'}
        {#if !d.postQuantum && d.pqTried}Making one was tried, and none was made.{/if}
        {#if d.current && !d.postQuantum}
          <div>
            A passkey that signs with ML-DSA cannot be forged by whoever might one day break P-256. This one approves
            making it, and then stops working here. Few passkey managers and security keys can make one yet.
            <button class="quiet" data-testid="device-renew" onclick={renew}>Make a post-quantum passkey</button>
          </div>
        {/if}
      </div>
      {#if d.push === 'on'}
        <div class="small dim" data-testid="device-push">Sent notifications.</div>
      {:else if d.push === 'gone'}
        <div class="small gold" data-testid="device-push">Its browser's push service stopped taking notifications. Turn them on again in its Settings.</div>
      {/if}
      {#if reachOf === d.id}
        <div class="checks stack" style:margin-top=".7rem">
          <label><input type="checkbox" bind:checked={all} /> All personas, including ones made later</label>
          {#if !all}
            {#each app.me.personas as p (p.id)}
              <label><input type="checkbox" data-testid={`reach-${p.name}`} bind:checked={chosen[p.id]} /> {p.name}</label>
            {/each}
          {/if}
          <div class="row">
            <button class="primary" data-testid="reach-save" onclick={() => saveReach(d)}>Save</button>
            <button class="quiet" onclick={() => (reachOf = '')}>Cancel</button>
          </div>
          <p class="dim small">Taking reach away is immediate. Giving it back asks for your passkey.</p>
        </div>
      {/if}
    </div>
  {/each}
</div>

<div><button data-testid="device-add" onclick={add}>Add another device</button></div>
{#if link}
  <div class="card stack">
    <p>Open this link on the new device. It works once, until {new Date(link.expiresAt).toLocaleTimeString([], { timeStyle: 'short' })}.</p>
    <div class="link-box" data-testid="device-link">{link.link}</div>
    <p class="dim small">Anyone who opens it first becomes a device of yours, so send it only to yourself.</p>
  </div>
{/if}
