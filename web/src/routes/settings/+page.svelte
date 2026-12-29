<script lang="ts">
  import { onMount } from 'svelte';
  import { ProfileMenu, ProfileSettingsPanel, type MeResponse, type SessionUser } from '@mwap/ui';
  import { apiFetch, enableWebPush } from '$lib/api';
  import type { BootstrapResponse, FilterRule, Label, Mailbox } from '$lib/types';
  import SignInView from '$lib/components/SignInView.svelte';

  let loading = $state(true);
  let user = $state<SessionUser | null>(null);
  let meData = $state<MeResponse | null>(null);
  let turnstileSiteKey = $state<string | undefined>(undefined);
  let devLogin = $state(false);
  let emailDomain = $state('');
  let mailboxes = $state<Mailbox[]>([]);
  let labels = $state<Label[]>([]);
  let rules = $state<FilterRule[]>([]);
  let statusMsg = $state('');

  // New mailbox form
  let newAddr = $state('');
  let newDisplayName = $state('');
  let newSig = $state('');
  let newShared = $state(false);
  let newCatchAll = $state(false);

  // New filter rule form
  let ruleName = $state('');
  let ruleFrom = $state('');
  let ruleSubject = $state('');
  let ruleLabelId = $state('');
  let ruleArchive = $state(false);
  let ruleStar = $state(false);
  let ruleMarkRead = $state(false);

  // Appearance & Undo-Send
  let scheme = $state<'system' | 'light' | 'dark'>('system');
  let accent = $state('blue');
  let undoDelay = $state(6);

  // Push notifications
  let vapidPublicKey = $state('');
  let pushStatus = $state('');

  // MCP settings
  let mcpUrl = $state('');
  let mcpClients = $state<Array<{ client_id: string; client_name: string; status: string }>>([]);
  let mcpPats = $state<Array<{ id: string; name: string; display_prefix: string; scopes: string[] }>>([]);
  let patName = $state('');
  let createdPat = $state('');

  const ACCENTS = ['blue', 'teal', 'violet', 'emerald', 'amber', 'rose'];

  async function loadAll() {
    loading = true;
    try {
      const me = await apiFetch<MeResponse>('/api/me');
      meData = me;
      turnstileSiteKey = me.turnstile_enabled ? (me.turnstile_site_key || '') : '';
      devLogin = Boolean(me.dev_login);
      if (!me.authenticated) {
        user = null;
        return;
      }
      const boot = await apiFetch<BootstrapResponse>('/api/mail/bootstrap');
      user = me.user ?? boot.user;
      emailDomain = boot.email_domain;
      mailboxes = boot.mailboxes || [];
      labels = boot.labels || [];
      rules = boot.rules || [];

      const [mcpData, notifData] = await Promise.all([
        apiFetch<{
          mcp_url: string;
          clients: Array<{ client_id: string; client_name: string; status: string }>;
          pats: Array<{ id: string; name: string; display_prefix: string; scopes: string[] }>;
        }>('/api/settings/mcp').catch(() => null),
        apiFetch<{ vapid_public_key?: string }>('/api/notifications').catch(() => null)
      ]);
      if (mcpData) {
        mcpUrl = mcpData.mcp_url || '';
        mcpClients = mcpData.clients || [];
        mcpPats = mcpData.pats || [];
      }
      if (notifData?.vapid_public_key) {
        vapidPublicKey = notifData.vapid_public_key;
      }
    } catch {
      user = null;
    } finally {
      loading = false;
    }
  }

  async function createMailbox(e: SubmitEvent) {
    e.preventDefault();
    statusMsg = '';
    try {
      await apiFetch('/api/mail/mailboxes', {
        method: 'POST',
        body: JSON.stringify({
          address: newAddr.trim(),
          display_name: newDisplayName.trim(),
          signature: newSig.trim(),
          is_shared: newShared,
          is_catch_all: newCatchAll
        })
      });
      newAddr = '';
      newDisplayName = '';
      newSig = '';
      newShared = false;
      newCatchAll = false;
      statusMsg = 'Mailbox address created.';
      await loadAll();
    } catch (err) {
      statusMsg = err instanceof Error ? err.message : 'Failed to create mailbox';
    }
  }

  async function saveMailboxMeta(mb: Mailbox) {
    await apiFetch(`/api/mail/mailboxes/${mb.id}`, {
      method: 'PATCH',
      body: JSON.stringify({
        display_name: mb.display_name,
        signature: mb.signature,
        is_default: mb.is_default,
        is_catch_all: mb.is_catch_all
      })
    });
    statusMsg = `Updated ${mb.address}`;
    await loadAll();
  }

  async function deleteMailbox(id: string) {
    await apiFetch(`/api/mail/mailboxes/${id}`, { method: 'DELETE' });
    statusMsg = 'Mailbox deleted.';
    await loadAll();
  }

  async function createRule(e: SubmitEvent) {
    e.preventDefault();
    await apiFetch('/api/mail/rules', {
      method: 'POST',
      body: JSON.stringify({
        name: ruleName.trim() || 'Mail filter',
        match_from: ruleFrom.trim(),
        match_subject: ruleSubject.trim(),
        action_label_id: ruleLabelId,
        action_archive: ruleArchive,
        action_star: ruleStar,
        action_mark_read: ruleMarkRead
      })
    });
    ruleName = '';
    ruleFrom = '';
    ruleSubject = '';
    ruleLabelId = '';
    ruleArchive = false;
    ruleStar = false;
    ruleMarkRead = false;
    statusMsg = 'Filter rule created.';
    await loadAll();
  }

  async function deleteRule(id: string) {
    await apiFetch(`/api/mail/rules/${id}`, { method: 'DELETE' });
    await loadAll();
  }

  function setAppearance(nextScheme: 'system' | 'light' | 'dark', nextAccent: string, nextUndo: number) {
    scheme = nextScheme;
    accent = nextAccent;
    undoDelay = nextUndo;
    try {
      localStorage.setItem('color-scheme', nextScheme);
      localStorage.setItem('mwap-accent', nextAccent);
      localStorage.setItem('email-undo-delay', String(nextUndo));
    } catch {
      // ignore
    }
    const meta = document.querySelector('meta[name="color-scheme"]');
    if (meta) meta.setAttribute('content', nextScheme === 'system' ? 'light dark' : nextScheme);
    document.documentElement.dataset.accent = nextAccent;
  }

  async function subscribePush() {
    pushStatus = '';
    try {
      const ok = await enableWebPush(vapidPublicKey);
      pushStatus = ok ? 'Push notifications enabled for this device!' : 'Notification permission was denied.';
    } catch (err) {
      pushStatus = err instanceof Error ? err.message : 'Failed to enable push';
    }
  }

  async function createPAT(e: SubmitEvent) {
    e.preventDefault();
    if (!patName.trim()) return;
    const res = await apiFetch<{ token: string }>('/api/settings/mcp/pats', {
      method: 'POST',
      body: JSON.stringify({ name: patName.trim(), scopes: ['read', 'write'] })
    });
    createdPat = res.token;
    patName = '';
    await loadAll();
  }

  async function revokePAT(id: string) {
    await apiFetch(`/api/settings/mcp/pats/${id}`, { method: 'DELETE' });
    await loadAll();
  }

  async function revokeClient(id: string) {
    await apiFetch(`/api/settings/mcp/clients/${encodeURIComponent(id)}`, { method: 'DELETE' });
    await loadAll();
  }

  async function signOut() {
    await fetch('/auth/logout', { method: 'POST', credentials: 'same-origin' });
    user = null;
    meData = null;
  }

  onMount(() => {
    try {
      const s = localStorage.getItem('color-scheme');
      if (s === 'light' || s === 'dark') scheme = s;
      const a = localStorage.getItem('mwap-accent');
      if (a && ACCENTS.includes(a)) accent = a;
      const u = Number(localStorage.getItem('email-undo-delay'));
      if (!Number.isNaN(u) && u >= 0 && u <= 30) undoDelay = u;
    } catch {
      // ignore
    }
    loadAll();
  });
