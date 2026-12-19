<script>
  import Intro from './Intro.svelte';
  import { app, refreshMe, touch } from '../lib/state.svelte.js';

  // editing is a persona id, 'new', or ''.
  let editing = $state('');
  let name = $state('');
  let character = $state('');
  let error = $state('');
  let saved = $state('');

  function open(p) {
    editing = p ? p.id : 'new';
    name = p ? p.name : '';
    character = p ? p.character : '';
    error = '';
    saved = '';
  }

  async function save(e) {
    e.preventDefault();
    error = '';
    try {
      if (editing === 'new') await touch('persona.create', { name, character });
      else await touch('persona.edit', { id: editing, name, character });
      await refreshMe();
      saved = `Saved ${name}.`;
      editing = '';
    } catch (err) {
      error = err.message;
    }
  }
</script>

<h1>Personas</h1>
<Intro>
  A persona is who you talk to: a name, a character you write, and a memory of its own. One persona never sees what
  another remembered. Its character shapes every conversation with it, so changing one takes your passkey.
</Intro>
{#if saved}<p class="ok small">{saved}</p>{/if}

<div class="card">
  {#each app.me.personas as p (p.id)}
    <div class="item">
      <div class="row">
        <h3 class="grow">{p.name}</h3>
        <button class="quiet" onclick={() => open(p)}>Edit</button>
      </div>
      {#if p.character}<div class="body dim small">{p.character}</div>
      {:else}<div class="dim small it">No character written yet.</div>{/if}
    </div>
  {/each}
</div>

{#if editing}
  <form class="card" onsubmit={save}>
    <h2>{editing === 'new' ? 'A new persona' : 'Edit persona'}</h2>
    <div class="field" style:margin-top=".8rem">
      <label for="pname">Name</label>
      <input id="pname" data-testid="persona-name" bind:value={name} required maxlength="64" autocomplete="off" />
    </div>
    <div class="field">
      <label for="pchar">Character</label>
      <textarea id="pchar" data-testid="persona-character" bind:value={character} rows="8" maxlength="8000" placeholder="How it speaks, what it is for, what it should keep in mind."></textarea>
    </div>
    {#if error}<p class="bad small">{error}</p>{/if}
    <div class="row">
      <button class="primary" data-testid="persona-save">Save with passkey</button>
      <button type="button" class="quiet" onclick={() => (editing = '')}>Cancel</button>
    </div>
  </form>
{:else if !app.me.device.narrowed}
  <div><button data-testid="persona-new" onclick={() => open(null)}>New persona</button></div>
{/if}
