<script lang="ts">
  import {
    apiFetch,
    avatarColor,
    buildSandboxedEmailDoc,
    formatAddresses,
    formatBytes,
    formatFullDate,
    formatShortDate,
    initials
  } from '$lib/api';
  import type { Label, Mailbox, Message, Thread, ThreadDetail, ThreadSummary } from '$lib/types';

  interface Props {
    detail: ThreadDetail;
    labels: Label[];
    mailboxes: Mailbox[];
    undoDelaySeconds: number;
    onBack: () => void;
    onUpdateThread: (patch: Record<string, unknown>) => Promise<void>;
    onDeleteThread: () => Promise<void>;
    onSentReply: (msg: Message) => void;
    onLoadRemoteImages: () => Promise<void>;
    onForward: (msg: Message) => void;
  }

  let {
    detail,
    labels,
    mailboxes,
    undoDelaySeconds,
    onBack,
    onUpdateThread,
    onDeleteThread,
    onSentReply,
    onLoadRemoteImages,
    onForward
  }: Props = $props();

  let expandedIds = $state<Record<string, boolean>>({});
  let remoteImagesLoaded = $state(false);
  let showSnoozeMenu = $state(false);
  let customSnooze = $state('');
  let showLabelMenu = $state(false);

  // AI Summary & Smart Draft state
  let summary = $state<ThreadSummary | null>(null);
  let summarizing = $state(false);
  let replyMode = $state<'none' | 'reply' | 'reply_all'>('none');
  let replyBody = $state('');
  let replySending = $state(false);
  let draftLoading = $state(false);
  let draftTone = $state('concise and friendly');
  let draftInstruction = $state('');
  let replyError = $state('');

  const threadMailbox = $derived(mailboxes.find((m) => m.id === detail.thread.mailbox_id));
  const canReply = $derived((threadMailbox?.access_role ?? 'send') !== 'read');

  $effect(() => {
    const msgs = detail.messages;
    const init: Record<string, boolean> = {};
    if (msgs.length > 0) {
      init[msgs[msgs.length - 1].id] = true;
    }
    expandedIds = init;
    summary = null;
    replyMode = 'none';
    replyBody = '';
    replyError = '';
    remoteImagesLoaded = false;
    showSnoozeMenu = false;
    showLabelMenu = false;
  });

  function toggleMessage(id: string) {
    expandedIds = { ...expandedIds, [id]: !expandedIds[id] };
  }

  function labelById(id: string): Label | undefined {
    return labels.find((l) => l.id === id);
  }

  async function runSummarize() {
    summarizing = true;
    try {
      summary = await apiFetch<ThreadSummary>(`/api/mail/threads/${detail.thread.id}/ai/summarize`, {
        method: 'POST'
      });
    } catch {
      summary = { summary: 'Could not generate summary right now.', action_items: [], provider: 'error' };
    } finally {
      summarizing = false;
    }
  }

  async function generateSmartDraft() {
    draftLoading = true;
    replyError = '';
    try {
      const res = await apiFetch<{ draft: string }>(`/api/mail/threads/${detail.thread.id}/ai/draft-reply`, {
        method: 'POST',
        body: JSON.stringify({ tone: draftTone, instruction: draftInstruction })
      });
      replyBody = res.draft;
    } catch (err) {
      replyError = err instanceof Error ? err.message : 'Could not draft reply';
    } finally {
      draftLoading = false;
    }
  }

  function replyRecipients(mode: 'reply' | 'reply_all') {
    const msgs = detail.messages;
    const last = msgs[msgs.length - 1];
    const mbAddr = detail.thread.mailbox_address?.toLowerCase() || '';
    if (!last) return { to: [], cc: [] };

    if (last.direction === 'inbound') {
      const to = [{ email: last.reply_to || last.from_address, name: last.from_name }];
      if (mode === 'reply_all') {
        const cc = [...(last.to || []), ...(last.cc || [])].filter(
          (a) => a.email.toLowerCase() !== mbAddr && a.email.toLowerCase() !== to[0].email.toLowerCase()
        );
        return { to, cc };
      }
      return { to, cc: [] };
    }
    return { to: last.to || [], cc: mode === 'reply_all' ? last.cc || [] : [] };
  }

  async function sendQuickReply(e: SubmitEvent) {
    e.preventDefault();
    if (!replyBody.trim() || replyMode === 'none') return;
    replySending = true;
    replyError = '';
    try {
      const { to, cc } = replyRecipients(replyMode);
      const last = detail.messages[detail.messages.length - 1];
      const subj = detail.thread.subject.toLowerCase().startsWith('re:')
        ? detail.thread.subject
        : `Re: ${detail.thread.subject}`;
      const res = await apiFetch<{ message: Message }>('/api/mail/messages', {
        method: 'POST',
        body: JSON.stringify({
          mailbox_id: detail.thread.mailbox_id || mailboxes[0]?.id,
          thread_id: detail.thread.id,
          in_reply_to: last?.rfc_message_id || '',
          to,
          cc,
          subject: subj,
          text_body: replyBody,
          undo_delay_seconds: undoDelaySeconds
        })
      });
      replyBody = '';
      replyMode = 'none';
      onSentReply(res.message);
    } catch (err) {
      replyError = err instanceof Error ? err.message : 'Failed to send reply';
    } finally {
      replySending = false;
    }
  }

  function snoozePreset(hoursFromNow: number) {
    const dt = new Date(Date.now() + hoursFromNow * 3600 * 1000);
    showSnoozeMenu = false;
    onUpdateThread({ snoozed_until: dt.toISOString() });
  }

  function applyCustomSnooze() {
    if (!customSnooze) return;
    const dt = new Date(customSnooze);
    if (!Number.isNaN(dt.getTime())) {
      showSnoozeMenu = false;
      onUpdateThread({ snoozed_until: dt.toISOString() });
    }
  }

  function statusBadgeClass(status: string): string {
    if (status === 'delivered') return 'ok';
    if (status === 'bounced' || status === 'failed') return 'danger';
    if (status === 'pending_undo' || status === 'scheduled' || status === 'deferred') return 'warn';
    return '';
  }

  function threadFolderActions(t: Thread) {
    return t.folder === 'trash';
  }
