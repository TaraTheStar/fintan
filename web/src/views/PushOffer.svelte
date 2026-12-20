<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
<script>
  // Shown under a reminder or an alert a persona has just set, on a device
  // that would not be told of it with the page closed. It asks at the moment
  // the reason is in front of its person, and the click it takes is what
  // lets a browser show its own permission prompt.
  import { api } from '../lib/api.js';
  import * as notify from '../lib/push.js';
  import { guard } from '../lib/state.svelte.js';

  const dismissed = 'fintan-push-offer';

  let state = $state(null);
  let shown = $state(false);
  let busy = $state(false);
  let done = $state(false);
  let error = $state('');

  async function load() {
    if (localStorage.getItem(dismissed)) return;
    if (notify.needsHomeScreen()) {
      shown = true;
      return;
    }
    if (!notify.supported()) return;
    try {
      state = await guard(() => api.get('/api/push'));
      const held = state.on && (await notify.held());
      shown = !(state.on && !state.gone && held) || Notification.permission === 'denied';
    } catch {
      // An offer that cannot load is one not made.
    }
  }
  $effect(() => {
    load();
  });

  async function turnOn() {
    busy = true;
    error = '';
    try {
      // The key is already loaded, so the permission prompt is the first
      // thing the click does, while the browser still counts it as a click.
      await guard(() => notify.turnOn(state.key, state.on ? state.chosen : state.kinds));
      done = true;
    } catch (err) {
      error = err.message;
    } finally {
      busy = false;
    }
  }

  function notNow() {
    localStorage.setItem(dismissed, '1');
    shown = false;
  }
</script>

{#if shown}
  <div class="offer small" data-testid="push-offer">
    {#if done}
      <span>This device will be told. Which kinds is under <a href="#/settings">Settings</a>.</span>
    {:else if notify.needsHomeScreen()}
      <span>To be told on this iPhone with fintan closed, add it to the Home Screen (Share, then Add to Home Screen) and turn notifications on from there.</span>
      <button class="quiet" onclick={notNow}>Not now</button>
    {:else if Notification.permission === 'denied'}
      <span>This browser blocks notifications from this site, so you will be told only while fintan is open. They can be allowed in its settings for the site.</span>
      <button class="quiet" onclick={notNow}>Not now</button>
    {:else}
      <span>Be told on this device even when fintan is closed?</span>
      <button class="primary" data-testid="push-offer-on" disabled={busy} onclick={turnOn}>Turn on notifications</button>
      <button class="quiet" data-testid="push-offer-no" disabled={busy} onclick={notNow}>Not now</button>
    {/if}
    {#if error}<p class="bad">{error}</p>{/if}
  </div>
{/if}

<style>
  .offer {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem 0.75rem;
    margin: 0.25rem 0 0.75rem;
    padding: 0.6rem 0.8rem;
    border: 1px solid var(--line);
    border-radius: 6px;
  }
  .offer span {
    flex: 1 1 16rem;
  }
  .offer p {
    flex-basis: 100%;
    margin: 0;
  }
</style>
