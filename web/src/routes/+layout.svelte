<script lang="ts">
  import '../app.css';
  import { onMount } from 'svelte';
  import type { Snippet } from 'svelte';
  import { registerPWA } from '$lib/api';

  let { children }: { children: Snippet } = $props();

  onMount(() => {
    registerPWA();
  });
</script>

{@render children()}
