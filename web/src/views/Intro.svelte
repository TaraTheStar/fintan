<script>
  // A page's explanation. Where the page is one column wide it is a single
  // line until its person asks for the rest, so the page's own content is
  // not pushed off the screen by the words about it.
  let { children } = $props();
  let open = $state(false);
</script>

<div class="intro" class:open>
  <p class="dim">{@render children()}</p>
  <button type="button" class="quiet more" aria-expanded={open} onclick={() => (open = !open)}>{open ? 'less' : 'more'}</button>
</div>
