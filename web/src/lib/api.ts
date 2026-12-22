import type { Address } from './types';

export async function apiFetch<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  if (init.body && !(init.body instanceof FormData) && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }
  const res = await fetch(path, {
    credentials: 'same-origin',
    ...init,
    headers
  });
  if (!res.ok) {
    let msg = `HTTP ${res.status}`;
    try {
      const data = await res.json();
      if (data?.error) msg = data.error;
    } catch {
      // ignore non-json error body
    }
    throw new Error(msg);
  }
  return (await res.json()) as T;
}

export function parseRecipients(raw: string): Address[] {
  return raw
    .split(/[,;]+/)
    .map((s) => s.trim())
    .filter(Boolean)
    .map((entry) => {
      const m = entry.match(/^(.*)<([^>]+)>$/);
      if (m) {
        return { name: m[1].trim().replace(/^"|"$/g, ''), email: m[2].trim().toLowerCase() };
      }
      return { email: entry.toLowerCase() };
    });
}

export function formatAddresses(list: Address[] | undefined): string {
  if (!list || list.length === 0) return '';
  return list.map((a) => (a.name ? `${a.name} <${a.email}>` : a.email)).join(', ');
}

export function formatShortDate(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const now = new Date();
  if (d.toDateString() === now.toDateString()) {
    return new Intl.DateTimeFormat(undefined, { hour: 'numeric', minute: '2-digit' }).format(d);
  }
  if (d.getFullYear() === now.getFullYear()) {
    return new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric' }).format(d);
  }
  return new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric', year: '2-digit' }).format(d);
}

export function formatFullDate(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  return new Intl.DateTimeFormat(undefined, {
    weekday: 'short',
    month: 'short',
    day: 'numeric',
    year: 'numeric',
    hour: 'numeric',
    minute: '2-digit'
  }).format(d);
}

export function formatBytes(n: number): string {
  if (!n || n <= 0) return '0 B';
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / (1024 * 1024)).toFixed(1)} MB`;
}

const AVATAR_PALETTE = ['#1d4ed8', '#0f766e', '#6d28d9', '#047857', '#b45309', '#be123c', '#0369a1', '#4338ca'];

export function avatarColor(seed: string): string {
  let h = 0;
  for (let i = 0; i < seed.length; i++) {
    h = (h * 31 + seed.charCodeAt(i)) >>> 0;
  }
  return AVATAR_PALETTE[h % AVATAR_PALETTE.length];
}

export function initials(name?: string, email?: string): string {
  const src = (name || email || '?').trim();
  const parts = src.split(/\s+/).filter(Boolean);
  if (parts.length >= 2) return (parts[0][0] + parts[1][0]).toUpperCase();
  return src.slice(0, 2).toUpperCase();
}

/**
 * Wraps server-sanitized HTML inside a standalone document for sandboxed <iframe srcdoc>.
 * Uses zero {@html} or innerHTML in the host Svelte DOM.
 */
export function buildSandboxedEmailDoc(sanitizedFragment: string): string {
  return `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<style>
  html, body {
    margin: 0;
    padding: 16px;
    font-family: system-ui, -apple-system, 'Segoe UI', Roboto, Helvetica, Arial, sans-serif;
    font-size: 14px;
    line-height: 1.55;
    color: #111827;
    background: #ffffff;
    word-break: break-word;
  }
  img { max-width: 100%; height: auto; }
  a { color: #1d4ed8; }
  blockquote {
    margin: 10px 0;
    padding-left: 12px;
    border-left: 3px solid #cbd5e1;
    color: #475569;
  }
  pre { overflow-x: auto; background: #f8fafc; padding: 10px; border-radius: 6px; }
</style>
</head>
<body>${sanitizedFragment}</body>
</html>`;
}

/**
 * Single-connection SSE + BroadcastChannel subscriber so multiple tabs share live mail events.
 */
export function connectMailEvents(onEvent: (evt: { type: string; data?: Record<string, unknown> }) => void): () => void {
  if (typeof window === 'undefined') return () => {};
  const channelName = 'mwap-email-events';
  const bc = typeof BroadcastChannel !== 'undefined' ? new BroadcastChannel(channelName) : null;
  let es: EventSource | null = null;
  let closed = false;

  const handleBroadcast = (msg: MessageEvent) => {
    if (msg.data && typeof msg.data.type === 'string') {
      onEvent(msg.data);
    }
  };
  bc?.addEventListener('message', handleBroadcast);

  const openStream = () => {
    if (closed) return;
    es = new EventSource('/api/events/stream', { withCredentials: true });
    es.addEventListener('message', (ev) => {
      try {
        const parsed = JSON.parse((ev as MessageEvent).data);
        onEvent(parsed);
        bc?.postMessage(parsed);
      } catch {
        // ignore malformed event
      }
    });
    es.onerror = () => {
      es?.close();
      es = null;
      if (!closed) {
        setTimeout(openStream, 5000);
      }
    };
  };
  openStream();

  return () => {
    closed = true;
    es?.close();
    bc?.removeEventListener('message', handleBroadcast);
    bc?.close();
  };
}

export async function registerPWA(): Promise<ServiceWorkerRegistration | null> {
  if (typeof navigator === 'undefined' || !('serviceWorker' in navigator)) return null;
  try {
    return await navigator.serviceWorker.register('/sw.js', { scope: '/' });
  } catch {
    return null;
  }
}

export async function enableWebPush(vapidPublicKey: string): Promise<boolean> {
  if (!vapidPublicKey) throw new Error('VAPID push keys are not configured on the server yet.');
  const reg = await registerPWA();
  if (!reg || !('PushManager' in window)) throw new Error('Push notifications are not supported in this browser.');
  const perm = await Notification.requestPermission();
  if (perm !== 'granted') return false;
  const sub = await reg.pushManager.subscribe({
    userVisibleOnly: true,
    applicationServerKey: urlBase64ToUint8Array(vapidPublicKey)
  });
  await apiFetch('/api/push/subscribe', {
    method: 'POST',
    body: JSON.stringify(sub.toJSON())
  });
  return true;
}

function urlBase64ToUint8Array(base64String: string): Uint8Array<ArrayBuffer> {
  const padding = '='.repeat((4 - (base64String.length % 4)) % 4);
  const base64 = (base64String + padding).replace(/-/g, '+').replace(/_/g, '/');
  const raw = atob(base64);
  const buf = new ArrayBuffer(raw.length);
  const arr = new Uint8Array(buf);
  for (let i = 0; i < raw.length; i++) {
    arr[i] = raw.charCodeAt(i);
  }
  return arr;
}