</script>

{#if loading}
  <main class="settings-shell"><p>Loading settings…</p></main>
{:else if !user}
  <SignInView onSignedIn={loadAll} {turnstileSiteKey} {devLogin} />
{:else}
  <div class="settings-shell">
    <header class="settings-head">
      <a class="btn" href="/">← Back to Inbox</a>
      <h1>Settings</h1>
      <div class="head-profile">
        <ProfileMenu {user} version={meData?.version || meData?.platform_version || undefined} onLogout={signOut} />
      </div>
    </header>

    {#if statusMsg}
      <p class="status-banner" role="status">{statusMsg}</p>
    {/if}

    <div class="profile-panel-wrap">
      <ProfileSettingsPanel
        {user}
        me={meData}
        onUpdated={(updated) => {
          user = updated;
        }}
        onLogout={signOut}
      />
    </div>

    <main class="settings-grid">
      <section class="card">
        <h2>Mailboxes & Aliases (@{emailDomain})</h2>
        <p class="muted">Each household member gets their own private mailbox plus access to shared household addresses.</p>

        <div class="mb-list">
          {#each mailboxes as mb (mb.id)}
            <div class="mb-card">
              <div class="mb-top">
                <strong>{mb.address}</strong>
                {#if mb.is_default}<span class="pill ok">Default</span>{/if}
                {#if mb.is_shared}<span class="pill">Shared</span>{/if}
                {#if mb.is_catch_all}<span class="pill warn">Catch-All</span>{/if}
              </div>
              <div class="mb-fields">
                <input class="input" type="text" aria-label={`Display name for ${mb.address}`} bind:value={mb.display_name} placeholder="Display name" />
                <input class="input" type="text" aria-label={`Signature for ${mb.address}`} bind:value={mb.signature} placeholder="Email signature (optional)" />
              </div>
              <div class="mb-actions">
                <label><input type="checkbox" bind:checked={mb.is_default} /> Default sender</label>
                {#if user.role === 'admin'}
                  <label><input type="checkbox" bind:checked={mb.is_catch_all} /> Catch-all</label>
                {/if}
                <button type="button" class="btn btn-primary" onclick={() => saveMailboxMeta(mb)}>Save</button>
                {#if mailboxes.length > 1}
                  <button type="button" class="btn btn-danger" onclick={() => deleteMailbox(mb.id)}>Delete</button>
                {/if}
              </div>
            </div>
          {/each}
        </div>

        <form class="sub-form" onsubmit={createMailbox}>
          <h3>Add mailbox or alias</h3>
          <div class="row-2">
            <input class="input" type="text" bind:value={newAddr} placeholder={`local-part (e.g. family) @${emailDomain}`} required />
            <input class="input" type="text" bind:value={newDisplayName} placeholder="Display name" />
          </div>
          <input class="input" type="text" bind:value={newSig} placeholder="Optional signature" />
          {#if user.role === 'admin'}
            <div class="check-row">
              <label><input type="checkbox" bind:checked={newShared} /> Shared household mailbox</label>
              <label><input type="checkbox" bind:checked={newCatchAll} /> Set as domain catch-all</label>
            </div>
          {/if}
          <button type="submit" class="btn btn-primary">Create address</button>
        </form>
      </section>

      <section class="card">
        <h2>Appearance, Undo-Send & PWA Push</h2>
        <div class="pref-row">
          <label for="theme-select">Color mode</label>
          <select id="theme-select" class="input" value={scheme} onchange={(e) => setAppearance((e.currentTarget as HTMLSelectElement).value as 'system' | 'light' | 'dark', accent, undoDelay)}>
            <option value="system">System</option>
            <option value="light">Light</option>
            <option value="dark">Dark</option>
          </select>
        </div>

        <div class="pref-row">
          <span>Accent color</span>
          <div class="accent-row">
            {#each ACCENTS as a (a)}
              <button
                type="button"
                class="btn"
                class:btn-primary={accent === a}
                onclick={() => setAppearance(scheme, a, undoDelay)}
              >
                {a}
              </button>
            {/each}
          </div>
        </div>

        <div class="pref-row">
          <label for="undo-select">Undo-Send cancellation window</label>
          <select id="undo-select" class="input" value={String(undoDelay)} onchange={(e) => setAppearance(scheme, accent, Number((e.currentTarget as HTMLSelectElement).value))}>
            <option value="0">Off (send immediately)</option>
            <option value="5">5 seconds</option>
            <option value="6">6 seconds (default)</option>
            <option value="10">10 seconds</option>
            <option value="20">20 seconds</option>
          </select>
        </div>

        <div id="notifications" class="pref-row">
          <span>Push Notifications (PWA)</span>
          <div>
            <button type="button" class="btn btn-primary" onclick={subscribePush}>🔔 Enable Push Notifications</button>
            {#if pushStatus}<p class="muted small">{pushStatus}</p>{/if}
          </div>
        </div>
      </section>

      <section class="card">
        <h2>Inbox Filter Rules</h2>
        <p class="muted">Automatically label, star, archive, or mark incoming messages as read.</p>
        {#if rules.length > 0}
          <ul class="rule-list">
            {#each rules as r (r.id)}
              <li>
                <div>
                  <strong>{r.name}</strong>
                  <span class="muted small">
                    {r.match_from ? ` from:${r.match_from}` : ''}
                    {r.match_subject ? ` subject:${r.match_subject}` : ''}
                    {r.action_archive ? ' → Archive' : ''}
                    {r.action_star ? ' → Star' : ''}
                    {r.action_mark_read ? ' → Mark read' : ''}
                  </span>
                </div>
                <button type="button" class="btn btn-danger" onclick={() => deleteRule(r.id)}>Delete</button>
              </li>
            {/each}
          </ul>
        {/if}
        <form class="sub-form" onsubmit={createRule}>
          <input class="input" type="text" bind:value={ruleName} placeholder="Rule name (e.g. Receipts)" />
          <div class="row-2">
            <input class="input" type="text" bind:value={ruleFrom} placeholder="From contains…" />
            <input class="input" type="text" bind:value={ruleSubject} placeholder="Subject contains…" />
          </div>
          <select class="input" aria-label="Apply label" bind:value={ruleLabelId}>
            <option value="">No label</option>
            {#each labels as l (l.id)}
              <option value={l.id}>{l.name}</option>
            {/each}
          </select>
          <div class="check-row">
            <label><input type="checkbox" bind:checked={ruleArchive} /> Skip Inbox (Archive)</label>
            <label><input type="checkbox" bind:checked={ruleStar} /> Star</label>
            <label><input type="checkbox" bind:checked={ruleMarkRead} /> Mark read</label>
          </div>
          <button type="submit" class="btn btn-primary">Add rule</button>
        </form>
      </section>

      <section class="card">
        <h2>Connected AI & MCP Clients</h2>
        <p class="muted">Streamable HTTP MCP endpoint for Gemini, Claude, or Antigravity:</p>
        <p><code>{mcpUrl || '/mcp'}</code></p>

        {#if mcpClients.length > 0}
          <h3>OAuth 2.1 Clients</h3>
          <ul class="rule-list">
            {#each mcpClients as c (c.client_id)}
              <li>
                <span><strong>{c.client_name}</strong> ({c.status})</span>
                <button type="button" class="btn btn-danger" onclick={() => revokeClient(c.client_id)}>Revoke</button>
              </li>
            {/each}
          </ul>
        {/if}

        <h3>Personal Access Tokens (CLI / Automation)</h3>
        {#if createdPat}
          <div class="pat-reveal">
            <strong>Copy token now (shown once):</strong>
            <code>{createdPat}</code>
          </div>
        {/if}
        <form class="row-2" onsubmit={createPAT}>
          <input class="input" type="text" bind:value={patName} placeholder="Token name (e.g. Antigravity)" required />
          <button type="submit" class="btn btn-primary">Create PAT</button>
        </form>
        {#if mcpPats.length > 0}
          <ul class="rule-list">
            {#each mcpPats as p (p.id)}
              <li>
                <span><strong>{p.name}</strong> <code>{p.display_prefix}</code></span>
                <button type="button" class="btn btn-danger" onclick={() => revokePAT(p.id)}>Revoke</button>
              </li>
            {/each}
          </ul>
        {/if}
      </section>
    </main>
  </div>
{/if}

<style>
  .settings-shell {
    max-width: 1120px;
    margin: 0 auto;
    padding: 20px 18px 48px;
  }
  .settings-head {
    display: flex;
    align-items: center;
    gap: 14px;
    margin-bottom: 18px;
    flex-wrap: wrap;
  }
  .settings-head h1 {
    margin: 0;
    font-size: 1.45rem;
    margin-right: auto;
  }
  .head-profile {
    display: inline-flex;
    align-items: center;
  }
  .profile-panel-wrap {
    margin-bottom: 16px;
  }
  .status-banner {
    padding: 10px 14px;
    border-radius: var(--r-md);
    background: var(--ok-bg);
    color: var(--ok);
    font-weight: 600;
  }
  .settings-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(340px, 100%), 1fr));
    gap: 16px;
  }
  h2 { margin: 0 0 8px; font-size: 1.1rem; }
  h3 { margin: 14px 0 8px; font-size: 0.95rem; }
  .muted { color: var(--text-muted); font-size: 0.88rem; }
  .small { font-size: 0.82rem; }
  .mb-list {
    display: flex;
    flex-direction: column;
    gap: 10px;
    margin-bottom: 14px;
  }
  .mb-card {
    padding: 12px;
    border-radius: var(--r-md);
    border: 1px solid var(--border-subtle);
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .mb-top, .mb-actions, .check-row {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }
  .mb-fields, .row-2 {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 8px;
  }
  .sub-form {
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding-top: 10px;
    border-top: 1px solid var(--border-subtle);
  }
  .pref-row {
    display: flex;
    flex-direction: column;
    gap: 6px;
    margin-bottom: 14px;
  }
  .accent-row {
    display: flex;
    gap: 6px;
    flex-wrap: wrap;
  }
  .rule-list {
    list-style: none;
    padding: 0;
    margin: 0 0 12px;
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .rule-list li {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 8px 10px;
    border-radius: var(--r-sm);
    background: var(--surface-subtle);
  }
  .pat-reveal {
    padding: 10px;
    border-radius: var(--r-sm);
    background: var(--warn-bg);
    color: var(--warn);
    margin-bottom: 10px;
    word-break: break-all;
    display: flex;
    flex-direction: column;
    gap: 4px;
  }
</style>
