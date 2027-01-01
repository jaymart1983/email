package domain

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
	"github.com/jaymart1983/homelab-ops/platform/pkg/mcp"
)

// RegisterMCPTools registers Gmail-grade read/write/AI tools on the Streamable HTTP MCP server (/mcp).
func (s *Service) RegisterMCPTools(mcpSrv *mcp.Server, authStore auth.Store) {
	resolveUser := func(ctx context.Context, p *mcp.Principal) (*auth.User, error) {
		if authStore != nil {
			if u, err := authStore.GetUserByID(ctx, p.UserID); err == nil {
				return u, nil
			}
		}
		return &auth.User{ID: p.UserID, Email: p.UserID + "@" + s.emailDomain, Role: "member", Active: true}, nil
	}

	mcpSrv.RegisterTool(mcp.ToolDefinition{
		Name:          "email_list_mailboxes",
		Description:   "List personal and shared mailboxes accessible to the authenticated user.",
		RequiredScope: mcp.ScopeRead,
		Handler: func(ctx context.Context, p *mcp.Principal, _ json.RawMessage) (any, error) {
			u, err := resolveUser(ctx, p)
			if err != nil {
				return nil, err
			}
			list, needsOnboarding, suggestedAlias, err := s.SyncUserMailboxes(ctx, u)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"email_domain":     s.emailDomain,
				"needs_onboarding": needsOnboarding,
				"suggested_alias":  suggestedAlias,
				"mailboxes":        nonNilSlice(list),
			}, nil
		},
	})

	mcpSrv.RegisterTool(mcp.ToolDefinition{
		Name:          "email_list_threads",
		Description:   "List email threads by folder (inbox, starred, snoozed, sent, drafts, archive, spam, trash, all), mailbox, or unread filter.",
		RequiredScope: mcp.ScopeRead,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"folder":      map[string]any{"type": "string", "description": "Folder name (default: inbox)"},
				"mailbox_id":  map[string]any{"type": "string", "description": "Optional mailbox UUID"},
				"unread_only": map[string]any{"type": "boolean"},
				"limit":       map[string]any{"type": "integer", "default": 25},
			},
		},
		Handler: func(ctx context.Context, p *mcp.Principal, args json.RawMessage) (any, error) {
			var in struct {
				Folder     string `json:"folder"`
				MailboxID  string `json:"mailbox_id"`
				UnreadOnly bool   `json:"unread_only"`
				Limit      int    `json:"limit"`
			}
			_ = json.Unmarshal(args, &in)
			if in.Limit <= 0 {
				in.Limit = 25
			}
			u, _ := resolveUser(ctx, p)
			_, _, _, _ = s.SyncUserMailboxes(ctx, u)
			threads, err := s.store.ListThreads(ctx, ThreadListFilter{
				UserID:     u.ID,
				MailboxID:  in.MailboxID,
				Folder:     in.Folder,
				UnreadOnly: in.UnreadOnly,
				Limit:      in.Limit,
			})
			if err != nil {
				return nil, err
			}
			counts, _ := s.store.GetFolderCounts(ctx, u.ID, in.MailboxID)
			return map[string]any{"threads": nonNilSlice(threads), "counts": counts}, nil
		},
	})

	mcpSrv.RegisterTool(mcp.ToolDefinition{
		Name:          "email_search",
		Description:   "Search email threads using Gmail-style queries (from:, to:, subject:, is:unread, is:starred, has:attachment, label:, and free text).",
		RequiredScope: mcp.ScopeRead,
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"query"},
			"properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "Search query string"},
				"limit": map[string]any{"type": "integer", "default": 25},
			},
		},
		Handler: func(ctx context.Context, p *mcp.Principal, args json.RawMessage) (any, error) {
			var in struct {
				Query string `json:"query"`
				Limit int    `json:"limit"`
			}
			if err := json.Unmarshal(args, &in); err != nil || in.Query == "" {
				return nil, errors.New("query is required")
			}
			if in.Limit <= 0 {
				in.Limit = 25
			}
			threads, err := s.store.ListThreads(ctx, ThreadListFilter{
				UserID: p.UserID,
				Query:  in.Query,
				Limit:  in.Limit,
			})
			if err != nil {
				return nil, err
			}
			return map[string]any{"query": in.Query, "threads": nonNilSlice(threads)}, nil
		},
	})

	mcpSrv.RegisterTool(mcp.ToolDefinition{
		Name:          "email_get_thread",
		Description:   "Fetch a full email conversation thread including all messages and attachments.",
		RequiredScope: mcp.ScopeRead,
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"thread_id"},
			"properties": map[string]any{
				"thread_id": map[string]any{"type": "string"},
			},
		},
		Handler: func(ctx context.Context, p *mcp.Principal, args json.RawMessage) (any, error) {
			var in struct {
				ThreadID string `json:"thread_id"`
			}
			if err := json.Unmarshal(args, &in); err != nil || in.ThreadID == "" {
				return nil, errors.New("thread_id is required")
			}
			detail, err := s.store.GetThread(ctx, in.ThreadID)
			if err != nil {
				return nil, err
			}
			ok, err := s.store.UserHasMailboxAccess(ctx, p.UserID, detail.Thread.MailboxID)
			if err != nil || !ok {
				return nil, ErrForbidden
			}
			return detail, nil
		},
	})

	mcpSrv.RegisterTool(mcp.ToolDefinition{
		Name:          "email_summarize_thread",
		Description:   "Generate an AI summary and action items for an email thread.",
		RequiredScope: mcp.ScopeRead,
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"thread_id"},
			"properties": map[string]any{
				"thread_id": map[string]any{"type": "string"},
			},
		},
		Handler: func(ctx context.Context, p *mcp.Principal, args json.RawMessage) (any, error) {
			var in struct {
				ThreadID string `json:"thread_id"`
			}
			if err := json.Unmarshal(args, &in); err != nil || in.ThreadID == "" {
				return nil, errors.New("thread_id is required")
			}
			detail, err := s.store.GetThread(ctx, in.ThreadID)
			if err != nil {
				return nil, err
			}
			ok, err := s.store.UserHasMailboxAccess(ctx, p.UserID, detail.Thread.MailboxID)
			if err != nil || !ok {
				return nil, ErrForbidden
			}
			return s.ai.SummarizeThread(ctx, detail)
		},
	})

	mcpSrv.RegisterTool(mcp.ToolDefinition{
		Name:          "email_create_draft",
		Description:   "Create a draft email (or draft reply on an existing thread) without sending it.",
		RequiredScope: mcp.ScopeWrite,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"mailbox_id": map[string]any{"type": "string"},
				"thread_id":  map[string]any{"type": "string"},
				"to":         map[string]any{"type": "string", "description": "Comma-separated recipient addresses"},
				"cc":         map[string]any{"type": "string"},
				"subject":    map[string]any{"type": "string"},
				"body":       map[string]any{"type": "string"},
			},
		},
		Handler: func(ctx context.Context, p *mcp.Principal, args json.RawMessage) (any, error) {
			var in struct {
				MailboxID string `json:"mailbox_id"`
				ThreadID  string `json:"thread_id"`
				To        string `json:"to"`
				Cc        string `json:"cc"`
				Subject   string `json:"subject"`
				Body      string `json:"body"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, err
			}
			u, _ := resolveUser(ctx, p)
			msg, thread, err := s.ComposeOrSend(ctx, u, ComposeRequest{
				MailboxID:   in.MailboxID,
				ThreadID:    in.ThreadID,
				To:          ParseAddressList(in.To),
				Cc:          ParseAddressList(in.Cc),
				Subject:     in.Subject,
				TextBody:    in.Body,
				SaveAsDraft: true,
			})
			if err != nil {
				return nil, err
			}
			return map[string]any{"draft": msg, "thread": thread}, nil
		},
	})

	mcpSrv.RegisterTool(mcp.ToolDefinition{
		Name:          "email_send",
		Description:   "Send an email via Telnyx from one of the user's mailboxes.",
		RequiredScope: mcp.ScopeWrite,
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"to", "subject", "body"},
			"properties": map[string]any{
				"mailbox_id": map[string]any{"type": "string"},
				"thread_id":  map[string]any{"type": "string"},
				"to":         map[string]any{"type": "string", "description": "Comma-separated recipient email addresses"},
				"cc":         map[string]any{"type": "string"},
				"subject":    map[string]any{"type": "string"},
				"body":       map[string]any{"type": "string"},
			},
		},
		Handler: func(ctx context.Context, p *mcp.Principal, args json.RawMessage) (any, error) {
			var in struct {
				MailboxID string `json:"mailbox_id"`
				ThreadID  string `json:"thread_id"`
				To        string `json:"to"`
				Cc        string `json:"cc"`
				Subject   string `json:"subject"`
				Body      string `json:"body"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, err
			}
			u, _ := resolveUser(ctx, p)
			msg, thread, err := s.ComposeOrSend(ctx, u, ComposeRequest{
				MailboxID: in.MailboxID,
				ThreadID:  in.ThreadID,
				To:        ParseAddressList(in.To),
				Cc:        ParseAddressList(in.Cc),
				Subject:   in.Subject,
				TextBody:  in.Body,
			})
			if err != nil {
				return nil, err
			}
			return map[string]any{"message": msg, "thread": thread}, nil
		},
	})

	mcpSrv.RegisterTool(mcp.ToolDefinition{
		Name:          "email_update_thread",
		Description:   "Archive, star, mark read/unread, snooze, move to trash/spam, or label an email thread.",
		RequiredScope: mcp.ScopeWrite,
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"thread_id"},
			"properties": map[string]any{
				"thread_id":       map[string]any{"type": "string"},
				"folder":          map[string]any{"type": "string", "enum": []string{"inbox", "archive", "spam", "trash"}},
				"is_starred":      map[string]any{"type": "boolean"},
				"is_read":         map[string]any{"type": "boolean"},
				"snoozed_until":   map[string]any{"type": "string", "description": "RFC3339 timestamp"},
				"clear_snooze":    map[string]any{"type": "boolean"},
				"add_label_id":    map[string]any{"type": "string"},
				"remove_label_id": map[string]any{"type": "string"},
			},
		},
		Handler: func(ctx context.Context, p *mcp.Principal, args json.RawMessage) (any, error) {
			var in struct {
				ThreadID      string `json:"thread_id"`
				Folder        string `json:"folder"`
				IsStarred     *bool  `json:"is_starred"`
				IsRead        *bool  `json:"is_read"`
				SnoozedUntil  string `json:"snoozed_until"`
				ClearSnooze   bool   `json:"clear_snooze"`
				AddLabelID    string `json:"add_label_id"`
				RemoveLabelID string `json:"remove_label_id"`
			}
			if err := json.Unmarshal(args, &in); err != nil || in.ThreadID == "" {
				return nil, errors.New("thread_id is required")
			}
			req := UpdateThreadRequest{
				IsStarred:     in.IsStarred,
				IsRead:        in.IsRead,
				ClearSnooze:   in.ClearSnooze,
				AddLabelID:    in.AddLabelID,
				RemoveLabelID: in.RemoveLabelID,
			}
			if in.Folder != "" {
				f := in.Folder
				req.Folder = &f
			}
			if in.SnoozedUntil != "" {
				if ts, err := time.Parse(time.RFC3339, in.SnoozedUntil); err == nil {
					req.SnoozedUntil = &ts
				}
			}
			u, _ := resolveUser(ctx, p)
			return s.UpdateThreadAction(ctx, u, in.ThreadID, req)
		},
	})
}
