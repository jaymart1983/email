<script lang="ts">
  import { onMount } from 'svelte';
  import { ProfileMenu, type MeResponse, type SessionUser } from '@mwap/ui';
  import { apiFetch, connectMailEvents, formatShortDate } from '$lib/api';
  import type {
    BootstrapResponse,
    Contact,
    FolderCounts,
    Label,
    Mailbox,
    Message,
    Thread,
    ThreadDetail
  } from '$lib/types';
  import SignInView from '$lib/components/SignInView.svelte';
  import MailboxOnboardingModal from '$lib/components/MailboxOnboardingModal.svelte';
  import ComposeDock from '$lib/components/ComposeDock.svelte';
  import ThreadReader from '$lib/components/ThreadReader.svelte';

  let loadingAuth = $state(true);
  let user = $state<SessionUser | null>(null);
  let turnstileSiteKey = $state<string | undefined>(undefined);
  let devLogin = $state(false);
  let appVersion = $state<string | undefined>(undefined);
  let emailDomain = $state('');
  let transportName = $state('');
  let needsOnboarding = $state(false);
  let suggestedAlias = $state('');
  let mailboxes = $state<Mailbox[]>([]);
  let labels = $state<Label[]>([]);
  let contacts = $state<Contact[]>([]);
  let counts = $state<FolderCounts>({
    inbox: 0,
    inbox_unread: 0,
    starred: 0,
    snoozed: 0,
    sent: 0,
    drafts: 0,
    all: 0,
    spam: 0,
    trash: 0,
    label_unreads: {},
    mailbox_unread: {}
  });

  // Navigation & filter state
  let activeFolder = $state('inbox');
  let activeLabelId = $state('');
  let activeMailboxId = $state('');
  let searchInput = $state('');
  let activeQuery = $state('');
  let unreadOnly = $state(false);
  let threads = $state<Thread[]>([]);
  let loadingThreads = $state(false);

  // Selection & active thread reader
  let selectedIds = $state<Record<string, boolean>>({});
  let focusedIdx = $state(-1);
  let openDetail = $state<ThreadDetail | null>(null);
  let loadingThread = $state(false);

  // Compose & Undo-Send toast
  let composeOpen = $state(false);
  let composeInit = $state<{
    draftId?: string;
    mailboxId?: string;
    threadId?: string;
    inReplyTo?: string;
    to?: string;
    cc?: string;
    subject?: string;
    body?: string;
  } | undefined>(undefined);
  let undoDelaySeconds = $state(6);
  let toast = $state<{ text: string; undoMessageId?: string } | null>(null);
  let toastTimer: ReturnType<typeof setTimeout> | null = null;

  // Theme & native modal dialogs
  let scheme = $state<'system' | 'light' | 'dark'>('system');
  let mobileDrawerEl = $state<HTMLDialogElement | null>(null);
  let newLabelDialogEl = $state<HTMLDialogElement | null>(null);
  let shortcutsDialogEl = $state<HTMLDialogElement | null>(null);
  let searchInputEl = $state<HTMLInputElement | null>(null);
  let newLabelName = $state('');
  let newLabelColor = $state('#1d4ed8');

  const FOLDERS: Array<{ id: string; label: string; icon: string }> = [
    { id: 'inbox', label: 'Inbox', icon: '📥' },
    { id: 'starred', label: 'Starred', icon: '★' },
    { id: 'snoozed', label: 'Snoozed', icon: '⏰' },
    { id: 'sent', label: 'Sent', icon: '➤' },
    { id: 'drafts', label: 'Drafts', icon: '✎' },
    { id: 'all', label: 'All Mail', icon: '✉' },
    { id: 'spam', label: 'Spam', icon: '⚠' },
    { id: 'trash', label: 'Trash', icon: '🗑' }
  ];

  const LABEL_COLORS = ['#1d4ed8', '#0f766e', '#6d28d9', '#047857', '#b45309', '#be123c', '#0369a1'];

  const selectedList = $derived(Object.keys(selectedIds).filter((k) => selectedIds[k]));
  const myMailboxes = $derived(mailboxes.filter((m) => !m.is_shared));
  const sharedMailboxes = $derived(mailboxes.filter((m) => m.is_shared));

  function showToast(text: string, undoMessageId?: string, ms = 6500) {
    if (toastTimer) clearTimeout(toastTimer);
    toast = { text, undoMessageId };
    toastTimer = setTimeout(() => {
      toast = null;
    }, ms);
  }

  function applyScheme(next: 'system' | 'light' | 'dark') {
    scheme = next;
    try {
      localStorage.setItem('color-scheme', next);
    } catch {
      // ignore storage errors
    }
    const meta = document.querySelector('meta[name="color-scheme"]');
    if (meta) {
      meta.setAttribute('content', next === 'system' ? 'light dark' : next);
    }
  }

  function cycleTheme() {
    applyScheme(scheme === 'light' ? 'dark' : scheme === 'dark' ? 'system' : 'light');
  }

  async function loadBootstrap() {
    loadingAuth = true;
    try {
      const me = await apiFetch<MeResponse>('/api/me');
      turnstileSiteKey = me.turnstile_enabled ? (me.turnstile_site_key || '') : '';
      devLogin = Boolean(me.dev_login);
      appVersion = me.version || me.platform_version || undefined;
      if (!me.authenticated) {
        user = null;
        return;
      }
      const data = await apiFetch<BootstrapResponse>('/api/mail/bootstrap');
      user = me.user ?? data.user;
      emailDomain = data.email_domain;
      transportName = data.transport;
      needsOnboarding = Boolean(data.needs_onboarding);
      suggestedAlias = data.suggested_alias || '';
      mailboxes = data.mailboxes || [];
      labels = data.labels || [];
      if (data.counts) counts = data.counts;
      if (!needsOnboarding) {
        await Promise.all([loadThreads(), loadContacts()]);
      }
    } catch {
      user = null;
    } finally {
      loadingAuth = false;
    }
  }

  async function loadContacts() {
    try {
      const res = await apiFetch<{ contacts: Contact[] }>('/api/mail/contacts');
      contacts = res.contacts || [];
    } catch {
      // ignore
    }
  }

  async function loadThreads() {
    if (!user) return;
    loadingThreads = true;
    try {
      const params = new URLSearchParams();
      if (activeMailboxId) params.set('mailbox_id', activeMailboxId);
      if (activeLabelId) {
        params.set('label_id', activeLabelId);
      } else {
        params.set('folder', activeFolder);
      }
      if (activeQuery.trim()) params.set('q', activeQuery.trim());
      if (unreadOnly) params.set('unread', '1');
      const res = await apiFetch<{ threads: Thread[]; counts?: FolderCounts }>(`/api/mail/threads?${params.toString()}`);
      threads = res.threads || [];
      if (res.counts) counts = res.counts;
      selectedIds = {};
    } catch (err) {
      showToast(err instanceof Error ? err.message : 'Failed to load messages');
    } finally {
      loadingThreads = false;
    }
  }

  async function openThread(thread: Thread, loadRemote = false) {
    loadingThread = true;
    try {
      const qs = loadRemote ? '?remote_images=1' : '';
      const detail = await apiFetch<ThreadDetail>(`/api/mail/threads/${thread.id}${qs}`);
      openDetail = detail;
      if (detail.thread.unread_count > 0) {
        await apiFetch(`/api/mail/threads/${thread.id}`, {
          method: 'PATCH',
          body: JSON.stringify({ is_read: true })
        });
        detail.thread.unread_count = 0;
        threads = threads.map((t) => (t.id === thread.id ? { ...t, unread_count: 0 } : t));
        refreshCounts();
      }
    } catch (err) {
      showToast(err instanceof Error ? err.message : 'Could not open thread');
    } finally {
      loadingThread = false;
    }
  }

  async function refreshCounts() {
    try {
      const qs = activeMailboxId ? `?mailbox_id=${encodeURIComponent(activeMailboxId)}` : '';
      const data = await apiFetch<BootstrapResponse>(`/api/mail/bootstrap${qs}`);
      mailboxes = data.mailboxes || mailboxes;
      labels = data.labels || labels;
      if (data.counts) counts = data.counts;
    } catch {
      // ignore
    }
  }

  function selectFolder(folderId: string) {
    activeFolder = folderId;
    activeLabelId = '';
    openDetail = null;
    mobileDrawerEl?.close();
    loadThreads();
  }

  function selectLabel(labelId: string) {
    activeLabelId = labelId;
    openDetail = null;
    mobileDrawerEl?.close();
    loadThreads();
  }

  function selectMailbox(mbId: string) {
    activeMailboxId = mbId;
    openDetail = null;
    mobileDrawerEl?.close();
    loadThreads();
  }

  function runSearch(e?: SubmitEvent) {
    e?.preventDefault();
    activeQuery = searchInput;
    openDetail = null;
    loadThreads();
  }

  function toggleSearchChip(token: string) {
    if (searchInput.includes(token)) {
      searchInput = searchInput.replace(token, '').replace(/\s+/g, ' ').trim();
    } else {
      searchInput = (searchInput.trim() + ' ' + token).trim();
    }
    activeQuery = searchInput;
    loadThreads();
  }

  async function toggleStar(t: Thread, e?: MouseEvent) {
    e?.stopPropagation();
    const next = !t.is_starred;
    threads = threads.map((x) => (x.id === t.id ? { ...x, is_starred: next } : x));
    if (openDetail?.thread.id === t.id) {
      openDetail = { ...openDetail, thread: { ...openDetail.thread, is_starred: next } };
    }
    await apiFetch(`/api/mail/threads/${t.id}`, {
      method: 'PATCH',
      body: JSON.stringify({ is_starred: next })
    });
    refreshCounts();
  }

  async function quickThreadPatch(t: Thread, patch: Record<string, unknown>, label: string, e?: MouseEvent) {
    e?.stopPropagation();
    await apiFetch(`/api/mail/threads/${t.id}`, {
      method: 'PATCH',
      body: JSON.stringify(patch)
    });
    if (openDetail?.thread.id === t.id && (patch.folder === 'archive' || patch.folder === 'trash' || patch.folder === 'spam')) {
      openDetail = null;
    }
    showToast(label);
    await loadThreads();
  }

  async function updateOpenThread(patch: Record<string, unknown>) {
    if (!openDetail) return;
    const id = openDetail.thread.id;
    const updated = await apiFetch<Thread>(`/api/mail/threads/${id}`, {
      method: 'PATCH',
      body: JSON.stringify(patch)
    });
    if (patch.folder === 'archive' || patch.folder === 'trash' || patch.folder === 'spam' || patch.snoozed_until) {
      openDetail = null;
      showToast(patch.snoozed_until ? 'Conversation snoozed' : `Moved to ${patch.folder}`);
    } else {
      openDetail = { ...openDetail, thread: updated };
    }
    await loadThreads();
  }

  async function deleteOpenThread() {
    if (!openDetail) return;
    await apiFetch(`/api/mail/threads/${openDetail.thread.id}`, { method: 'DELETE' });
    openDetail = null;
    showToast('Conversation permanently deleted');
    await loadThreads();
  }

  async function runBulk(action: string) {
    if (selectedList.length === 0) return;
    await apiFetch('/api/mail/threads/bulk', {
      method: 'POST',
      body: JSON.stringify({ thread_ids: selectedList, action })
    });
    if (openDetail && selectedList.includes(openDetail.thread.id) && ['archive', 'trash', 'spam', 'delete'].includes(action)) {
      openDetail = null;
    }
    showToast(`Applied ${action} to ${selectedList.length} conversation(s)`);
    await loadThreads();
  }

  async function undoSend(messageId: string) {
    try {
      const res = await apiFetch<{ message: Message }>(`/api/mail/messages/${messageId}/undo`, { method: 'POST' });
      toast = null;
      composeInit = {
        draftId: res.message.id,
        mailboxId: res.message.mailbox_id,
        threadId: res.message.thread_id,
        to: (res.message.to || []).map((a) => a.email).join(', '),
        cc: (res.message.cc || []).map((a) => a.email).join(', '),
        subject: res.message.subject,
        body: res.message.text_body
      };
      composeOpen = true;
      showToast('Send undone — restored as draft');
      await loadThreads();
    } catch (err) {
      showToast(err instanceof Error ? err.message : 'Unable to undo send');
    }
  }

  async function createLabel(e: SubmitEvent) {
    e.preventDefault();
    if (!newLabelName.trim()) return;
    try {
      const lbl = await apiFetch<Label>('/api/mail/labels', {
        method: 'POST',
        body: JSON.stringify({ name: newLabelName.trim(), color: newLabelColor })
      });
      labels = [...labels, lbl];
      newLabelName = '';
      newLabelDialogEl?.close();
      showToast(`Label "${lbl.name}" created`);
    } catch (err) {
      showToast(err instanceof Error ? err.message : 'Failed to create label');
    }
  }

  async function signOut() {
    await fetch('/auth/logout', { method: 'POST', credentials: 'same-origin' });
    user = null;
    openDetail = null;
  }

  function folderBadge(id: string): number {
    switch (id) {
      case 'inbox': return counts.inbox_unread;
      case 'starred': return counts.starred;
      case 'snoozed': return counts.snoozed;
      case 'drafts': return counts.drafts;
      case 'spam': return counts.spam;
      case 'trash': return counts.trash;
      default: return 0;
    }
  }

  function senderSummary(t: Thread): string {
    if (!t.participants || t.participants.length === 0) return t.mailbox_address || '(unknown)';
    const first = t.participants[0];
    const base = first.name || first.email.split('@')[0];
    return t.participants.length > 1 ? `${base}, +${t.participants.length - 1}` : base;
  }

  function openCompose(init?: typeof composeInit) {
    composeInit = init;
    composeOpen = true;
    mobileDrawerEl?.close();
  }

  function handleSentMessage(msg: Message) {
    if (msg.delivery_status === 'pending_undo') {
      showToast('Message sending…', msg.id, (undoDelaySeconds + 1) * 1000);
    } else if (msg.delivery_status === 'scheduled') {
      showToast('Message scheduled');
    } else {
      showToast('Message sent');
    }
    loadThreads();
    if (openDetail && openDetail.thread.id === msg.thread_id) {
      openThread(openDetail.thread);
    }
  }

  function onGlobalKeydown(e: KeyboardEvent) {
    if (!user) return;
    const tag = (e.target as HTMLElement | null)?.tagName;
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || (e.target as HTMLElement | null)?.isContentEditable) {
      if (e.key === 'Escape') {
        (e.target as HTMLElement).blur();
      }
      return;
    }
    if (e.metaKey || e.ctrlKey || e.altKey) return;

    switch (e.key) {
      case 'c':
        e.preventDefault();
        openCompose();
        break;
      case '/':
        e.preventDefault();
        searchInputEl?.focus();
        break;
      case '?':
        e.preventDefault();
        shortcutsDialogEl?.showModal();
        break;
      case 'j':
        if (threads.length > 0) {
          focusedIdx = Math.min(threads.length - 1, focusedIdx + 1);
        }
        break;
      case 'k':
        if (threads.length > 0) {
          focusedIdx = Math.max(0, focusedIdx - 1);
        }
        break;
      case 'Enter':
      case 'o':
        if (focusedIdx >= 0 && threads[focusedIdx]) {
          openThread(threads[focusedIdx]);
        }
        break;
      case 'u':
        if (openDetail) openDetail = null;
        break;
      case 'e':
        if (openDetail) updateOpenThread({ folder: 'archive' });
        else if (focusedIdx >= 0 && threads[focusedIdx]) quickThreadPatch(threads[focusedIdx], { folder: 'archive' }, 'Archived');
        break;
      case 's':
        if (openDetail) toggleStar(openDetail.thread);
        else if (focusedIdx >= 0 && threads[focusedIdx]) toggleStar(threads[focusedIdx]);
        break;
      case '#':
        if (openDetail) updateOpenThread({ folder: 'trash' });
        else if (focusedIdx >= 0 && threads[focusedIdx]) quickThreadPatch(threads[focusedIdx], { folder: 'trash' }, 'Moved to Trash');
        break;
    }
  }

  onMount(() => {
    try {
      const savedScheme = localStorage.getItem('color-scheme');
      if (savedScheme === 'light' || savedScheme === 'dark') scheme = savedScheme;
      const savedUndo = Number(localStorage.getItem('email-undo-delay'));
      if (!Number.isNaN(savedUndo) && savedUndo >= 0 && savedUndo <= 30) undoDelaySeconds = savedUndo;
    } catch {
      // ignore
    }

    const params = new URLSearchParams(window.location.search);
    if (params.get('compose') === '1') {
      composeOpen = true;
    }

    let disconnectSSE = () => {};
    loadBootstrap().then(() => {
      if (user) {
        const targetThread = params.get('thread');
        if (targetThread) {
          const found = threads.find((t) => t.id === targetThread);
          if (found) openThread(found);
        }
        disconnectSSE = connectMailEvents((evt) => {
          if (evt.type === 'mail.received' || evt.type === 'mail.updated' || evt.type === 'mail.status') {
            loadThreads();
            if (evt.type === 'mail.received' && evt.data?.subject) {
              showToast(`New mail from ${String(evt.data.from || 'sender')}: ${String(evt.data.subject)}`);
            }
            if (openDetail && evt.data?.thread_id === openDetail.thread.id) {
              openThread(openDetail.thread);
            }
          }
        });
      }
    });

    window.addEventListener('keydown', onGlobalKeydown);
    return () => {
      window.removeEventListener('keydown', onGlobalKeydown);
      disconnectSSE();
    };
  });
