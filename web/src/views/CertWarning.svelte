<script>
  let { certificate } = $props();
</script>

{#if certificate?.expired}
  <div class="notice-bar bad">
    This box's certificate has expired. Your browser may refuse to open it until whoever runs the box renews it.
  </div>
{:else if certificate && certificate.daysLeft < 14}
  <div class="notice-bar">
    This box's certificate expires in {certificate.daysLeft} day{certificate.daysLeft === 1 ? '' : 's'}. Whoever runs the
    box should check that renewal is working.
  </div>
{/if}
