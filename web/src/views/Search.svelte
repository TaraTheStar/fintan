<script>
  import Intro from './Intro.svelte';
  import { api } from '../lib/api.js';
  import { snippet } from '../lib/markdown.js';
  import { guard, personaName } from '../lib/state.svelte.js';

  let q = $state('');
  let results = $state(null);
  let error = $state('');

  async function search(e) {
    e.preventDefault();
    error = '';
    try {
      results = await guard(() => api.get('/api/search?q=' + encodeURIComponent(q)));
    } catch (err) {
      error = err.message;
    }
  }
</script>

<h1>Search</h1>
<Intro>Looks through what you and your personas have said, and what they remember. It runs on the box.</Intro>
<form class="row" onsubmit={search}>
  <input data-testid="search-q" bind:value={q} placeholder="A word or two" maxlength="400" />
  <button class="primary" data-testid="search-go">Search</button>
</form>
{#if error}<p class="bad small">{error}</p>{/if}

{#if results}
  <h2>Said</h2>
  <div class="card">
    {#each results.messages as h (h.conversation + ':' + h.message)}
      <a class="item conv" href={`#/c/${h.conversation}`}>
        <div class="small dim">{h.title || 'Conversation'} · {personaName(h.persona)} · {h.role === 'user' ? 'you' : 'persona'}</div>
        <!-- snippet() escapes everything and marks only the matched words -->
        <div>{@html snippet(h.snippet)}</div>
      </a>
    {:else}
      <div class="dim small it">Nothing found.</div>
    {/each}
  </div>
  <h2>Remembered</h2>
  <div class="card">
    {#each results.memory as r (r.persona + ':' + r.id)}
      <div class="item">
        <div class="small dim">{r.persona ? personaName(r.persona) : 'about me'}</div>
        <h3>{r.title}</h3>
        {#if r.body}<div class="body small">{r.body}</div>{/if}
      </div>
    {:else}
      <div class="dim small it">Nothing found.</div>
    {/each}
  </div>
{/if}
