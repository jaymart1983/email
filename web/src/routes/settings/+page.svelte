<script lang="ts">
  import { onMount } from 'svelte';
  import { ProfileMenu, ProfileSettingsPanel, type MeResponse, type SessionUser } from '@mwap/ui';
  import { apiFetch, enableWebPush } from '$lib/api';
  import type {
    AdminMailboxesResponse,
    BootstrapResponse,
    CatchAllSettings,
    DirectoryUser,
    FilterRule,
    Label,
    Mailbox,
    MailboxMember,
    SharedAccessMode
  } from '$lib/types';
  import SignInView from '$lib/components/SignInView.svelte';
  import MailboxOnboardingModal from '$lib/components/MailboxOnboardingModal.svelte';

  let loading = $state(true);
  let user = $state<SessionUser | null>(null);
  let meData = $state<MeResponse | null>(null);
  let turnstileSiteKey = $state<string | undefined>(undefined);
  let devLogin = $state(false);
  let emailDomain = $state('');
  let needsOnboarding = $state(false);
  let suggestedAlias = $state('');
  let mailboxes = $state<Mailbox[]>([]);
  let labels = $state<Label[]>([]);
  let rules = $state<FilterRule[]>([]);
  let statusMsg = $state('');

  // Admin mailboxes, directory & catch-all routing state
  let adminMailboxes = $state<Mailbox[]>([]);
  let directoryUsers = $state<DirectoryUser[]>([]);
  let catchAllSettings = $state<CatchAllSettings>({
    enabled: true,
    mailbox_id: '',
    address: '',
    effective_address: ''
  });
  let catchAllEnabled = $state(true);
  let catchAllMailboxId = $state('');
  let catchAllCustomAlias = $state('');
  let savingCatchAll = $state(false);

  // New personal alias form
  let newAddr = $state('');
  let newDisplayName = $state('');
  let newSig = $state('');

  // Admin: create shared mailbox form
  let sharedAddr = $state('');
  let sharedDisplayName = $state('');
  let sharedSig = $state('');
  let sharedCatchAll = $state(false);
  let sharedMode = $state<SharedAccessMode>('all_users');
  let sharedMemberRoles = $state<Record<string, 'read' | 'send' | 'manage'>>({});

  // Admin: pre-assign personal mailbox form
  let preassignAddr = $state('');
  let preassignDisplayName = $state('');
  let preassignUserId = $state('');
  let preassignEmail = $state('');

  // Admin: inline state for editing shared members & ownership reassignment
  let memberDrafts = $state<Record<string, Record<string, 'read' | 'send' | 'manage'>>>({});
  let reassignOwnerDraft = $state<Record<string, string>>({});
  let reassignEmailDraft = $state<Record<string, string>>({});

  const myMailboxes = $derived(mailboxes.filter((m) => !m.is_shared));
  const adminSharedMailboxes = $derived(adminMailboxes.filter((m) => m.is_shared));
  const adminPersonalMailboxes = $derived(adminMailboxes.filter((m) => !m.is_shared));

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
      needsOnboarding = Boolean(boot.needs_onboarding);
      suggestedAlias = boot.suggested_alias || '';
      mailboxes = boot.mailboxes || [];
      labels = boot.labels || [];
      rules = boot.rules || [];

      const [mcpData, notifData, adminData] = await Promise.all([
        apiFetch<{
          mcp_url: string;
          clients: Array<{ client_id: string; client_name: string; status: string }>;
          pats: Array<{ id: string; name: string; display_prefix: string; scopes: string[] }>;
        }>('/api/settings/mcp').catch(() => null),
        apiFetch<{ vapid_public_key?: string }>('/api/notifications').catch(() => null),
        user?.role === 'admin'
          ? apiFetch<AdminMailboxesResponse>('/api/mail/admin/mailboxes').catch(() => null)
          : Promise.resolve(null)
      ]);
      if (mcpData) {
        mcpUrl = mcpData.mcp_url || '';
        mcpClients = mcpData.clients || [];
        mcpPats = mcpData.pats || [];
      }
      if (notifData?.vapid_public_key) {
        vapidPublicKey = notifData.vapid_public_key;
      }
      if (adminData) {
        adminMailboxes = adminData.mailboxes || [];
        directoryUsers = adminData.users || [];
        if (adminData.catch_all) {
          catchAllSettings = adminData.catch_all;
          catchAllEnabled = adminData.catch_all.enabled;
          catchAllMailboxId = adminData.catch_all.mailbox_id || '';
          catchAllCustomAlias = adminData.catch_all.mailbox_id
            ? ''
            : (adminData.catch_all.address || adminData.catch_all.effective_address || `catch-all@${emailDomain}`).split('@')[0];
        } else {
          catchAllSettings = {
            enabled: true,
            mailbox_id: '',
            address: '',
            effective_address: `catch-all@${emailDomain}`
          };
          catchAllEnabled = true;
          catchAllMailboxId = '';
          catchAllCustomAlias = 'catch-all';
        }
        const nextMembers: Record<string, Record<string, 'read' | 'send' | 'manage'>> = {};
        const nextOwner: Record<string, string> = {};
        const nextEmail: Record<string, string> = {};
        for (const mb of adminMailboxes) {
          if (mb.is_shared) {
            const map: Record<string, 'read' | 'send' | 'manage'> = {};
            for (const mm of mb.members || []) {
              map[mm.user_id] = mm.role;
            }
            nextMembers[mb.id] = map;
          } else {
            nextOwner[mb.id] = mb.owner_user_id || '';
            nextEmail[mb.id] = mb.assigned_email || '';
          }
        }
        memberDrafts = nextMembers;
        reassignOwnerDraft = nextOwner;
        reassignEmailDraft = nextEmail;
      }
    } catch {
      user = null;
    } finally {
      loading = false;
    }
  }

  function toggleNewSharedMember(userId: string, checked: boolean) {
    const next = { ...sharedMemberRoles };
    if (checked) {
      next[userId] = next[userId] || 'send';
    } else {
      delete next[userId];
    }
    sharedMemberRoles = next;
  }

  function setNewSharedMemberRole(userId: string, role: 'read' | 'send' | 'manage') {
    sharedMemberRoles = { ...sharedMemberRoles, [userId]: role };
  }

  function toggleExistingSharedMember(mbId: string, userId: string, checked: boolean) {
    const cur = { ...(memberDrafts[mbId] || {}) };
    if (checked) {
      cur[userId] = cur[userId] || 'send';
    } else {
      delete cur[userId];
    }
    memberDrafts = { ...memberDrafts, [mbId]: cur };
  }

  function setExistingSharedMemberRole(mbId: string, userId: string, role: 'read' | 'send' | 'manage') {
    const cur = { ...(memberDrafts[mbId] || {}) };
    cur[userId] = role;
    memberDrafts = { ...memberDrafts, [mbId]: cur };
  }

  function mapToMembers(m: Record<string, 'read' | 'send' | 'manage'> | undefined): MailboxMember[] {
    if (!m) return [];
    return Object.entries(m).map(([user_id, role]) => ({ user_id, role }));
  }

  async function createPersonalAlias(e: SubmitEvent) {
    e.preventDefault();
    statusMsg = '';
    try {
      await apiFetch('/api/mail/mailboxes', {
        method: 'POST',
        body: JSON.stringify({
          address: newAddr.trim(),
          display_name: newDisplayName.trim(),
          signature: newSig.trim(),
          is_shared: false
        })
      });
      newAddr = '';
      newDisplayName = '';
      newSig = '';
      statusMsg = 'Personal alias created.';
      await loadAll();
    } catch (err) {
      statusMsg = err instanceof Error ? err.message : 'Failed to create alias';
    }
  }

  async function createSharedMailbox(e: SubmitEvent) {
    e.preventDefault();
    statusMsg = '';
    try {
      await apiFetch('/api/mail/mailboxes', {
        method: 'POST',
        body: JSON.stringify({
          address: sharedAddr.trim(),
          display_name: sharedDisplayName.trim(),
          signature: sharedSig.trim(),
          is_shared: true,
          shared_access_mode: sharedMode,
          is_catch_all: sharedCatchAll,
          members: sharedMode === 'selected_users' ? mapToMembers(sharedMemberRoles) : []
        })
      });
      sharedAddr = '';
      sharedDisplayName = '';
      sharedSig = '';
      sharedCatchAll = false;
      sharedMode = 'all_users';
      sharedMemberRoles = {};
      statusMsg = 'Shared mailbox created.';
      await loadAll();
    } catch (err) {
      statusMsg = err instanceof Error ? err.message : 'Failed to create shared mailbox';
    }
  }

  async function createPreassignedMailbox(e: SubmitEvent) {
    e.preventDefault();
    statusMsg = '';
    try {
      await apiFetch('/api/mail/mailboxes', {
        method: 'POST',
        body: JSON.stringify({
          address: preassignAddr.trim(),
          display_name: preassignDisplayName.trim(),
          is_shared: false,
          owner_user_id: preassignUserId || undefined,
          assigned_email: !preassignUserId ? preassignEmail.trim() : undefined
        })
      });
      preassignAddr = '';
      preassignDisplayName = '';
      preassignUserId = '';
      preassignEmail = '';
      statusMsg = 'Personal mailbox assigned.';
      await loadAll();
    } catch (err) {
      statusMsg = err instanceof Error ? err.message : 'Failed to assign mailbox';
    }
  }

  async function saveMailboxMeta(mb: Mailbox) {
    statusMsg = '';
    try {
      await apiFetch(`/api/mail/mailboxes/${mb.id}`, {
        method: 'PATCH',
        body: JSON.stringify({
          display_name: mb.display_name,
          signature: mb.signature,
          is_default: mb.is_default
        })
      });
      statusMsg = `Updated ${mb.address}`;
      await loadAll();
    } catch (err) {
      statusMsg = err instanceof Error ? err.message : 'Failed to update mailbox';
    }
  }

  async function saveSharedMailboxAdmin(mb: Mailbox) {
    statusMsg = '';
    try {
      const mode = mb.shared_access_mode || 'selected_users';
      await apiFetch(`/api/mail/mailboxes/${mb.id}`, {
        method: 'PATCH',
        body: JSON.stringify({
          display_name: mb.display_name,
          signature: mb.signature,
          is_catch_all: mb.is_catch_all,
          shared_access_mode: mode,
          members: mapToMembers(memberDrafts[mb.id])
        })
      });
      statusMsg = `Saved shared mailbox ${mb.address}`;
      await loadAll();
    } catch (err) {
      statusMsg = err instanceof Error ? err.message : 'Failed to save shared mailbox';
    }
  }

  async function savePersonalOwnershipAdmin(mb: Mailbox) {
    statusMsg = '';
    try {
      const nextOwner = reassignOwnerDraft[mb.id] || '';
      const nextEmail = (reassignEmailDraft[mb.id] || '').trim();
      const payload: Record<string, unknown> = {
        is_catch_all: mb.is_catch_all
      };
      if (nextOwner) {
        payload.owner_user_id = nextOwner;
        payload.assigned_email = '';
      } else if (nextEmail) {
        payload.owner_user_id = '';
        payload.assigned_email = nextEmail;
      }
      await apiFetch(`/api/mail/mailboxes/${mb.id}`, {
        method: 'PATCH',
        body: JSON.stringify(payload)
      });
      statusMsg = `Updated ownership for ${mb.address}`;
      await loadAll();
    } catch (err) {
      statusMsg = err instanceof Error ? err.message : 'Failed to reassign mailbox';
    }
  }

  async function saveCatchAllRouting(e: SubmitEvent) {
    e.preventDefault();
    statusMsg = '';
    savingCatchAll = true;
    try {
      const payload = {
        enabled: catchAllEnabled,
        mailbox_id: catchAllEnabled ? catchAllMailboxId : '',
        address: catchAllEnabled && !catchAllMailboxId ? catchAllCustomAlias.trim() : ''
      };
      const updated = await apiFetch<CatchAllSettings>('/api/mail/admin/catch-all', {
        method: 'PUT',
        body: JSON.stringify(payload)
      });
      catchAllSettings = updated;
      statusMsg = updated.enabled
        ? `Catch-all routing active → ${updated.effective_address}`
        : 'Catch-all routing disabled (unmatched domain mail will be skipped).';
      await loadAll();
    } catch (err) {
      statusMsg = err instanceof Error ? err.message : 'Failed to save catch-all routing';
    } finally {
      savingCatchAll = false;
    }
  }

  async function deleteMailbox(id: string) {
    statusMsg = '';
    try {
      await apiFetch(`/api/mail/mailboxes/${id}`, { method: 'DELETE' });
      statusMsg = 'Mailbox deleted.';
      await loadAll();
    } catch (err) {
      statusMsg = err instanceof Error ? err.message : 'Failed to delete mailbox';
    }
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
{:else if needsOnboarding}
  <MailboxOnboardingModal
    {user}
    {emailDomain}
    {suggestedAlias}
    onComplete={async () => {
      needsOnboarding = false;
      await loadAll();
    }}
    onLogout={signOut}
  />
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
        <h2>My Mailboxes & Aliases (@{emailDomain})</h2>
        <p class="muted">Your private personal addresses. Only you can view or send from your personal mailboxes.</p>

        <div class="mb-list">
          {#each myMailboxes as mb (mb.id)}
            <div class="mb-card">
              <div class="mb-top">
                <strong>{mb.address}</strong>
                {#if mb.is_default}<span class="pill ok">Default</span>{/if}
                {#if mb.is_catch_all}<span class="pill warn">Catch-All</span>{/if}
              </div>
              <div class="mb-fields">
                <input class="input" type="text" aria-label={`Display name for ${mb.address}`} bind:value={mb.display_name} placeholder="Display name" />
                <input class="input" type="text" aria-label={`Signature for ${mb.address}`} bind:value={mb.signature} placeholder="Email signature (optional)" />
              </div>
              <div class="mb-actions">
                <label><input type="checkbox" bind:checked={mb.is_default} /> Default sender</label>
                <button type="button" class="btn btn-primary" onclick={() => saveMailboxMeta(mb)}>Save</button>
                {#if myMailboxes.length > 1}
                  <button type="button" class="btn btn-danger" onclick={() => deleteMailbox(mb.id)}>Delete</button>
                {/if}
              </div>
            </div>
          {/each}
        </div>

        <form class="sub-form" onsubmit={createPersonalAlias}>
          <h3>Add personal alias</h3>
          <div class="row-2">
            <input class="input" type="text" bind:value={newAddr} placeholder={`alias @${emailDomain}`} required />
            <input class="input" type="text" bind:value={newDisplayName} placeholder="Display name" />
          </div>
          <input class="input" type="text" bind:value={newSig} placeholder="Optional signature" />
          <button type="submit" class="btn btn-primary">Create personal alias</button>
        </form>
      </section>

      {#if user.role === 'admin'}
        <section id="shared-mailboxes" class="card admin-wide">
          <h2>Admin: Catch-All Routing, Shared Mailboxes &amp; Household Permissions</h2>

          <form class="catch-all-box" onsubmit={saveCatchAllRouting}>
            <div class="mb-top">
              <strong>Catch-All Routing (@{emailDomain})</strong>
              {#if catchAllSettings.enabled}
                <span class="pill ok">Active → {catchAllSettings.effective_address || `catch-all@${emailDomain}`}</span>
              {:else}
                <span class="pill warn">Disabled</span>
              {/if}
            </div>
            <p class="muted small">
              Controls where inbound mail sent to an unmatched <code>@{emailDomain}</code> address is delivered (default: <code>catch-all@{emailDomain}</code>).
            </p>
            <div class="check-row">
              <label>
                <input type="checkbox" bind:checked={catchAllEnabled} />
                Enable catch-all routing for unmatched domain addresses
              </label>
            </div>
            {#if catchAllEnabled}
              <div class="row-2">
                <select
                  class="input"
                  aria-label="Catch-all target mailbox"
                  bind:value={catchAllMailboxId}
                  onchange={() => {
                    if (catchAllMailboxId) catchAllCustomAlias = '';
                  }}
                >
                  <option value="">— Use default or custom alias below —</option>
                  {#if adminSharedMailboxes.length > 0}
                    <optgroup label="Shared Mailboxes">
                      {#each adminSharedMailboxes as mb (mb.id)}
                        <option value={mb.id}>{mb.address} (Shared)</option>
                      {/each}
                    </optgroup>
                  {/if}
                  {#if adminPersonalMailboxes.length > 0}
                    <optgroup label="Personal Mailboxes">
                      {#each adminPersonalMailboxes as mb (mb.id)}
                        <option value={mb.id}>{mb.address} ({mb.owner_name || mb.owner_email || 'Personal'})</option>
                      {/each}
                    </optgroup>
                  {/if}
                </select>
                <input
                  class="input"
                  type="text"
                  aria-label="Custom catch-all alias"
                  bind:value={catchAllCustomAlias}
                  disabled={Boolean(catchAllMailboxId)}
                  placeholder={`catch-all (or info) @${emailDomain}`}
                />
              </div>
            {/if}
            <div class="mb-actions">
              <button type="submit" class="btn btn-primary" disabled={savingCatchAll}>
                {savingCatchAll ? 'Saving…' : 'Save Catch-All Routing'}
              </button>
            </div>
          </form>

          <h3>Shared Mailboxes</h3>
          <p class="muted">
            Create shared household addresses (e.g. <code>family@{emailDomain}</code>, <code>bills@{emailDomain}</code>) with
            <strong>All Users (Default View)</strong> or <strong>Specific Users Only</strong> permissions.
          </p>

          {#if adminSharedMailboxes.length > 0}
            <div class="mb-list">
              {#each adminSharedMailboxes as mb (mb.id)}
                <div class="mb-card">
                  <div class="mb-top">
                    <strong>{mb.address}</strong>
                    <span class="pill">{mb.shared_access_mode === 'all_users' ? 'All Users (Default View)' : 'Specific Users Only'}</span>
                    {#if mb.is_catch_all}<span class="pill warn">Catch-All</span>{/if}
                  </div>
                  <div class="mb-fields">
                    <input class="input" type="text" aria-label={`Display name for ${mb.address}`} bind:value={mb.display_name} placeholder="Display name" />
                    <input class="input" type="text" aria-label={`Signature for ${mb.address}`} bind:value={mb.signature} placeholder="Signature (optional)" />
                  </div>

                  <div class="access-mode-box">
                    <span class="field-label">Access Mode</span>
                    <div class="radio-row">
                      <label>
                        <input
                          type="radio"
                          name={`mode-${mb.id}`}
                          value="all_users"
                          checked={mb.shared_access_mode === 'all_users'}
                          onchange={() => { mb.shared_access_mode = 'all_users'; }}
                        />
                        All Users (Default View)
                      </label>
                      <label>
                        <input
                          type="radio"
                          name={`mode-${mb.id}`}
                          value="selected_users"
                          checked={mb.shared_access_mode !== 'all_users'}
                          onchange={() => { mb.shared_access_mode = 'selected_users'; }}
                        />
                        Specific Users Only
                      </label>
                    </div>

                    {#if mb.shared_access_mode !== 'all_users'}
                      <div class="member-grid">
                        {#each directoryUsers as du (du.id)}
                          {@const curRole = memberDrafts[mb.id]?.[du.id]}
                          <div class="member-row">
                            <label class="member-check">
                              <input
                                type="checkbox"
                                checked={Boolean(curRole)}
                                onchange={(e) => toggleExistingSharedMember(mb.id, du.id, (e.currentTarget as HTMLInputElement).checked)}
                              />
                              <span>{du.display_name || du.email}</span>
                              <span class="muted small">({du.email})</span>
                            </label>
                            {#if curRole}
                              <select
                                class="input role-select"
                                aria-label={`Permission for ${du.email}`}
                                value={curRole}
                                onchange={(e) =>
                                  setExistingSharedMemberRole(
                                    mb.id,
                                    du.id,
                                    (e.currentTarget as HTMLSelectElement).value as 'read' | 'send' | 'manage'
                                  )
                                }
                              >
                                <option value="read">Read only</option>
                                <option value="send">Read &amp; Send</option>
                                <option value="manage">Manage</option>
                              </select>
                            {/if}
                          </div>
                        {/each}
                      </div>
                    {/if}
                  </div>

                  <div class="mb-actions">
                    <label><input type="checkbox" bind:checked={mb.is_catch_all} /> Domain catch-all</label>
                    <button type="button" class="btn btn-primary" onclick={() => saveSharedMailboxAdmin(mb)}>Save shared mailbox</button>
                    <button type="button" class="btn btn-danger" onclick={() => deleteMailbox(mb.id)}>Delete</button>
                  </div>
                </div>
              {/each}
            </div>
          {/if}

          <form class="sub-form" onsubmit={createSharedMailbox}>
            <h3>Create Shared Mailbox</h3>
            <div class="row-2">
              <input class="input" type="text" bind:value={sharedAddr} placeholder={`family or bills @${emailDomain}`} required />
              <input class="input" type="text" bind:value={sharedDisplayName} placeholder="Display name (e.g. Family Inbox)" />
            </div>
            <input class="input" type="text" bind:value={sharedSig} placeholder="Optional signature" />

            <div class="access-mode-box">
              <span class="field-label">Who can access this shared mailbox?</span>
              <div class="radio-row">
                <label>
                  <input type="radio" name="new-shared-mode" value="all_users" bind:group={sharedMode} />
                  All Users (Default View) — auto-visible to all current &amp; future users
                </label>
                <label>
                  <input type="radio" name="new-shared-mode" value="selected_users" bind:group={sharedMode} />
                  Specific Users Only — pick members &amp; permissions below
                </label>
              </div>

              {#if sharedMode === 'selected_users'}
                <div class="member-grid">
                  {#each directoryUsers as du (du.id)}
                    {@const curRole = sharedMemberRoles[du.id]}
                    <div class="member-row">
                      <label class="member-check">
                        <input
                          type="checkbox"
                          checked={Boolean(curRole)}
                          onchange={(e) => toggleNewSharedMember(du.id, (e.currentTarget as HTMLInputElement).checked)}
                        />
                        <span>{du.display_name || du.email}</span>
                        <span class="muted small">({du.email})</span>
                      </label>
                      {#if curRole}
                        <select
                          class="input role-select"
                          aria-label={`Initial permission for ${du.email}`}
                          value={curRole}
                          onchange={(e) =>
                            setNewSharedMemberRole(
                              du.id,
                              (e.currentTarget as HTMLSelectElement).value as 'read' | 'send' | 'manage'
                            )
                          }
                        >
                          <option value="read">Read only</option>
                          <option value="send">Read &amp; Send</option>
                          <option value="manage">Manage</option>
                        </select>
                      {/if}
                    </div>
                  {/each}
                </div>
              {/if}
            </div>

            <div class="check-row">
              <label><input type="checkbox" bind:checked={sharedCatchAll} /> Set as domain catch-all</label>
            </div>
            <button type="submit" class="btn btn-primary">Create shared mailbox</button>
          </form>

          <div class="sub-form">
            <h3>Personal Mailbox Ownership &amp; Pre-Assignment</h3>
            <p class="muted small">
              Reassign an existing personal mailbox to another registered user, or pre-assign by email so it binds automatically on first sign-in.
              Admins only manage ownership metadata and never see other users' private messages.
            </p>

            {#if adminPersonalMailboxes.length > 0}
              <div class="mb-list">
                {#each adminPersonalMailboxes as mb (mb.id)}
                  <div class="mb-card">
                    <div class="mb-top">
                      <strong>{mb.address}</strong>
                      {#if mb.owner_user_id}
                        <span class="pill ok">Owner: {mb.owner_name || mb.owner_email || mb.owner_user_id}</span>
                      {:else if mb.assigned_email}
                        <span class="pill warn">Pre-assigned: {mb.assigned_email}</span>
                      {:else}
                        <span class="pill">Unassigned</span>
                      {/if}
                    </div>
                    <div class="row-2">
                      <select
                        class="input"
                        aria-label={`Assign registered user for ${mb.address}`}
                        value={reassignOwnerDraft[mb.id] || ''}
                        onchange={(e) => {
                          const val = (e.currentTarget as HTMLSelectElement).value;
                          reassignOwnerDraft = { ...reassignOwnerDraft, [mb.id]: val };
                          if (val) reassignEmailDraft = { ...reassignEmailDraft, [mb.id]: '' };
                        }}
                      >
                        <option value="">— Pre-assign by email instead —</option>
                        {#each directoryUsers as du (du.id)}
                          <option value={du.id}>{du.display_name || du.email} ({du.email})</option>
                        {/each}
                      </select>
                      <input
                        class="input"
                        type="email"
                        aria-label={`Pre-assign email for ${mb.address}`}
                        placeholder="user@example.com (binds on first login)"
                        disabled={Boolean(reassignOwnerDraft[mb.id])}
                        value={reassignEmailDraft[mb.id] || ''}
                        oninput={(e) => {
                          reassignEmailDraft = { ...reassignEmailDraft, [mb.id]: (e.currentTarget as HTMLInputElement).value };
                        }}
                      />
                    </div>
                    <div class="mb-actions">
                      <button type="button" class="btn btn-primary" onclick={() => savePersonalOwnershipAdmin(mb)}>Save assignment</button>
                    </div>
                  </div>
                {/each}
              </div>
            {/if}

            <form class="sub-form" onsubmit={createPreassignedMailbox}>
              <h3>Pre-Assign New Personal Mailbox</h3>
              <div class="row-2">
                <input class="input" type="text" bind:value={preassignAddr} placeholder={`local-part @${emailDomain}`} required />
                <input class="input" type="text" bind:value={preassignDisplayName} placeholder="Display name" />
              </div>
              <div class="row-2">
                <select class="input" aria-label="Registered user" bind:value={preassignUserId}>
                  <option value="">— Pre-assign by email below —</option>
                  {#each directoryUsers as du (du.id)}
                    <option value={du.id}>{du.display_name || du.email} ({du.email})</option>
                  {/each}
                </select>
                <input
                  class="input"
                  type="email"
                  bind:value={preassignEmail}
                  placeholder="Future user login email"
                  disabled={Boolean(preassignUserId)}
                  required={!preassignUserId}
                />
              </div>
              <button type="submit" class="btn btn-primary">Create &amp; assign mailbox</button>
            </form>
          </div>
        </section>
      {/if}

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
  .admin-wide {
    grid-column: 1 / -1;
  }
  .catch-all-box {
    padding: 14px;
    border-radius: var(--r-md);
    border: 1px solid var(--border-subtle);
    background: var(--surface-subtle);
    display: flex;
    flex-direction: column;
    gap: 10px;
    margin-bottom: 16px;
  }
  .access-mode-box {
    padding: 10px 12px;
    border-radius: var(--r-sm);
    background: var(--surface-subtle);
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .field-label {
    font-size: 0.82rem;
    font-weight: 600;
  }
  .radio-row {
    display: flex;
    flex-direction: column;
    gap: 6px;
    font-size: 0.86rem;
  }
  .radio-row label {
    display: flex;
    align-items: center;
    gap: 6px;
    cursor: pointer;
  }
  .member-grid {
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding-top: 6px;
    border-top: 1px solid var(--border-subtle);
  }
  .member-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    flex-wrap: wrap;
  }
  .member-check {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 0.86rem;
    cursor: pointer;
  }
  .role-select {
    width: auto;
    min-width: 130px;
    padding: 4px 8px;
    font-size: 0.82rem;
  }
</style>
