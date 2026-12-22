<script lang="ts">
  let { onSignedIn }: { onSignedIn?: () => void } = $props();
  let devEmail = $state('admin@localhost');
  let devName = $state('Admin User');
  let devLoading = $state(false);
  let devError = $state('');

  const isLocalhost =
    typeof window !== 'undefined' &&
    (window.location.hostname === '127.0.0.1' || window.location.hostname === 'localhost');

  const nextPath =
    typeof window !== 'undefined'
      ? encodeURIComponent(window.location.pathname + window.location.search)
      : '%2F';

  async function submitDevLogin(e: SubmitEvent) {
    e.preventDefault();
    devLoading = true;
    devError = '';
    try {
      const res = await fetch('/auth/dev/login', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ email: devEmail, display_name: devName, role: 'admin' })
      });
      if (!res.ok) {
        devError = `Dev login unavailable (HTTP ${res.status})`;
        return;
      }
      onSignedIn?.();
    } catch (err) {
      devError = err instanceof Error ? err.message : 'Login failed';
    } finally {
      devLoading = false;
    }
  }
</script>

<main class="signin-page">
  <section class="signin-card" aria-labelledby="signin-heading">
    <div class="signin-logo">
      <img src="/icon.svg" alt="" width="56" height="56" />
    </div>
    <h1 id="signin-heading">Sign in to Email</h1>
    <p class="signin-sub">
      Private household email powered by Sign in with Google, live push updates, and installable PWA support.
    </p>

    <a class="google-btn" href={`/auth/google/start?next=${nextPath}`}>
      <svg width="20" height="20" viewBox="0 0 24 24" aria-hidden="true">
        <path fill="#4285F4" d="M23.745 12.27c0-.7-.06-1.4-.19-2.07H12v4.51h6.6c-.29 1.52-1.14 2.82-2.4 3.68v3.05h3.88c2.27-2.09 3.665-5.17 3.665-9.17z"/>
        <path fill="#34A853" d="M12 24c3.24 0 5.95-1.08 7.93-2.91l-3.88-3.05c-1.08.72-2.45 1.16-4.05 1.16-3.12 0-5.77-2.11-6.72-4.96H1.29v3.14C3.26 21.3 7.31 24 12 24z"/>
        <path fill="#FBBC05" d="M5.28 14.24c-.24-.72-.38-1.49-.38-2.24s.14-1.52.38-2.24V6.62H1.29C.47 8.24 0 10.06 0 12s.47 3.76 1.29 5.38l3.99-3.14z"/>
        <path fill="#EA4335" d="M12 4.75c1.77 0 3.35.61 4.6 1.8l3.42-3.42C17.95 1.19 15.24 0 12 0 7.31 0 3.26 2.7 1.29 6.62l3.99 3.14c.95-2.85 3.6-4.96 6.72-4.96z"/>
      </svg>
      <span>Sign in with Google</span>
    </a>

    <p class="signin-note">Only allowlisted household Google accounts can access this mail server.</p>

    {#if isLocalhost}
      <details class="dev-box">
        <summary>Local Dev Sign-In (localhost only)</summary>
        <form onsubmit={submitDevLogin} class="dev-form">
          <label for="dev-email">Email</label>
          <input id="dev-email" class="input" type="email" bind:value={devEmail} required />
          <label for="dev-name">Display name</label>
          <input id="dev-name" class="input" type="text" bind:value={devName} required />
          {#if devError}
            <p class="dev-err" role="alert">{devError}</p>
          {/if}
          <button type="submit" class="btn btn-primary" disabled={devLoading}>
            {devLoading ? 'Signing in…' : 'Continue in Dev Mode'}
          </button>
        </form>
      </details>
    {/if}
  </section>
</main>

<style>
  .signin-page {
    min-height: 100dvh;
    display: grid;
    place-items: center;
    padding: 24px;
    background: radial-gradient(circle at top right, var(--accent-soft), transparent 45%), var(--bg);
  }
  .signin-card {
    width: min(420px, 100%);
    background: var(--surface);
    border: 1px solid var(--border-subtle);
    border-radius: 20px;
    padding: 36px 30px;
    box-shadow: var(--shadow-md);
    text-align: center;
  }
  .signin-logo {
    display: flex;
    justify-content: center;
    margin-bottom: 14px;
  }
  h1 {
    margin: 0 0 8px;
    font-size: 1.5rem;
    color: var(--text-strong);
  }
  .signin-sub {
    margin: 0 0 24px;
    color: var(--text-muted);
    font-size: 0.92rem;
  }
  .google-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 12px;
    width: 100%;
    min-height: 46px;
    padding: 10px 18px;
    border-radius: var(--r-pill);
    border: 1px solid var(--border);
    background: var(--surface-raised);
    color: var(--text-strong);
    font-weight: 600;
    text-decoration: none;
    box-shadow: var(--shadow-sm);
    transition: background 120ms var(--ease), box-shadow 120ms var(--ease);
  }
  .google-btn:hover {
    background: var(--hover);
    text-decoration: none;
  }
  .signin-note {
    margin: 18px 0 0;
    font-size: 0.8rem;
    color: var(--text-muted);
  }
  .dev-box {
    margin-top: 20px;
    text-align: left;
    border-top: 1px solid var(--border-subtle);
    padding-top: 12px;
    font-size: 0.85rem;
  }
  .dev-form {
    display: flex;
    flex-direction: column;
    gap: 8px;
    margin-top: 10px;
  }
  .dev-err {
    color: var(--danger);
    margin: 0;
    font-size: 0.82rem;
  }
</style>
