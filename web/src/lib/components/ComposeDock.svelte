<script lang="ts">
  import { apiFetch, formatBytes, parseRecipients } from '$lib/api';
  import type { Attachment, Contact, Mailbox, Message } from '$lib/types';

  interface Props {
    mailboxes: Mailbox[];
    contacts: Contact[];
    initialDraft?: {
      draftId?: string;
      mailboxId?: string;
      threadId?: string;
      inReplyTo?: string;
      to?: string;
      cc?: string;
      subject?: string;
      body?: string;
    };
    undoDelaySeconds: number;
    onClose: () => void;
    onSent: (msg: Message) => void;
    onSavedDraft: (msg: Message) => void;
  }

  let { mailboxes, contacts, initialDraft, undoDelaySeconds, onClose, onSent, onSavedDraft }: Props = $props();

  const sendableMailboxes = $derived(mailboxes.filter((m) => m.access_role !== 'read'));
  let mailboxId = $state(
    initialDraft?.mailboxId && mailboxes.find((m) => m.id === initialDraft.mailboxId)?.access_role !== 'read'
      ? initialDraft.mailboxId
      : (mailboxes.find((m) => !m.is_shared && m.is_default && m.access_role !== 'read') ||
          mailboxes.find((m) => m.access_role !== 'read'))?.id || ''
  );
  let draftId = $state(initialDraft?.draftId || '');
  let toRaw = $state(initialDraft?.to || '');
  let ccRaw = $state(initialDraft?.cc || '');
  let bccRaw = $state('');
  let showCcBcc = $state(Boolean(initialDraft?.cc));
  let subject = $state(initialDraft?.subject || '');
  let body = $state(
    initialDraft?.body ??
      ((mailboxes.find((m) => m.id === mailboxId)?.signature
        ? `\n\n-- \n${mailboxes.find((m) => m.id === mailboxId)?.signature}`
        : ''))
  );
  let attachments = $state<Attachment[]>([]);
  let showSchedule = $state(false);
  let scheduledAt = $state('');
  let minimized = $state(false);
  let sending = $state(false);
  let uploading = $state(false);
  let error = $state('');

  async function uploadFile(e: Event) {
    const input = e.currentTarget as HTMLInputElement;
    const files = input.files;
    if (!files || files.length === 0) return;
    uploading = true;
    error = '';
    try {
      for (const file of Array.from(files)) {
        const fd = new FormData();
        fd.append('file', file);
        const res = await fetch('/api/mail/attachments', {
          method: 'POST',
          credentials: 'same-origin',
          body: fd
        });
        if (!res.ok) throw new Error(`Upload failed (HTTP ${res.status})`);
        const att = (await res.json()) as Attachment;
        attachments = [...attachments, att];
      }
    } catch (err) {
      error = err instanceof Error ? err.message : 'Attachment upload failed';
    } finally {
      uploading = false;
      input.value = '';
    }
  }

  function removeAttachment(idx: number) {
    attachments = attachments.filter((_, i) => i !== idx);
  }

  async function submit(saveAsDraft: boolean) {
    error = '';
    const to = parseRecipients(toRaw);
    if (!saveAsDraft && to.length === 0) {
      error = 'Please enter at least one recipient email address.';
      return;
    }
    sending = true;
    try {
      let schedIso: string | undefined;
      if (!saveAsDraft && showSchedule && scheduledAt) {
        const dt = new Date(scheduledAt);
        if (!Number.isNaN(dt.getTime()) && dt.getTime() > Date.now() + 30000) {
          schedIso = dt.toISOString();
        }
      }
      const res = await apiFetch<{ message: Message }>('/api/mail/messages', {
        method: 'POST',
        body: JSON.stringify({
          draft_id: draftId || undefined,
          mailbox_id: mailboxId,
          thread_id: initialDraft?.threadId || undefined,
          in_reply_to: initialDraft?.inReplyTo || undefined,
          to,
          cc: parseRecipients(ccRaw),
          bcc: parseRecipients(bccRaw),
          subject: subject.trim(),
          text_body: body,
          attachments: attachments.map((a) => ({
            media_asset_id: a.media_asset_id,
            filename: a.filename,
            content_type: a.content_type,
            byte_size: a.byte_size
          })),
          save_as_draft: saveAsDraft,
          undo_delay_seconds: saveAsDraft || schedIso ? 0 : undoDelaySeconds,
          scheduled_at: schedIso
        })
      });
      draftId = res.message.id;
      if (saveAsDraft) {
        onSavedDraft(res.message);
      } else {
        onSent(res.message);
        onClose();
      }
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to send';
    } finally {
      sending = false;
    }
  }

  function onKeydown(e: KeyboardEvent) {
    if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
      e.preventDefault();
      submit(false);
    }
  }
</script>

