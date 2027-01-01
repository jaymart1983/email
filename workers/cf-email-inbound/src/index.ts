import PostalMime, { type Address as PostalAddress } from 'postal-mime';

export interface Env {
  EMAIL_WEBHOOK_URL: string;
  CLOUDFLARE_EMAIL_WEBHOOK_SECRET: string;
}

interface InboundAttachment {
  filename: string;
  content_type: string;
  content_base64: string;
  content_id?: string;
  disposition?: string;
}

interface InboundWebhookPayload {
  envelope_from: string;
  envelope_to: string;
  from_address: string;
  from_name: string;
  to_addresses: string[];
  cc_addresses: string[];
  reply_to: string;
  subject: string;
  message_id: string;
  in_reply_to: string;
  references: string[];
  text_body: string;
  html_body: string;
  attachments: InboundAttachment[];
}

// Keep raw binary attachment total <= 15 MB so base64 JSON stays well within Worker memory & webhook limits.
const MAX_ATTACHMENTS_BYTES = 15 * 1024 * 1024;

function flattenAddresses(list?: PostalAddress[]): string[] {
  if (!list || list.length === 0) return [];
  const out: string[] = [];
  for (const item of list) {
    if (item.group && item.group.length > 0) {
      for (const member of item.group) {
        if (member.address) out.push(member.address.trim().toLowerCase());
      }
    } else if (item.address) {
      out.push(item.address.trim().toLowerCase());
    }
  }
  return out;
}

function toUint8Array(content: ArrayBuffer | Uint8Array | string): Uint8Array {
  if (content instanceof Uint8Array) return content;
  if (content instanceof ArrayBuffer) return new Uint8Array(content);
  return new TextEncoder().encode(content);
}

function bytesToBase64(bytes: Uint8Array): string {
  const CHUNK_SIZE = 0x8000;
  let binary = '';
  for (let i = 0; i < bytes.length; i += CHUNK_SIZE) {
    const slice = bytes.subarray(i, i + CHUNK_SIZE);
    binary += String.fromCharCode(...slice);
  }
  return btoa(binary);
}

async function computeHmacHex(secret: string, message: string): Promise<string> {
  const enc = new TextEncoder();
  const key = await crypto.subtle.importKey(
    'raw',
    enc.encode(secret),
    { name: 'HMAC', hash: 'SHA-256' },
    false,
    ['sign']
  );
  const sig = await crypto.subtle.sign('HMAC', key, enc.encode(message));
  return Array.from(new Uint8Array(sig))
    .map((b) => b.toString(16).padStart(2, '0'))
    .join('');
}

function parseReferences(raw?: string | null): string[] {
  if (!raw) return [];
  return raw
    .trim()
    .split(/\s+/)
    .map((s) => s.trim())
    .filter(Boolean);
}

export default {
  async email(message: ForwardableEmailMessage, env: Env, _ctx: ExecutionContext): Promise<void> {
    const webhookUrl = (env.EMAIL_WEBHOOK_URL || '').trim();
    const secret = (env.CLOUDFLARE_EMAIL_WEBHOOK_SECRET || '').trim();
    if (!webhookUrl || !secret) {
      throw new Error('cf-email-inbound misconfigured: EMAIL_WEBHOOK_URL and CLOUDFLARE_EMAIL_WEBHOOK_SECRET are required');
    }

    const rawBuf = await new Response(message.raw).arrayBuffer();
    const parsed = await PostalMime.parse(rawBuf);

    const attachments: InboundAttachment[] = [];
    let totalAttBytes = 0;
    for (const att of parsed.attachments || []) {
      const bytes = toUint8Array(att.content);
      if (bytes.byteLength === 0) continue;
      if (totalAttBytes + bytes.byteLength > MAX_ATTACHMENTS_BYTES) {
        console.warn(`Skipping attachment "${att.filename || 'attachment'}" (${bytes.byteLength} B): exceeds 15 MB budget`);
        continue;
      }
      totalAttBytes += bytes.byteLength;
      attachments.push({
        filename: att.filename || 'attachment',
        content_type: att.mimeType || 'application/octet-stream',
        content_base64: bytesToBase64(bytes),
        content_id: att.contentId || undefined,
        disposition: att.disposition || 'attachment'
      });
    }

    const replyToList = flattenAddresses(parsed.replyTo);
    const payload: InboundWebhookPayload = {
      envelope_from: (message.from || '').trim().toLowerCase(),
      envelope_to: (message.to || '').trim().toLowerCase(),
      from_address: (parsed.from?.address || message.from || '').trim().toLowerCase(),
      from_name: (parsed.from?.name || '').trim(),
      to_addresses: flattenAddresses(parsed.to),
      cc_addresses: flattenAddresses(parsed.cc),
      reply_to: replyToList[0] || '',
      subject: parsed.subject || message.headers.get('subject') || '',
      message_id: (parsed.messageId || message.headers.get('message-id') || '').trim(),
      in_reply_to: (parsed.inReplyTo || message.headers.get('in-reply-to') || '').trim(),
      references: parseReferences(parsed.references || message.headers.get('references')),
      text_body: parsed.text || '',
      html_body: parsed.html || '',
      attachments
    };

    const body = JSON.stringify(payload);
    const timestamp = String(Math.floor(Date.now() / 1000));
    const signature = await computeHmacHex(secret, `${timestamp}.${body}`);

    const res = await fetch(webhookUrl, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'X-CF-Email-Timestamp': timestamp,
        'X-CF-Email-Signature': signature
      },
      body
    });

    if (!res.ok) {
      const errSnippet = (await res.text().catch(() => '')).slice(0, 300);
      console.error(`Inbound webhook failed (HTTP ${res.status}): ${errSnippet}`);
      // Throwing signals a temporary delivery error so Cloudflare Email Routing retries cleanly.
      throw new Error(`Inbound email webhook returned HTTP ${res.status}`);
    }
  }
};
