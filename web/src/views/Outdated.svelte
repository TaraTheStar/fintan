<script>
  // It never reloads by itself: somebody may be in the middle of typing.
  import { app, putOffReload } from '../lib/state.svelte.js';
</script>

{#if app.outdated}
  <div class="toast" role="status" data-testid="outdated">
    <p class="grow small"><b class="gold">fintan was updated.</b> Reload to use the new page.</p>
    <button class="primary" data-testid="reload" onclick={() => location.reload()}>Reload</button>
    <button class="quiet" data-testid="reload-later" onclick={putOffReload} aria-label="Not now">×</button>
  </div>
{/if}