<!-- Non-modal floating compose dock (Role: dialog with visible close button) -->
<section class="compose-dock" class:minimized aria-label="Compose email">
  <header class="compose-head">
    <span>{subject.trim() || 'New Message'}</span>
    <div class="compose-head-actions">
      <button type="button" class="icon-btn" aria-label={minimized ? 'Expand compose' : 'Minimize compose'} onclick={() => (minimized = !minimized)}>
        {minimized ? '▢' : '–'}
      </button>
      <button type="button" class="icon-btn" aria-label="Close compose" onclick={onClose}>✕</button>
    </div>
  </header>

  {#if !minimized}
    <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
    <form class="compose-form" onsubmit={(e) => { e.preventDefault(); submit(false); }} onkeydown={onKeydown}>
      <div class="field-row">
        <label for="compose-from">From</label>
        <select id="compose-from" bind:value={mailboxId}>
          {#each sendableMailboxes as mb (mb.id)}
            <option value={mb.id}>
              {mb.display_name ? `${mb.display_name} <${mb.address}>` : mb.address}{mb.is_shared ? ' (Shared)' : ''}
            </option>
          {/each}
        </select>
      </div>

      <div class="field-row">
        <label for="compose-to">To</label>
        <input
          id="compose-to"
          type="text"
          list="contact-suggestions"
          bind:value={toRaw}
          placeholder="recipient@example.com"
          autocomplete="email"
        />
        <button type="button" class="link-btn" onclick={() => (showCcBcc = !showCcBcc)}>
          {showCcBcc ? 'Hide Cc/Bcc' : 'Cc/Bcc'}
        </button>
      </div>

      <datalist id="contact-suggestions">
        {#each contacts as c (c.id)}
          <option value={c.display_name ? `${c.display_name} <${c.email}>` : c.email}></option>
        {/each}
      </datalist>

      {#if showCcBcc}
        <div class="field-row">
          <label for="compose-cc">Cc</label>
          <input id="compose-cc" type="text" list="contact-suggestions" bind:value={ccRaw} placeholder="cc@example.com" />
        </div>
        <div class="field-row">
          <label for="compose-bcc">Bcc</label>
          <input id="compose-bcc" type="text" list="contact-suggestions" bind:value={bccRaw} placeholder="bcc@example.com" />
        </div>
      {/if}

      <div class="field-row">
        <label for="compose-subject">Subject</label>
        <input id="compose-subject" type="text" bind:value={subject} placeholder="Subject" />
      </div>

      <textarea
        aria-label="Email body"
        class="compose-body"
        bind:value={body}
        placeholder="Write your message… (Ctrl/Cmd + Enter to send)"
      ></textarea>

      {#if attachments.length > 0}
        <div class="att-list">
          {#each attachments as att, idx (att.media_asset_id || att.filename + idx)}
            <span class="pill">
              📎 {att.filename} ({formatBytes(att.byte_size)})
              <button type="button" class="att-rm" aria-label={`Remove ${att.filename}`} onclick={() => removeAttachment(idx)}>✕</button>
            </span>
          {/each}
        </div>
      {/if}

      {#if showSchedule}
        <div class="sched-row">
          <label for="compose-sched">Schedule send:</label>
          <input id="compose-sched" class="input" type="datetime-local" bind:value={scheduledAt} />
        </div>
      {/if}

      {#if error}
        <p class="compose-err" role="alert">{error}</p>
      {/if}

      <footer class="compose-foot">
        <button type="submit" class="btn btn-primary" disabled={sending || uploading}>
          {sending ? 'Sending…' : showSchedule && scheduledAt ? 'Schedule Send' : 'Send'}
        </button>
        <button type="button" class="btn btn-ghost" onclick={() => (showSchedule = !showSchedule)} aria-pressed={showSchedule}>
          🕒 Schedule
        </button>
        <label class="btn btn-ghost file-trigger">
          📎 {uploading ? 'Uploading…' : 'Attach'}
          <input type="file" multiple class="visually-hidden" onchange={uploadFile} />
        </label>
        <button type="button" class="btn btn-ghost" disabled={sending} onclick={() => submit(true)}>
          Save draft
        </button>
        <button type="button" class="icon-btn ml-auto" aria-label="Discard draft" onclick={onClose}>🗑</button>
      </footer>
    </form>
  {/if}
</section>

<style>
  .compose-head-actions {
    display: flex;
    align-items: center;
    gap: 2px;
  }
  .compose-form {
    display: flex;
    flex-direction: column;
    flex: 1;
    min-height: 0;
  }
  .field-row {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 6px 14px;
    border-bottom: 1px solid var(--border-subtle);
  }
  .field-row label {
    font-size: 0.82rem;
    color: var(--text-muted);
    min-width: 50px;
  }
  .field-row input,
  .field-row select {
    flex: 1;
    border: none;
    background: transparent;
    outline: none;
    font-size: 0.9rem;
    min-width: 0;
  }
  .link-btn {
    border: none;
    background: transparent;
    color: var(--text-muted);
    font-size: 0.8rem;
    cursor: pointer;
  }
  .link-btn:hover { color: var(--accent); }
  .compose-body {
    flex: 1;
    min-height: 220px;
    max-height: 44dvh;
    padding: 12px 14px;
    border: none;
    resize: vertical;
    background: transparent;
    outline: none;
    font-size: 0.94rem;
    line-height: 1.55;
  }
  .att-list {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
    padding: 6px 14px;
    border-top: 1px solid var(--border-subtle);
  }
  .att-rm {
    border: none;
    background: transparent;
    cursor: pointer;
    padding: 0 2px;
  }
  .sched-row {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 8px 14px;
    border-top: 1px solid var(--border-subtle);
    font-size: 0.85rem;
  }
  .compose-err {
    margin: 0;
    padding: 6px 14px;
    color: var(--danger);
    font-size: 0.84rem;
    background: var(--danger-bg);
  }
  .compose-foot {
    display: flex;
    align-items: center;
    gap: 6px;
    padding: 10px 14px;
    border-top: 1px solid var(--border-subtle);
    flex-wrap: wrap;
  }
  .file-trigger {
    cursor: pointer;
  }
  .ml-auto {
    margin-left: auto;
  }
</style>