</script>

<div class="reader-pane">
  <div class="pane-toolbar" role="toolbar" aria-label="Conversation actions">
    <button type="button" class="icon-btn" aria-label="Back to list" onclick={onBack}>←</button>
    {#if detail.thread.folder !== 'archive'}
      <button type="button" class="btn btn-ghost" onclick={() => onUpdateThread({ folder: 'archive' })}>📥 Archive</button>
    {:else}
      <button type="button" class="btn btn-ghost" onclick={() => onUpdateThread({ folder: 'inbox', clear_snooze: true })}>Move to Inbox</button>
    {/if}
    <button type="button" class="btn btn-ghost" onclick={() => onUpdateThread({ folder: 'spam' })}>⚠ Spam</button>
    {#if threadFolderActions(detail.thread)}
      <button type="button" class="btn btn-danger" onclick={onDeleteThread}>Delete forever</button>
    {:else}
      <button type="button" class="btn btn-ghost" onclick={() => onUpdateThread({ folder: 'trash' })}>🗑 Trash</button>
    {/if}
    <button
      type="button"
      class="btn btn-ghost"
      onclick={() => onUpdateThread({ is_read: detail.thread.unread_count > 0 })}
    >
      {detail.thread.unread_count > 0 ? 'Mark read' : 'Mark unread'}
    </button>

    <div class="menu-anchor">
      <button type="button" class="btn btn-ghost" aria-expanded={showSnoozeMenu} onclick={() => { showSnoozeMenu = !showSnoozeMenu; showLabelMenu = false; }}>
        ⏰ Snooze
      </button>
      {#if showSnoozeMenu}
        <div class="dropdown-card" role="menu">
          <button type="button" class="drop-item" onclick={() => snoozePreset(3)}>Later today (+3h)</button>
          <button type="button" class="drop-item" onclick={() => snoozePreset(24)}>Tomorrow</button>
          <button type="button" class="drop-item" onclick={() => snoozePreset(24 * 7)}>Next week</button>
          {#if detail.thread.snoozed_until}
            <button type="button" class="drop-item" onclick={() => { showSnoozeMenu = false; onUpdateThread({ clear_snooze: true }); }}>Unsnooze to Inbox</button>
          {/if}
          <div class="drop-custom">
            <input type="datetime-local" class="input" aria-label="Custom snooze time" bind:value={customSnooze} />
            <button type="button" class="btn btn-primary" onclick={applyCustomSnooze}>Set</button>
          </div>
        </div>
      {/if}
    </div>

    <div class="menu-anchor">
      <button type="button" class="btn btn-ghost" aria-expanded={showLabelMenu} onclick={() => { showLabelMenu = !showLabelMenu; showSnoozeMenu = false; }}>
        🏷 Labels
      </button>
      {#if showLabelMenu}
        <div class="dropdown-card" role="menu">
          {#if labels.length === 0}
            <p class="drop-empty">Create a label in the sidebar first.</p>
          {:else}
            {#each labels as lbl (lbl.id)}
              {@const active = detail.thread.label_ids.includes(lbl.id)}
              <button
                type="button"
                class="drop-item"
                onclick={() =>
                  onUpdateThread(active ? { remove_label_id: lbl.id } : { add_label_id: lbl.id })
                }
              >
                <span class="dot" style={`background:${lbl.color}`}></span>
                <span>{lbl.name}</span>
                <span class="check-mark">{active ? '✓' : ''}</span>
              </button>
            {/each}
          {/if}
        </div>
      {/if}
    </div>

    <button type="button" class="btn btn-ghost ai-btn" disabled={summarizing} onclick={runSummarize}>
      ✨ {summarizing ? 'Summarizing…' : 'AI Summary'}
    </button>
  </div>

  <div class="reader-scroll">
    <header class="thread-title-bar">
      <h1>{detail.thread.subject}</h1>
      <div class="title-chips">
        <span class="pill">{detail.thread.mailbox_address}</span>
        {#if detail.thread.snoozed_until}
          <span class="pill warn">Snoozed until {formatShortDate(detail.thread.snoozed_until)}</span>
        {/if}
        {#each detail.thread.label_ids as lid (lid)}
          {@const lbl = labelById(lid)}
          {#if lbl}
            <span class="pill" style={`border:1px solid ${lbl.color}`}>
              <span class="dot" style={`background:${lbl.color}`}></span>
              {lbl.name}
            </span>
          {/if}
        {/each}
        <button
          type="button"
          class="icon-btn"
          aria-label={detail.thread.is_starred ? 'Remove star' : 'Star conversation'}
          aria-pressed={detail.thread.is_starred}
          onclick={() => onUpdateThread({ is_starred: !detail.thread.is_starred })}
        >
          <span class:starred={detail.thread.is_starred}>{detail.thread.is_starred ? '★' : '☆'}</span>
        </button>
      </div>
    </header>

    {#if summary}
      <section class="ai-summary-card" aria-label="AI thread summary">
        <div class="ai-summary-head">
          <strong>✨ AI Thread Summary</strong>
          <span class="pill">{summary.provider}</span>
          <button type="button" class="icon-btn ml-auto" aria-label="Dismiss summary" onclick={() => (summary = null)}>✕</button>
        </div>
        <p>{summary.summary}</p>
        {#if summary.action_items && summary.action_items.length > 0}
          <ul>
            {#each summary.action_items as item, idx (idx)}
              <li>{item}</li>
            {/each}
          </ul>
        {/if}
      </section>
    {/if}

    {#each detail.messages as msg (msg.id)}
      {@const isExpanded = Boolean(expandedIds[msg.id])}
      <article class="msg-card">
        <button type="button" class="msg-head" aria-expanded={isExpanded} onclick={() => toggleMessage(msg.id)}>
          <span class="avatar" style={`background:${avatarColor(msg.from_address)}`}>
            {initials(msg.from_name, msg.from_address)}
          </span>
          <div class="msg-meta">
            <div class="msg-from-line">
              <strong>{msg.from_name || msg.from_address}</strong>
              <span class="muted">&lt;{msg.from_address}&gt;</span>
              {#if msg.direction === 'outbound'}
                <span class={`pill ${statusBadgeClass(msg.delivery_status)}`}>{msg.delivery_status}</span>
              {/if}
              {#if msg.is_draft}
                <span class="pill warn">Draft</span>
              {/if}
            </div>
            {#if isExpanded}
              <div class="muted small">
                To: {formatAddresses(msg.to) || '(undisclosed)'}
                {#if msg.cc && msg.cc.length > 0} · Cc: {formatAddresses(msg.cc)}{/if}
              </div>
            {:else}
              <div class="muted small truncate">{msg.snippet}</div>
            {/if}
          </div>
          <time class="msg-time" datetime={msg.created_at}>{isExpanded ? formatFullDate(msg.created_at) : formatShortDate(msg.created_at)}</time>
        </button>

        {#if isExpanded}
          <div class="msg-body-wrap">
            {#if msg.delivery_error}
              <div class="delivery-err" role="alert">Delivery issue: {msg.delivery_error}</div>
            {/if}

            {#if msg.has_remote_images && !remoteImagesLoaded}
              <div class="remote-img-bar">
                <span>Remote images are blocked to protect your privacy.</span>
                <button
                  type="button"
                  class="btn"
                  onclick={async () => {
                    remoteImagesLoaded = true;
                    await onLoadRemoteImages();
                  }}
                >
                  Load images
                </button>
              </div>
            {/if}

            {#if msg.sanitized_html}
              <iframe
                title={`Email message from ${msg.from_name || msg.from_address}`}
                class="msg-iframe"
                sandbox="allow-popups allow-popups-to-escape-sandbox"
                srcdoc={buildSandboxedEmailDoc(msg.sanitized_html)}
              ></iframe>
            {:else}
              <pre class="msg-text">{msg.text_body || '(empty message)'}</pre>
            {/if}

            {#if msg.attachments && msg.attachments.length > 0}
              <div class="att-bar">
                {#each msg.attachments as att (att.id)}
                  {#if att.media_asset_id}
                    <a
                      class="att-chip"
                      href={`/api/media/${att.media_asset_id}`}
                      download={att.filename}
                      target="_blank"
                      rel="noopener noreferrer"
                    >
                      📎 {att.filename} <span class="muted">({formatBytes(att.byte_size)})</span>
                    </a>
                  {:else}
                    <span class="att-chip">📎 {att.filename} ({formatBytes(att.byte_size)})</span>
                  {/if}
                {/each}
              </div>
            {/if}

            <div class="msg-actions">
              {#if canReply}
                <button type="button" class="btn" onclick={() => (replyMode = 'reply')}>↩ Reply</button>
                <button type="button" class="btn" onclick={() => (replyMode = 'reply_all')}>↩↩ Reply all</button>
              {:else}
                <span class="pill">Read-only shared mailbox</span>
              {/if}
              <button type="button" class="btn" onclick={() => onForward(msg)}>↪ Forward</button>
            </div>
          </div>
        {/if}
      </article>
    {/each}

    {#if replyMode !== 'none'}
      <form class="reply-box card" onsubmit={sendQuickReply}>
        <div class="reply-header">
          <strong>{replyMode === 'reply_all' ? 'Reply all' : 'Reply'}</strong>
          <span class="muted small">To: {formatAddresses(replyRecipients(replyMode).to)}</span>
          <button type="button" class="icon-btn ml-auto" aria-label="Close reply" onclick={() => (replyMode = 'none')}>✕</button>
        </div>

        <div class="ai-draft-bar">
          <select aria-label="AI draft tone" bind:value={draftTone} class="tone-select">
            <option value="concise and friendly">Concise & friendly</option>
            <option value="professional and formal">Formal</option>
            <option value="short one-sentence acknowledgement">Short acknowledgement</option>
          </select>
          <input
            type="text"
            class="input"
            aria-label="Optional AI reply guidance"
            bind:value={draftInstruction}
            placeholder="Optional AI note (e.g. say Tuesday at 2pm works)…"
          />
          <button type="button" class="btn" disabled={draftLoading} onclick={generateSmartDraft}>
            ✨ {draftLoading ? 'Drafting…' : 'AI Draft'}
          </button>
        </div>

        <textarea
          class="reply-textarea"
          aria-label="Reply text"
          bind:value={replyBody}
          rows="6"
          placeholder="Write your reply…"
        ></textarea>

        {#if replyError}
          <p class="delivery-err" role="alert">{replyError}</p>
        {/if}

        <div class="reply-foot">
          <button type="submit" class="btn btn-primary" disabled={replySending || !replyBody.trim()}>
            {replySending ? 'Sending…' : 'Send reply'}
          </button>
          <button type="button" class="btn btn-ghost" onclick={() => (replyMode = 'none')}>Cancel</button>
        </div>
      </form>
    {/if}
  </div>
</div>

<style>
  .thread-title-bar {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 12px;
    margin-bottom: 16px;
    flex-wrap: wrap;
  }
  .thread-title-bar h1 {
    margin: 0;
    font-size: 1.3rem;
    font-weight: 600;
    color: var(--text-strong);
  }
  .title-chips {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
  }
  .starred {
    color: var(--star);
    font-size: 1.2rem;
  }
  .dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    display: inline-block;
  }
  .msg-meta {
    flex: 1;
    min-width: 0;
  }
  .msg-from-line {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
  }
  .muted { color: var(--text-muted); }
  .small { font-size: 0.82rem; }
  .truncate {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .msg-time {
    font-size: 0.78rem;
    color: var(--text-muted);
    white-space: nowrap;
  }
  .remote-img-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding: 8px 12px;
    margin-bottom: 10px;
    border-radius: var(--r-sm);
    background: var(--warn-bg);
    color: var(--warn);
    font-size: 0.84rem;
  }
  .delivery-err {
    padding: 8px 12px;
    border-radius: var(--r-sm);
    background: var(--danger-bg);
    color: var(--danger);
    font-size: 0.84rem;
    margin-bottom: 10px;
  }
  .att-bar {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    margin-top: 12px;
  }
  .att-chip {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 6px 12px;
    border-radius: var(--r-md);
    border: 1px solid var(--border-subtle);
    background: var(--surface-subtle);
    color: var(--text);
    font-size: 0.84rem;
  }
  .msg-actions {
    display: flex;
    gap: 8px;
    margin-top: 14px;
    flex-wrap: wrap;
  }
  .ai-summary-card {
    background: var(--accent-soft);
    border: 1px solid color-mix(in oklab, var(--accent) 30%, transparent);
    border-radius: var(--r-md);
    padding: 14px 16px;
    margin-bottom: 16px;
  }
  .ai-summary-head {
    display: flex;
    align-items: center;
    gap: 8px;
    margin-bottom: 6px;
  }
  .ai-summary-card p {
    margin: 0 0 8px;
    font-size: 0.92rem;
  }
  .ai-summary-card ul {
    margin: 0;
    padding-left: 20px;
    font-size: 0.88rem;
  }
  .menu-anchor {
    position: relative;
  }
  .dropdown-card {
    position: absolute;
    top: calc(100% + 4px);
    left: 0;
    z-index: 90;
    min-width: 220px;
    background: var(--surface);
    border: 1px solid var(--border-subtle);
    border-radius: var(--r-md);
    box-shadow: var(--shadow-md);
    padding: 6px;
    display: flex;
    flex-direction: column;
    gap: 2px;
  }
  .drop-item {
    display: flex;
    align-items: center;
    gap: 8px;
    width: 100%;
    padding: 8px 10px;
    border: none;
    border-radius: var(--r-sm);
    background: transparent;
    cursor: pointer;
    text-align: left;
    font-size: 0.88rem;
  }
  .drop-item:hover { background: var(--hover); }
  .check-mark { margin-left: auto; font-weight: 700; color: var(--accent); }
  .drop-custom {
    display: flex;
    gap: 6px;
    padding: 6px 4px 2px;
    border-top: 1px solid var(--border-subtle);
    margin-top: 4px;
  }
  .drop-empty {
    margin: 6px 8px;
    font-size: 0.84rem;
    color: var(--text-muted);
  }
  .reply-box {
    margin-top: 14px;
    display: flex;
    flex-direction: column;
    gap: 10px;
  }
  .reply-header {
    display: flex;
    align-items: center;
    gap: 10px;
  }
  .ai-draft-bar {
    display: flex;
    gap: 8px;
    flex-wrap: wrap;
    align-items: center;
  }
  .tone-select {
    min-height: 38px;
    padding: 6px 10px;
    border-radius: var(--r-md);
    border: 1px solid var(--border-subtle);
    background: var(--surface);
  }
  .reply-textarea {
    width: 100%;
    padding: 10px 12px;
    border-radius: var(--r-md);
    border: 1px solid var(--border-subtle);
    background: var(--surface);
    resize: vertical;
  }
  .reply-foot {
    display: flex;
    gap: 8px;
  }
  .ml-auto { margin-left: auto; }
  .ai-btn { margin-left: auto; color: var(--accent); font-weight: 600; }
</style>
