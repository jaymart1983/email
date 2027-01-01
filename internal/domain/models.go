package domain

import "time"

// Address represents a parsed email address and optional display name.
type Address struct {
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
}

// SharedAccessMode constants control who can access a shared mailbox.
const (
	SharedAccessAllUsers      = "all_users"
	SharedAccessSelectedUsers = "selected_users"
)

// MailboxRole constants define per-user permissions on a mailbox.
const (
	MailboxRoleOwner  = "owner"
	MailboxRoleManage = "manage"
	MailboxRoleSend   = "send"
	MailboxRoleRead   = "read"
)

// MailboxMember represents an explicit user permission grant on a shared mailbox.
type MailboxMember struct {
	MailboxID   string    `json:"mailbox_id,omitempty"`
	UserID      string    `json:"user_id"`
	Email       string    `json:"email,omitempty"`
	DisplayName string    `json:"display_name,omitempty"`
	Role        string    `json:"role"` // read | send | manage
	CreatedAt   time.Time `json:"created_at,omitempty"`
}

// DirectoryUser is a lightweight user entry from auth.users for admin assignment pickers.
type DirectoryUser struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	Active      bool   `json:"active"`
}

// CatchAllSettings controls how inbound mail for unmatched domain addresses is routed.
type CatchAllSettings struct {
	Enabled          bool      `json:"enabled"`
	MailboxID        string    `json:"mailbox_id,omitempty"`
	Address          string    `json:"address"`
	EffectiveAddress string    `json:"effective_address"`
	UpdatedAt        time.Time `json:"updated_at,omitempty"`
}

