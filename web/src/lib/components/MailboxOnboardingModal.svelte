<script lang="ts">
  import { onMount } from 'svelte';
  import type { SessionUser } from '@mwap/ui';
  import { apiFetch } from '$lib/api';
  import type { AliasCheckResponse, Mailbox } from '$lib/types';

  interface Props {
    user: SessionUser;
    emailDomain: string;
    suggestedAlias?: string;
    onComplete: (mb: Mailbox) => Promise<void> | void;
    onLogout: () => Promise<void> | void;
  }

  let { user, emailDomain, suggestedAlias = '', onComplete, onLogout }: Props = $props();

  let alias = $state(suggestedAlias);
  let displayName = $state(user.display_name || '');
  let checking = $state(false);
  let checkResult = $state<AliasCheckResponse | null>(null);
  let submitting = $state(false);
  let submitError = $state('');
  let debounceTimer: ReturnType<typeof setTimeout> | null = null;

  async function runAvailabilityCheck(value: string) {
    const trimmed = value.trim();
    if (!trimmed) {
      checkResult = null;
      checking = false;
      return;
    }
    checking = true;
    try {
      const res = await apiFetch<AliasCheckResponse>(
        `/api/mail/mailboxes/check?alias=${encodeURIComponent(trimmed)}`
      );
      if (alias.trim() === trimmed) {
        checkResult = res;
      }
    } catch {
      checkResult = null;
    } finally {
      checking = false;
    }
  }

  function onAliasInput() {
    submitError = '';
    if (debounceTimer) clearTimeout(debounceTimer);
    const val = alias;
    if (!val.trim()) {
      checkResult = null;
      checking = false;
      return;
    }
    checking = true;
    debounceTimer = setTimeout(() => {
      runAvailabilityCheck(val);
    }, 240);
  }

  async function handleSubmit(e: SubmitEvent) {
    e.preventDefault();
    submitError = '';
    if (!alias.trim()) {
      submitError = 'Please choose an email alias.';
      return;
    }
    submitting = true;
    try {
      const mb = await apiFetch<Mailbox>('/api/mail/mailboxes/onboard', {
        method: 'POST',
        body: JSON.stringify({
          alias: alias.trim(),
          display_name: displayName.trim() || user.display_name || alias.trim()
        })
      });
      await onComplete(mb);
    } catch (err) {
      submitError = err instanceof Error ? err.message : 'Could not create your mailbox';
      await runAvailabilityCheck(alias);
    } finally {
      submitting = false;
    }
  }

  onMount(() => {
    if (alias.trim()) {
      runAvailabilityCheck(alias);
    }
    return () => {
      if (debounceTimer) clearTimeout(debounceTimer);
    };
  });

  const canSubmit = $derived(
    Boolean(alias.trim()) &&
      !checking &&
      !submitting &&
      (checkResult === null || (checkResult.valid && checkResult.available))
  );
</script>