</script>

{#if loadingAuth}
  <main class="loading-screen">
    <p>Loading Email…</p>
  </main>
{:else if !user}
  <SignInView onSignedIn={loadBootstrap} {turnstileSiteKey} {devLogin} />
{:else if needsOnboarding}
  <MailboxOnboardingModal
    {user}
    {emailDomain}
    {suggestedAlias}
    onComplete={async () => {
      needsOnboarding = false;
      await loadBootstrap();
    }}
    onLogout={signOut}
  />
{:else}
  <div class="mail-app">
    <header class="topbar">
      <button
        type="button"
        class="icon-btn mobile-menu-btn"
        aria-label="Open folders menu"
        onclick={() => mobileDrawerEl?.showModal()}
      >
        ☰
      </button>

      <a class="brand" href="/" onclick={(e) => { e.preventDefault(); selectFolder('inbox'); }}>
        <img class="brand-mark" src="/icon.svg" alt="" width="30" height="30" />
        <span>Email</span>
      </a>

      <search class="search-wrap">
        <form class="search-box" onsubmit={runSearch}>
          <span aria-hidden="true">🔍</span>
          <input
            bind:this={searchInputEl}
            type="search"
            aria-label="Search mail"
            bind:value={searchInput}
            placeholder={`Search mail (${emailDomain}) — try is:unread, from:, has:attachment`}
          />
          {#if searchInput}
            <button
              type="button"
              class="icon-btn"
              aria-label="Clear search"
              onclick={() => {
                searchInput = '';
                activeQuery = '';
                loadThreads();
              }}
            >
              ✕
            </button>
          {/if}
        </form>
      </search>

      <div class="topbar-actions">
        <button type="button" class="icon-btn" aria-label="Refresh inbox" onclick={loadThreads}>↻</button>
        <button type="button" class="icon-btn" aria-label={`Theme: ${scheme}`} onclick={cycleTheme}>
          {scheme === 'dark' ? '☾' : scheme === 'light' ? '☀' : '◐'}
        </button>
        <a class="icon-btn" href="/assistant" aria-label="AI Assistant">✨</a>
        <a class="icon-btn" href="/settings" aria-label="Settings">⚙</a>
        <button type="button" class="icon-btn" aria-label="Keyboard shortcuts" onclick={() => shortcutsDialogEl?.showModal()}>?</button>
        <ProfileMenu {user} version={appVersion} onLogout={signOut} />
      </div>
    </header>

    <div class="workspace">
      <aside class="sidebar" aria-label="Mail navigation">
        <button type="button" class="compose-fab" onclick={() => openCompose()}>
          <span>✎</span>
          <span>Compose</span>
        </button>

        <nav aria-label="Folders">
          {#each FOLDERS as f (f.id)}
            {@const badge = folderBadge(f.id)}
            <button
              type="button"
              class="nav-item"
              class:active={!activeLabelId && activeFolder === f.id}
              onclick={() => selectFolder(f.id)}
            >
              <span aria-hidden="true">{f.icon}</span>
              <span>{f.label}</span>
              {#if badge > 0}
                <span class="nav-badge">{badge}</span>
              {/if}
            </button>
          {/each}
        </nav>

        <div class="nav-section-head">
          <span>My Mailboxes</span>
          <a href="/settings" aria-label="Manage personal mailboxes">+</a>
        </div>
        <nav aria-label="My mailboxes">
          <button
            type="button"
            class="nav-item"
            class:active={activeMailboxId === ''}
            onclick={() => selectMailbox('')}
          >
            <span aria-hidden="true">📬</span>
            <span>All Mailboxes</span>
          </button>
          {#each myMailboxes as mb (mb.id)}
            {@const mbUnread = counts.mailbox_unread[mb.id] || 0}
            <button
              type="button"
              class="nav-item"
              class:active={activeMailboxId === mb.id}
              onclick={() => selectMailbox(mb.id)}
              title={mb.address}
            >
              <span aria-hidden="true">👤</span>
              <span class="nav-addr">{mb.address.split('@')[0]}</span>
              {#if mbUnread > 0}
                <span class="nav-badge">{mbUnread}</span>
              {/if}
            </button>
          {/each}
        </nav>

        {#if sharedMailboxes.length > 0 || user.role === 'admin'}
          <div class="nav-section-head">
            <span>Shared Mailboxes</span>
            {#if user.role === 'admin'}
              <a href="/settings#shared-mailboxes" aria-label="Manage shared mailboxes">+</a>
            {/if}
          </div>
          <nav aria-label="Shared mailboxes">
            {#if sharedMailboxes.length === 0}
              <p class="nav-empty">No shared mailboxes yet</p>
            {:else}
              {#each sharedMailboxes as mb (mb.id)}
                {@const mbUnread = counts.mailbox_unread[mb.id] || 0}
                <button
                  type="button"
                  class="nav-item"
                  class:active={activeMailboxId === mb.id}
                  onclick={() => selectMailbox(mb.id)}
                  title={`${mb.address}${mb.access_role === 'read' ? ' (Read-only)' : ''}`}
                >
                  <span aria-hidden="true">👥</span>
                  <span class="nav-addr">{mb.address.split('@')[0]}</span>
                  {#if mb.access_role === 'read'}
                    <span class="nav-role-tag">RO</span>
                  {/if}
                  {#if mbUnread > 0}
                    <span class="nav-badge">{mbUnread}</span>
                  {/if}
                </button>
              {/each}
            {/if}
          </nav>
        {/if}

        <div class="nav-section-head">
          <span>Labels</span>
          <button type="button" class="icon-btn tiny-btn" aria-label="Create label" onclick={() => newLabelDialogEl?.showModal()}>+</button>
        </div>
        <nav aria-label="Labels">
          {#each labels as lbl (lbl.id)}
            {@const lu = counts.label_unreads[lbl.id] || 0}
            <button
              type="button"
              class="nav-item"
              class:active={activeLabelId === lbl.id}
              onclick={() => selectLabel(lbl.id)}
            >
              <span class="dot" style={`background:${lbl.color}`}></span>
              <span>{lbl.name}</span>
              {#if lu > 0}
                <span class="nav-badge">{lu}</span>
              {/if}
            </button>
          {/each}
        </nav>
      </aside>

      <main class="mail-surface" class:split={Boolean(openDetail)} class:mobile-reading={Boolean(openDetail)}>
        <section class="list-pane" aria-label="Conversations">
          <div class="pane-toolbar">
            <label class="select-all-wrap">
              <input
                type="checkbox"
                aria-label="Select all conversations"
                checked={threads.length > 0 && selectedList.length === threads.length}
                onchange={(e) => {
                  const checked = (e.currentTarget as HTMLInputElement).checked;
                  const next: Record<string, boolean> = {};
                  if (checked) {
                    for (const t of threads) next[t.id] = true;
                  }
                  selectedIds = next;
                }}
              />
            </label>

            {#if selectedList.length > 0}
              <button type="button" class="btn btn-ghost" onclick={() => runBulk('archive')}>📥 Archive</button>
              <button type="button" class="btn btn-ghost" onclick={() => runBulk('spam')}>⚠ Spam</button>
              <button type="button" class="btn btn-ghost" onclick={() => runBulk(activeFolder === 'trash' ? 'delete' : 'trash')}>
                🗑 {activeFolder === 'trash' ? 'Delete forever' : 'Trash'}
              </button>
              <button type="button" class="btn btn-ghost" onclick={() => runBulk('read')}>Mark read</button>
              <button type="button" class="btn btn-ghost" onclick={() => runBulk('unread')}>Mark unread</button>
            {:else}
              <button
                type="button"
                class="chip-btn"
                class:active={unreadOnly}
                aria-pressed={unreadOnly}
                onclick={() => {
                  unreadOnly = !unreadOnly;
                  loadThreads();
                }}
              >
                Unread
              </button>
              <button
                type="button"
                class="chip-btn"
                class:active={searchInput.includes('has:attachment')}
                onclick={() => toggleSearchChip('has:attachment')}
              >
                Has attachment
              </button>
              <button
                type="button"
                class="chip-btn"
                class:active={searchInput.includes('is:starred')}
                onclick={() => toggleSearchChip('is:starred')}
              >
                Starred
              </button>
              <span class="toolbar-meta">
                {loadingThreads ? 'Loading…' : `${threads.length} conversation${threads.length === 1 ? '' : 's'}`}
                {#if transportName} · {transportName}{/if}
              </span>
            {/if}
          </div>

          <div class="thread-scroll">
            {#if threads.length === 0 && !loadingThreads}
              <div class="empty-state">
                <p class="empty-icon" aria-hidden="true">✉</p>
                <h2>No conversations in {activeLabelId ? 'this label' : activeFolder}</h2>
                <p>
                  {activeQuery
                    ? 'Try clearing or broadening your search filters.'
                    : `Your @${emailDomain} messages will appear here in real time.`}
                </p>
                <button type="button" class="btn btn-primary" onclick={() => openCompose()}>Compose email</button>
              </div>
            {:else}
              <ul class="thread-list">
                {#each threads as t, idx (t.id)}
                  {@const isChecked = Boolean(selectedIds[t.id])}
                  {@const isOpen = openDetail?.thread.id === t.id}
                  <li
                    class="thread-row"
                    class:unread={t.unread_count > 0}
                    class:selected={isChecked || focusedIdx === idx}
                    class:active-open={isOpen}
                  >
                    <input
                      type="checkbox"
                      aria-label={`Select ${t.subject}`}
                      checked={isChecked}
                      onchange={(e) => {
                        selectedIds = { ...selectedIds, [t.id]: (e.currentTarget as HTMLInputElement).checked };
                      }}
                    />

                    <button
                      type="button"
                      class="star-btn"
                      aria-label={t.is_starred ? 'Unstar' : 'Star'}
                      aria-pressed={t.is_starred}
                      onclick={(e) => toggleStar(t, e)}
                    >
                      <span class:starred={t.is_starred}>{t.is_starred ? '★' : '☆'}</span>
                    </button>

                    <button type="button" class="thread-open-btn" onclick={() => openThread(t)}>
                      <span class="thread-sender">
                        {senderSummary(t)}
                        {#if t.message_count > 1}
                          <span class="msg-count">{t.message_count}</span>
                        {/if}
                      </span>

                      <span class="thread-mid">
                        {#each t.label_ids as lid (lid)}
                          {@const lbl = labels.find((l) => l.id === lid)}
                          {#if lbl}
                            <span class="mini-label" style={`background:${lbl.color}`}>{lbl.name}</span>
                          {/if}
                        {/each}
                        <span class="thread-subject">{t.subject}</span>
                        <span class="thread-snippet">— {t.snippet}</span>
                      </span>
                    </button>

                    <div class="thread-right">
                      {#if t.has_attachments}
                        <span aria-label="Has attachments">📎</span>
                      {/if}
                      <time class="thread-date" datetime={t.last_message_at}>{formatShortDate(t.last_message_at)}</time>
                      <div class="row-hover-actions">
                        <button
                          type="button"
                          class="icon-btn tiny-btn"
                          aria-label="Archive"
                          onclick={(e) => quickThreadPatch(t, { folder: 'archive' }, 'Archived', e)}
                        >
                          📥
                        </button>
                        <button
                          type="button"
                          class="icon-btn tiny-btn"
                          aria-label="Trash"
                          onclick={(e) => quickThreadPatch(t, { folder: 'trash' }, 'Moved to Trash', e)}
                        >
                          🗑
                        </button>
                      </div>
                    </div>
                  </li>
                {/each}
              </ul>
            {/if}
          </div>
        </section>

        {#if openDetail}
          <ThreadReader
            detail={openDetail}
            {labels}
            {mailboxes}
            {undoDelaySeconds}
            onBack={() => (openDetail = null)}
            onUpdateThread={updateOpenThread}
            onDeleteThread={deleteOpenThread}
            onSentReply={handleSentMessage}
            onLoadRemoteImages={() => (openDetail ? openThread(openDetail.thread, true) : Promise.resolve())}
            onForward={(msg) =>
              openCompose({
                mailboxId: openDetail?.thread.mailbox_id,
                subject: `Fwd: ${msg.subject}`,
                body: `\n\n---------- Forwarded message ---------\nFrom: ${msg.from_name || msg.from_address} <${msg.from_address}>\nSubject: ${msg.subject}\n\n${msg.text_body}`
              })
            }
          />
        {:else if loadingThread}
          <div class="reader-pane empty-state"><p>Loading conversation…</p></div>
        {/if}
      </main>
    </div>
  </div>

  <!-- Mobile Navigation Drawer (<dialog> per Modern Web Guidance) -->
  <dialog bind:this={mobileDrawerEl} class="mobile-drawer" {...({ closedby: 'any' } as Record<string, string>)} aria-label="Mail navigation">
    <div class="drawer-inner">
      <div class="drawer-head">
        <strong>Email</strong>
        <button type="button" class="icon-btn" aria-label="Close navigation" onclick={() => mobileDrawerEl?.close()}>✕</button>
      </div>
      <button type="button" class="compose-fab" onclick={() => openCompose()}>✎ Compose</button>
      {#each FOLDERS as f (f.id)}
        {@const badge = folderBadge(f.id)}
        <button type="button" class="nav-item" class:active={!activeLabelId && activeFolder === f.id} onclick={() => selectFolder(f.id)}>
          <span>{f.icon}</span>
          <span>{f.label}</span>
          {#if badge > 0}<span class="nav-badge">{badge}</span>{/if}
        </button>
      {/each}
      <div class="nav-section-head"><span>My Mailboxes</span></div>
      <button type="button" class="nav-item" class:active={activeMailboxId === ''} onclick={() => selectMailbox('')}>📬 All Mailboxes</button>
      {#each myMailboxes as mb (mb.id)}
        <button type="button" class="nav-item" class:active={activeMailboxId === mb.id} onclick={() => selectMailbox(mb.id)}>
          <span>👤</span>
          <span>{mb.address}</span>
        </button>
      {/each}
      {#if sharedMailboxes.length > 0}
        <div class="nav-section-head"><span>Shared Mailboxes</span></div>
        {#each sharedMailboxes as mb (mb.id)}
          <button type="button" class="nav-item" class:active={activeMailboxId === mb.id} onclick={() => selectMailbox(mb.id)}>
            <span>👥</span>
            <span>{mb.address}</span>
            {#if mb.access_role === 'read'}<span class="nav-role-tag">RO</span>{/if}
          </button>
        {/each}
      {/if}
    </div>
  </dialog>

  <!-- Create Label Native Modal Dialog -->
  <dialog bind:this={newLabelDialogEl} {...({ closedby: 'any' } as Record<string, string>)} aria-labelledby="new-label-title">
    <form class="modal-body" onsubmit={createLabel}>
      <h1 id="new-label-title">New label</h1>
      <label for="lbl-name">Label name</label>
      <input id="lbl-name" class="input" type="text" bind:value={newLabelName} placeholder="e.g. Receipts, Travel, Kids" required />
      <div class="color-row">
        {#each LABEL_COLORS as col (col)}
          <button
            type="button"
            class="color-swatch"
            class:selected={newLabelColor === col}
            style={`background:${col}`}
            aria-label={`Select color ${col}`}
            onclick={() => (newLabelColor = col)}
          ></button>
        {/each}
      </div>
      <div class="modal-foot">
        <button type="button" class="btn" onclick={() => newLabelDialogEl?.close()}>Cancel</button>
        <button type="submit" class="btn btn-primary">Create</button>
      </div>
    </form>
  </dialog>

  <!-- Keyboard Shortcuts Native Modal Dialog -->
  <dialog bind:this={shortcutsDialogEl} {...({ closedby: 'any' } as Record<string, string>)} aria-labelledby="shortcuts-title">
    <div class="modal-body">
      <h1 id="shortcuts-title">Keyboard shortcuts</h1>
      <dl class="shortcuts-grid">
        <dt><kbd>c</kbd></dt><dd>Compose new message</dd>
        <dt><kbd>/</kbd></dt><dd>Focus search bar</dd>
        <dt><kbd>j</kbd> / <kbd>k</kbd></dt><dd>Move down / up list</dd>
        <dt><kbd>Enter</kbd> / <kbd>o</kbd></dt><dd>Open conversation</dd>
        <dt><kbd>u</kbd></dt><dd>Back to thread list</dd>
        <dt><kbd>e</kbd></dt><dd>Archive conversation</dd>
        <dt><kbd>s</kbd></dt><dd>Star / unstar conversation</dd>
        <dt><kbd>#</kbd></dt><dd>Move to Trash</dd>
        <dt><kbd>Ctrl</kbd>+<kbd>Enter</kbd></dt><dd>Send message from compose</dd>
      </dl>
      <div class="modal-foot">
        <button type="button" class="btn btn-primary" onclick={() => shortcutsDialogEl?.close()}>Close</button>
      </div>
    </div>
  </dialog>

  {#if composeOpen}
    <ComposeDock
      {mailboxes}
      {contacts}
      initialDraft={composeInit}
      {undoDelaySeconds}
      onClose={() => {
        composeOpen = false;
        composeInit = undefined;
      }}
      onSent={handleSentMessage}
      onSavedDraft={() => {
        showToast('Draft saved');
        loadThreads();
      }}
    />
  {/if}

  {#if toast}
    <div class="toast-bar" role="status" aria-live="polite">
      <span>{toast.text}</span>
      {#if toast.undoMessageId}
        <button type="button" onclick={() => undoSend(toast!.undoMessageId!)}>Undo</button>
      {/if}
      <button type="button" aria-label="Dismiss notification" onclick={() => (toast = null)}>✕</button>
    </div>
  {/if}
{/if}

<style>
  .loading-screen {
    min-height: 100dvh;
    display: grid;
    place-items: center;
    color: var(--text-muted);
  }
  .nav-addr {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .nav-empty {
    margin: 4px 12px 8px;
    font-size: 0.78rem;
    color: var(--text-muted);
  }
  .nav-role-tag {
    font-size: 0.65rem;
    font-weight: 700;
    padding: 1px 5px;
    border-radius: 4px;
    background: var(--surface-subtle);
    color: var(--text-muted);
    margin-left: auto;
  }
  .dot {
    width: 10px;
    height: 10px;
    border-radius: 50%;
    flex-shrink: 0;
  }
  .tiny-btn {
    width: 28px;
    height: 28px;
    font-size: 0.9rem;
  }
  .select-all-wrap {
    display: inline-flex;
    align-items: center;
    padding: 0 6px;
  }
  .chip-btn {
    padding: 4px 12px;
    border-radius: var(--r-pill);
    border: 1px solid var(--border-subtle);
    background: transparent;
    font-size: 0.82rem;
    cursor: pointer;
  }
  .chip-btn.active {
    background: var(--accent-soft);
    border-color: var(--accent);
    color: var(--accent);
    font-weight: 600;
  }
  .toolbar-meta {
    margin-left: auto;
    font-size: 0.8rem;
    color: var(--text-muted);
  }
  .star-btn {
    border: none;
    background: transparent;
    cursor: pointer;
    font-size: 1.05rem;
    color: var(--text-muted);
    padding: 0;
  }
  .starred {
    color: var(--star);
  }
  .msg-count {
    margin-left: 5px;
    font-size: 0.75rem;
    color: var(--text-muted);
    font-weight: 400;
  }
  .mini-label {
    color: #ffffff;
    font-size: 0.7rem;
    font-weight: 600;
    padding: 1px 6px;
    border-radius: 4px;
    flex-shrink: 0;
  }
  .thread-right {
    display: flex;
    align-items: center;
    gap: 6px;
  }
  .row-hover-actions {
    display: none;
    align-items: center;
    gap: 2px;
  }
  .thread-row:hover .row-hover-actions {
    display: flex;
  }
  .thread-row:hover .thread-date {
    display: none;
  }
  .empty-state {
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 8px;
    padding: 56px 24px;
    text-align: center;
    color: var(--text-muted);
  }
  .empty-icon {
    font-size: 2.5rem;
    margin: 0;
    opacity: 0.5;
  }
  .empty-state h2 {
    margin: 0;
    font-size: 1.1rem;
    color: var(--text-strong);
  }
  .mobile-drawer {
    margin: 0;
    height: 100dvh;
    max-height: 100dvh;
    width: min(300px, 84vw);
    border-radius: 0 16px 16px 0;
  }
  .drawer-inner {
    padding: 14px;
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .drawer-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 4px 8px 8px;
  }
  .modal-body {
    padding: 20px 22px;
    display: flex;
    flex-direction: column;
    gap: 12px;
  }
  .modal-body h1 {
    margin: 0;
    font-size: 1.15rem;
  }
  .color-row {
    display: flex;
    gap: 8px;
  }
  .color-swatch {
    width: 28px;
    height: 28px;
    border-radius: 50%;
    border: 2px solid transparent;
    cursor: pointer;
  }
  .color-swatch.selected {
    border-color: var(--text-strong);
    transform: scale(1.1);
  }
  .modal-foot {
    display: flex;
    justify-content: flex-end;
    gap: 8px;
    margin-top: 6px;
  }
  .shortcuts-grid {
    display: grid;
    grid-template-columns: auto 1fr;
    gap: 8px 16px;
    margin: 0;
    font-size: 0.9rem;
  }
  .shortcuts-grid dt {
    font-weight: 700;
  }
  .shortcuts-grid dd {
    margin: 0;
    color: var(--text-muted);
  }
  kbd {
    padding: 2px 6px;
    border-radius: 5px;
    border: 1px solid var(--border-subtle);
    background: var(--surface-subtle);
    font-family: var(--font-mono);
    font-size: 0.8rem;
  }
</style>
