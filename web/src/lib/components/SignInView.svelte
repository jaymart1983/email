<script lang="ts">
  import { SignInCard } from '@mwap/ui';

  let {
    onSignedIn,
    turnstileSiteKey,
    devLogin = false
  }: {
    onSignedIn?: () => void;
    turnstileSiteKey?: string;
    devLogin?: boolean;
  } = $props();

  const nextPath =
    typeof window !== 'undefined'
      ? window.location.pathname + window.location.search
      : '/';
</script>

<main class="signin-page">
  <SignInCard
    appName="Email"
    tagline="Private household email powered by Sign in with Google, live push updates, and installable PWA support."
    logoSrc="/logo.svg"
    {nextPath}
    {devLogin}
    {turnstileSiteKey}
    onDevSignedIn={onSignedIn}
    onSignedIn={() => onSignedIn?.()}
  />
</main>

<style>
  .signin-page {
    min-height: 100dvh;
    background: radial-gradient(circle at top right, var(--accent-soft), transparent 45%), var(--bg);
  }
</style>
