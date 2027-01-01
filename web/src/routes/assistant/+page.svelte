<script lang="ts">
  import { onMount } from 'svelte';
  import { AiChatComposer, ProfileMenu, type AiComposerModel, type MeResponse, type SessionUser } from '@mwap/ui';
  import { apiFetch } from '$lib/api';
  import SignInView from '$lib/components/SignInView.svelte';

  const AI_MODELS: AiComposerModel[] = [
    { id: 'gemini-2.5-flash', label: 'Gemini 2.5 Flash', description: 'Fast email drafting & triage' }
  ];

  interface AiThread {
    id: string;
    title: string;
    updated_at: string;
  }
  interface AiMessage {
    id: string;
    role: string;
    content: string;
    created_at: string;
  }

  let loading = $state(true);
  let user = $state<SessionUser | null>(null);
  let turnstileSiteKey = $state<string | undefined>(undefined);
  let devLogin = $state(false);
  let appVersion = $state<string | undefined>(undefined);
  let threads = $state<AiThread[]>([]);
  let activeId = $state('');
  let messages = $state<AiMessage[]>([]);
  let prompt = $state('');
  let composerAttachments = $state<File[]>([]);
  let selectedModel = $state('gemini-2.5-flash');
  let sending = $state(false);

  async function init() {
    loading = true;
    try {
      const me = await apiFetch<MeResponse>('/api/me');
      turnstileSiteKey = me.turnstile_enabled ? (me.turnstile_site_key || '') : '';
      devLogin = Boolean(me.dev_login);
      appVersion = me.version || me.platform_version || undefined;
      if (!me.authenticated || !me.user) {
        user = null;
        return;
      }
      user = me.user;
      const list = await apiFetch<{ threads: AiThread[] }>('/api/threads');
      threads = list.threads || [];
      if (threads.length > 0) {
        await openThread(threads[0].id);
      }
    } catch {
      user = null;
    } finally {
      loading = false;
    }
  }

  async function createThread() {
    const t = await apiFetch<AiThread>('/api/threads', {
      method: 'POST',
      body: JSON.stringify({ title: 'Email Assistant' })
    });
    threads = [t, ...threads];
    activeId = t.id;
    messages = [];
  }

  async function openThread(id: string) {
    activeId = id;
    const res = await apiFetch<{ messages: AiMessage[] }>(`/api/threads/${id}`);
    messages = res.messages || [];
  }

  async function sendTurn({ text, attachments }: { text: string; attachments: File[]; model: string }) {
    const trimmed = text.trim();
    if (!trimmed && attachments.length === 0) return;
    if (!activeId) await createThread();
    sending = true;
    try {
      let content = trimmed;
      if (attachments.length > 0) {
        const names = attachments.map((f) => f.name).join(', ');
        content = content ? `${content}\n\n[Attached: ${names}]` : `[Attached: ${names}]`;
      }
      await apiFetch(`/api/threads/${activeId}/messages`, {
        method: 'POST',
        body: JSON.stringify({ content })
      });
      await openThread(activeId);
    } finally {
      sending = false;
    }
  }

  async function signOut() {
    await fetch('/auth/logout', { method: 'POST', credentials: 'same-origin' });
    user = null;
  }

  onMount(init);
</script>

{#if loading}
  <main class="ai-shell"><p>Loading AI Assistant…</p></main>
{:else if !user}
  <SignInView onSignedIn={init} {turnstileSiteKey} {devLogin} />
{:else}
  <div class="ai-shell">
    <header class="ai-head">
      <a class="btn" href="/">← Back to Inbox</a>
      <h1>✨ Email AI Assistant</h1>
      <button type="button" class="btn btn-primary" onclick={createThread}>+ New chat</button>
      <ProfileMenu {user} version={appVersion} onLogout={signOut} />
    </header>

    <div class="ai-grid">
      <aside class="card ai-list">
        {#each threads as t (t.id)}
          <button type="button" class="nav-item" class:active={activeId === t.id} onclick={() => openThread(t.id)}>
            {t.title}
          </button>
        {/each}
      </aside>

      <main class="card ai-chat">
        <div class="ai-msgs">
          {#if messages.length === 0}
            <p class="muted">Ask me to draft an email, polish a reply, or organize your household inbox.</p>
          {:else}
            {#each messages as m (m.id)}
              <div class={`bubble ${m.role}`}>
                <strong>{m.role === 'user' ? 'You' : 'Assistant'}</strong>
                <p>{m.content}</p>
              </div>
            {/each}
          {/if}
        </div>
        <AiChatComposer
          bind:value={prompt}
          bind:attachments={composerAttachments}
          placeholder="Draft a polite reply declining…"
          loading={sending}
          models={AI_MODELS}
          bind:selectedModel
          ariaLabel="Message Email AI Assistant"
          onSend={sendTurn}
        />
      </main>
    </div>
  </div>
{/if}

<style>
  .ai-shell {
    max-width: 1080px;
    margin: 0 auto;
    padding: 20px 18px;
  }
  .ai-head {
    display: flex;
    align-items: center;
    gap: 12px;
    margin-bottom: 16px;
  }
  .ai-head h1 { margin: 0; font-size: 1.35rem; margin-right: auto; }
  .ai-grid {
    display: grid;
    grid-template-columns: 240px 1fr;
    gap: 14px;
    min-height: 70dvh;
  }
  .ai-list {
    display: flex;
    flex-direction: column;
    gap: 4px;
  }
  .ai-chat {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }
  .ai-msgs {
    flex: 1;
    display: flex;
    flex-direction: column;
    gap: 10px;
    overflow-y: auto;
  }
  .bubble {
    padding: 10px 14px;
    border-radius: var(--r-md);
    background: var(--surface-subtle);
  }
  .bubble.user {
    background: var(--accent-soft);
    align-self: flex-end;
    max-width: 82%;
  }
  .bubble p { margin: 4px 0 0; white-space: pre-wrap; }
  .muted { color: var(--text-muted); }
  @media (max-width: 780px) {
    .ai-grid { grid-template-columns: 1fr; }
  }
</style>