// Mailbox represents a personal or shared household email address.
type Mailbox struct {
	ID               string          `json:"id"`
	Address          string          `json:"address"`
	DisplayName      string          `json:"display_name"`
	OwnerUserID      string          `json:"owner_user_id,omitempty"`
	OwnerEmail       string          `json:"owner_email,omitempty"`
	OwnerName        string          `json:"owner_name,omitempty"`
	AssignedEmail    string          `json:"assigned_email,omitempty"`
	IsShared         bool            `json:"is_shared"`
	SharedAccessMode string          `json:"shared_access_mode"` // all_users | selected_users
	IsCatchAll       bool            `json:"is_catch_all"`
	IsDefault        bool            `json:"is_default"`
	Signature        string          `json:"signature"`
	TelnyxInboxID    string          `json:"telnyx_inbox_id,omitempty"`
	AccessRole       string          `json:"access_role,omitempty"` // owner | manage | send | read
	Members          []MailboxMember `json:"members,omitempty"`
	UnreadCount      int             `json:"unread_count,omitempty"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
}

// Label is a custom user-defined label attached to threads.
type Label struct {
	ID          string    `json:"id"`
	OwnerUserID string    `json:"owner_user_id"`
	Name        string    `json:"name"`
	Color       string    `json:"color"`
	ThreadCount int       `json:"thread_count,omitempty"`
	UnreadCount int       `json:"unread_count,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// Thread summarizes an email conversation.
type Thread struct {
	ID                string     `json:"id"`
	MailboxID         string     `json:"mailbox_id"`
	MailboxAddress    string     `json:"mailbox_address,omitempty"`
	Subject           string     `json:"subject"`
	NormalizedSubject string     `json:"-"`
	Snippet           string     `json:"snippet"`
	Participants      []Address  `json:"participants"`
	MessageCount      int        `json:"message_count"`
	UnreadCount       int        `json:"unread_count"`
	IsStarred         bool       `json:"is_starred"`
	IsImportant       bool       `json:"is_important"`
	HasAttachments    bool       `json:"has_attachments"`
	Folder            string     `json:"folder"` // inbox | sent | drafts | archive | spam | trash
	SnoozedUntil      *time.Time `json:"snoozed_until,omitempty"`
	LabelIDs          []string   `json:"label_ids"`
	LastMessageAt     time.Time  `json:"last_message_at"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

// Attachment represents a file attached to a message.
type Attachment struct {
	ID           string    `json:"id"`
	MessageID    string    `json:"message_id"`
	MediaAssetID string    `json:"media_asset_id,omitempty"`
	Filename     string    `json:"filename"`
	ContentType  string    `json:"content_type"`
	ByteSize     int64     `json:"byte_size"`
	ContentID    string    `json:"content_id,omitempty"`
	Disposition  string    `json:"disposition"`
	ExternalURL  string    `json:"-"`
	CreatedAt    time.Time `json:"created_at"`
}

// Message represents a single inbound, outbound, or draft email in a thread.
type Message struct {
	ID              string       `json:"id"`
	ThreadID        string       `json:"thread_id"`
	MailboxID       string       `json:"mailbox_id"`
	Direction       string       `json:"direction"` // inbound | outbound
	RFCMessageID    string       `json:"rfc_message_id,omitempty"`
	InReplyTo       string       `json:"in_reply_to,omitempty"`
	ReferencesIDs   []string     `json:"references_ids,omitempty"`
	TelnyxMessageID string       `json:"telnyx_message_id,omitempty"`
	FromAddress     string       `json:"from_address"`
	FromName        string       `json:"from_name,omitempty"`
	To              []Address    `json:"to"`
	Cc              []Address    `json:"cc,omitempty"`
	Bcc             []Address    `json:"bcc,omitempty"`
	ReplyTo         string       `json:"reply_to,omitempty"`
	Subject         string       `json:"subject"`
	TextBody        string       `json:"text_body"`
	HTMLBody        string       `json:"-"`
	SanitizedHTML   string       `json:"sanitized_html,omitempty"`
	HasRemoteImages bool         `json:"has_remote_images,omitempty"`
	Snippet         string       `json:"snippet"`
	IsRead          bool         `json:"is_read"`
	IsStarred       bool         `json:"is_starred"`
	IsDraft         bool         `json:"is_draft"`
	DeliveryStatus  string       `json:"delivery_status"`
	DeliveryError   string       `json:"delivery_error,omitempty"`
	ScheduledAt     *time.Time   `json:"scheduled_at,omitempty"`
	UndoUntil       *time.Time   `json:"undo_until,omitempty"`
	SentAt          *time.Time   `json:"sent_at,omitempty"`
	ReceivedAt      *time.Time   `json:"received_at,omitempty"`
	Attachments     []Attachment `json:"attachments,omitempty"`
	CreatedAt       time.Time    `json:"created_at"`
	UpdatedAt       time.Time    `json:"updated_at"`
}

// ThreadDetail contains a thread with all its ordered messages.
type ThreadDetail struct {
	Thread   *Thread    `json:"thread"`
	Messages []*Message `json:"messages"`
}

// FilterRule defines an automatic inbound email triage rule.
type FilterRule struct {
	ID             string    `json:"id"`
	OwnerUserID    string    `json:"owner_user_id"`
	Name           string    `json:"name"`
	MatchFrom      string    `json:"match_from"`
	MatchTo        string    `json:"match_to"`
	MatchSubject   string    `json:"match_subject"`
	MatchText      string    `json:"match_text"`
	ActionLabelID  string    `json:"action_label_id,omitempty"`
	ActionArchive  bool      `json:"action_archive"`
	ActionStar     bool      `json:"action_star"`
	ActionMarkRead bool      `json:"action_mark_read"`
	ActionFolder   string    `json:"action_folder,omitempty"`
	Enabled        bool      `json:"enabled"`
	CreatedAt      time.Time `json:"created_at"`
}

// Contact stores a recently used or saved email contact for autocomplete.
type Contact struct {
	ID              string    `json:"id"`
	OwnerUserID     string    `json:"owner_user_id"`
	Email           string    `json:"email"`
	DisplayName     string    `json:"display_name"`
	ContactCount    int       `json:"contact_count"`
	LastContactedAt time.Time `json:"last_contacted_at"`
}

// FolderCounts holds per-folder counts for sidebar badges.
type FolderCounts struct {
	Inbox         int            `json:"inbox"`
	InboxUnread   int            `json:"inbox_unread"`
	Starred       int            `json:"starred"`
	Snoozed       int            `json:"snoozed"`
	Sent          int            `json:"sent"`
	Drafts        int            `json:"drafts"`
	All           int            `json:"all"`
	Spam          int            `json:"spam"`
	Trash         int            `json:"trash"`
	LabelUnreads  map[string]int `json:"label_unreads"`
	MailboxUnread map[string]int `json:"mailbox_unread"`
}

// ThreadListFilter defines filters for listing/searching threads.
type ThreadListFilter struct {
	UserID         string
	MailboxID      string // optional: filter to one mailbox
	Folder         string // inbox | starred | snoozed | sent | drafts | all | archive | spam | trash
	LabelID        string
	Query          string
	UnreadOnly     bool
	HasAttachments bool
	Limit          int
	Offset         int
}

// ComposeAttachmentInput links an already-uploaded media asset to a draft/outbound message.
type ComposeAttachmentInput struct {
	MediaAssetID string `json:"media_asset_id"`
	Filename     string `json:"filename"`
	ContentType  string `json:"content_type"`
	ByteSize     int64  `json:"byte_size"`
}

// ComposeRequest creates or sends an email or saves a draft.
type ComposeRequest struct {
	DraftID         string                   `json:"draft_id,omitempty"`
	MailboxID       string                   `json:"mailbox_id,omitempty"`
	ThreadID        string                   `json:"thread_id,omitempty"`
	InReplyTo       string                   `json:"in_reply_to,omitempty"`
	To              []Address                `json:"to"`
	Cc              []Address                `json:"cc,omitempty"`
	Bcc             []Address                `json:"bcc,omitempty"`
	ReplyTo         string                   `json:"reply_to,omitempty"`
	Subject         string                   `json:"subject"`
	TextBody        string                   `json:"text_body"`
	HTMLBody        string                   `json:"html_body,omitempty"`
	Attachments     []ComposeAttachmentInput `json:"attachments,omitempty"`
	SaveAsDraft     bool                     `json:"save_as_draft,omitempty"`
	UndoDelaySecond int                      `json:"undo_delay_seconds,omitempty"`
	ScheduledAt     *time.Time               `json:"scheduled_at,omitempty"`
}

// UpdateThreadRequest mutates thread state (folder, star, read, snooze, labels).
type UpdateThreadRequest struct {
	Folder        *string    `json:"folder,omitempty"`
	IsStarred     *bool      `json:"is_starred,omitempty"`
	IsImportant   *bool      `json:"is_important,omitempty"`
	IsRead        *bool      `json:"is_read,omitempty"`
	SnoozedUntil  *time.Time `json:"snoozed_until,omitempty"`
	ClearSnooze   bool       `json:"clear_snooze,omitempty"`
	AddLabelID    string     `json:"add_label_id,omitempty"`
	RemoveLabelID string     `json:"remove_label_id,omitempty"`
}

// BulkThreadRequest applies a batch action to multiple threads.
type BulkThreadRequest struct {
	ThreadIDs []string `json:"thread_ids"`
	Action    string   `json:"action"` // archive | inbox | trash | spam | delete | read | unread | star | unstar | label | unlabel
	LabelID   string   `json:"label_id,omitempty"`
}