<main class="onboard-shell" aria-labelledby="onboard-title">
  <section class="onboard-card">
    <div class="onboard-head">
      <img class="onboard-logo" src="/icon.svg" alt="" width="40" height="40" />
      <div>
        <h1 id="onboard-title">Create your personal mailbox</h1>
        <p class="muted">
          Welcome, <strong>{user.display_name || user.email}</strong>! Pick your private
          <code>@{emailDomain}</code> email address to get started.
        </p>
      </div>
    </div>

    <form class="onboard-form" onsubmit={handleSubmit}>
      <div class="field-group">
        <label for="onboard-alias">Your email address</label>
        <div class="alias-input-wrap">
          <input
            id="onboard-alias"
            class="input alias-input"
            type="text"
            bind:value={alias}
            oninput={onAliasInput}
            placeholder="yourname"
            autocomplete="username"
            spellcheck="false"
            required
          />
          <span class="domain-suffix">@{emailDomain}</span>
        </div>

        <div class="availability-row" role="status" aria-live="polite">
          {#if checking}
            <span class="status-checking">Checking availability…</span>
          {:else if checkResult}
            {#if checkResult.valid && checkResult.available}
              <span class="status-ok">✓ <strong>{checkResult.address}</strong> is available</span>
            {:else}
              <span class="status-bad">✕ {checkResult.reason || 'Address unavailable'}</span>
            {/if}
          {:else}
            <span class="muted small">Letters, numbers, dots, hyphens, or underscores.</span>
          {/if}
        </div>
      </div>

      <div class="field-group">
        <label for="onboard-display">Sender display name</label>
        <input
          id="onboard-display"
          class="input"
          type="text"
          bind:value={displayName}
          placeholder="How your name appears on sent mail"
        />
      </div>

      {#if submitError}
        <p class="error-banner" role="alert">{submitError}</p>
      {/if}

      <div class="onboard-foot">
        <button type="button" class="btn btn-ghost" onclick={() => onLogout()}>Sign out</button>
        <button type="submit" class="btn btn-primary" disabled={!canSubmit}>
          {submitting ? 'Creating mailbox…' : 'Create my mailbox'}
        </button>
      </div>
    </form>

    <p class="privacy-note">
      Your personal mailbox is strictly private — only you can see your messages, drafts, and sent mail.
      Any household shared mailboxes you have access to will appear separately in the sidebar.
    </p>
  </section>
</main>

<style>
  .onboard-shell {
    min-height: 100dvh;
    display: grid;
    place-items: center;
    padding: 24px 16px;
    background: var(--surface-canvas, var(--surface-subtle));
  }
  .onboard-card {
    width: min(480px, 100%);
    padding: 28px 26px;
    border-radius: var(--r-lg, 16px);
    background: var(--surface-card, var(--surface-base));
    border: 1px solid var(--border-subtle);
    box-shadow: 0 18px 48px rgba(0, 0, 0, 0.12);
    display: flex;
    flex-direction: column;
    gap: 18px;
  }
  .onboard-head {
    display: flex;
    align-items: flex-start;
    gap: 14px;
  }
  .onboard-logo {
    flex-shrink: 0;
    border-radius: 10px;
  }
  .onboard-head h1 {
    margin: 0 0 4px;
    font-size: 1.25rem;
    line-height: 1.25;
  }
  .muted {
    margin: 0;
    color: var(--text-muted);
    font-size: 0.9rem;
    line-height: 1.45;
  }
  .small {
    font-size: 0.82rem;
  }
  .onboard-form {
    display: flex;
    flex-direction: column;
    gap: 14px;
  }
  .field-group {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .field-group label {
    font-size: 0.85rem;
    font-weight: 600;
  }
  .alias-input-wrap {
    display: flex;
    align-items: stretch;
    border: 1px solid var(--border-subtle);
    border-radius: var(--r-md, 10px);
    overflow: hidden;
    background: var(--surface-base);
  }
  .alias-input-wrap:focus-within {
    border-color: var(--accent);
    box-shadow: 0 0 0 3px var(--accent-soft);
  }
  .alias-input {
    flex: 1;
    border: none;
    border-radius: 0;
    min-width: 0;
  }
  .alias-input:focus {
    outline: none;
    box-shadow: none;
  }
  .domain-suffix {
    display: inline-flex;
    align-items: center;
    padding: 0 12px;
    background: var(--surface-subtle);
    color: var(--text-muted);
    font-family: var(--font-mono);
    font-size: 0.86rem;
    border-left: 1px solid var(--border-subtle);
    white-space: nowrap;
  }
  .availability-row {
    min-height: 20px;
    font-size: 0.84rem;
  }
  .status-checking {
    color: var(--text-muted);
  }
  .status-ok {
    color: var(--ok);
  }
  .status-bad {
    color: var(--danger);
    font-weight: 500;
  }
  .error-banner {
    margin: 0;
    padding: 10px 12px;
    border-radius: var(--r-sm, 8px);
    background: var(--danger-bg);
    color: var(--danger);
    font-size: 0.86rem;
    font-weight: 500;
  }
  .onboard-foot {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding-top: 4px;
  }
  .privacy-note {
    margin: 0;
    padding-top: 12px;
    border-top: 1px solid var(--border-subtle);
    font-size: 0.8rem;
    color: var(--text-muted);
    line-height: 1.45;
  }
</style>
