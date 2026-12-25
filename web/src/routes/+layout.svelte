<script lang="ts">
  import '../app.css';
  import { onMount } from 'svelte';
  import type { Snippet } from 'svelte';
  import { PwaInstallBanner, themeStore } from '@mwap/ui';
  import { registerPWA } from '$lib/api';

  let { children }: { children: Snippet } = $props();

  onMount(() => {
    const stopTheme = themeStore.init();
    registerPWA();
    return () => {
      stopTheme();
    };
  });
</script>

<PwaInstallBanner appName="Email" logoSrc="/icon-192.png" />
{@render children()}
