export interface User {
  id: string;
  email: string;
  display_name: string;
  avatar_url: string;
  role: 'admin' | 'member';
}

export interface Address {
  email: string;
  name?: string;
}

export interface Mailbox {
  id: string;
  address: string;
  display_name: string;
  owner_user_id?: string;
  is_shared: boolean;
  is_catch_all: boolean;
  is_default: boolean;
  signature: string;
  telnyx_inbox_id?: string;
  unread_count?: number;
}

export interface Label {
  id: string;
  owner_user_id: string;
  name: string;
  color: string;
  thread_count?: number;
  unread_count?: number;
}

export interface Attachment {
  id: string;
  message_id?: string;
  media_asset_id?: string;
  filename: string;
  content_type: string;
  byte_size: number;
  disposition?: string;
}

export interface Thread {
  id: string;
  mailbox_id: string;
  mailbox_address?: string;
  subject: string;
  snippet: string;
  participants: Address[];
  message_count: number;
  unread_count: number;
  is_starred: boolean;
  is_important: boolean;
  has_attachments: boolean;
  folder: 'inbox' | 'sent' | 'drafts' | 'archive' | 'spam' | 'trash';
  snoozed_until?: string | null;
  label_ids: string[];
  last_message_at: string;
}

export interface Message {
  id: string;
  thread_id: string;
  mailbox_id: string;
  direction: 'inbound' | 'outbound';
  rfc_message_id?: string;
  in_reply_to?: string;
  telnyx_message_id?: string;
  from_address: string;
  from_name?: string;
  to: Address[];
  cc?: Address[];
  bcc?: Address[];
  reply_to?: string;
  subject: string;
  text_body: string;
  sanitized_html?: string;
  has_remote_images?: boolean;
  snippet: string;
  is_read: boolean;
  is_starred: boolean;
  is_draft: boolean;
  delivery_status: string;
  delivery_error?: string;
  scheduled_at?: string | null;
  undo_until?: string | null;
  sent_at?: string | null;
  received_at?: string | null;
  attachments?: Attachment[];
  created_at: string;
}

export interface ThreadDetail {
  thread: Thread;
  messages: Message[];
}

export interface FolderCounts {
  inbox: number;
  inbox_unread: number;
  starred: number;
  snoozed: number;
  sent: number;
  drafts: number;
  all: number;
  spam: number;
  trash: number;
  label_unreads: Record<string, number>;
  mailbox_unread: Record<string, number>;
}

export interface FilterRule {
  id: string;
  name: string;
  match_from: string;
  match_to: string;
  match_subject: string;
  match_text: string;
  action_label_id?: string;
  action_archive: boolean;
  action_star: boolean;
  action_mark_read: boolean;
  action_folder?: string;
  enabled: boolean;
}

export interface Contact {
  id: string;
  email: string;
  display_name: string;
  contact_count: number;
}

export interface BootstrapResponse {
  user: User;
  email_domain: string;
  transport: string;
  ai_enabled: boolean;
  mailboxes: Mailbox[];
  labels: Label[];
  counts: FolderCounts;
  rules: FilterRule[];
}

export interface ThreadSummary {
  summary: string;
  action_items: string[];
  provider: string;
}
