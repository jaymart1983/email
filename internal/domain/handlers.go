package domain

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	case errors.Is(err, ErrForbidden):
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
	case errors.Is(err, ErrConflict):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "already exists"})
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
}

// RegisterHTTPRoutes mounts all /api/mail/* endpoints and the Telnyx webhook endpoint.
func (s *Service) RegisterHTTPRoutes(mux *http.ServeMux, authSvc *auth.Service, telnyxPublicKey string, allowDevSim bool) {
	req := authSvc.RequireAuth

	// Bootstrap payload: current user's mailboxes, onboarding state, labels, folder counts, domain & provider info.
	mux.Handle("GET /api/mail/bootstrap", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		mailboxes, needsOnboarding, suggestedAlias, err := s.SyncUserMailboxes(r.Context(), u)
		if err != nil {
			writeErr(w, err)
			return
		}
		labels, _ := s.store.ListLabels(r.Context(), u.ID)
		counts, _ := s.store.GetFolderCounts(r.Context(), u.ID, r.URL.Query().Get("mailbox_id"))
		rules, _ := s.store.ListFilterRules(r.Context(), u.ID)
		userView := *u
		userView.AvatarURL = u.EffectiveAvatarURL()
		writeJSON(w, http.StatusOK, map[string]any{
			"user":             &userView,
			"email_domain":     s.emailDomain,
			"transport":        s.transport.Name(),
			"ai_enabled":       s.ai != nil && s.ai.IsConfigured(),
			"needs_onboarding": needsOnboarding,
			"suggested_alias":  suggestedAlias,
			"mailboxes":        nonNilSlice(mailboxes),
			"labels":           nonNilSlice(labels),
			"counts":           counts,
			"rules":            nonNilSlice(rules),
		})
	})))

	// Mailboxes CRUD, live alias availability check, first-sign-in onboarding & admin management
	mux.Handle("GET /api/mail/mailboxes", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		list, needsOnboarding, suggestedAlias, err := s.SyncUserMailboxes(r.Context(), u)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"mailboxes":        nonNilSlice(list),
			"email_domain":     s.emailDomain,
			"needs_onboarding": needsOnboarding,
			"suggested_alias":  suggestedAlias,
		})
	})))

	mux.Handle("GET /api/mail/mailboxes/check", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		res := s.CheckAliasAvailability(r.Context(), r.URL.Query().Get("alias"))
		writeJSON(w, http.StatusOK, res)
	})))

	mux.Handle("POST /api/mail/mailboxes/onboard", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		var body struct {
			Alias       string `json:"alias"`
			DisplayName string `json:"display_name"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		mb, err := s.ClaimPersonalMailbox(r.Context(), u, body.Alias, body.DisplayName)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, mb)
	})))

	mux.Handle("POST /api/mail/mailboxes", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		var body CreateMailboxOptions
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		mb, err := s.CreateMailboxWithOptions(r.Context(), u, body)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, mb)
	})))

	mux.Handle("PATCH /api/mail/mailboxes/{id}", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		id := r.PathValue("id")
		var body UpdateMailboxOptions
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		updated, err := s.UpdateMailboxWithOptions(r.Context(), u, id, body)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, updated)
	})))

	mux.Handle("PUT /api/mail/mailboxes/{id}/members", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		id := r.PathValue("id")
		mb, err := s.store.GetMailbox(r.Context(), id)
		if err != nil {
			writeErr(w, err)
			return
		}
		if !mb.IsShared {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "members only apply to shared mailboxes"})
			return
		}
		role, _ := s.store.UserMailboxRole(r.Context(), u.ID, mb.ID)
		if u.Role != "admin" && role != MailboxRoleManage {
			writeErr(w, ErrForbidden)
			return
		}
		var body struct {
			Members []MailboxMember `json:"members"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		if err := s.store.SetMailboxMembers(r.Context(), mb.ID, body.Members); err != nil {
			writeErr(w, err)
			return
		}
		members, _ := s.store.ListMailboxMembers(r.Context(), mb.ID)
		writeJSON(w, http.StatusOK, map[string]any{"members": nonNilSlice(members)})
	})))

	mux.Handle("GET /api/mail/admin/mailboxes", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		if u.Role != "admin" {
			writeErr(w, ErrForbidden)
			return
		}
		s.registerUserInMemoryStore(u)
		mailboxes, err := s.store.ListAllMailboxes(r.Context())
		if err != nil {
			writeErr(w, err)
			return
		}
		users, err := s.store.ListDirectoryUsers(r.Context())
		if err != nil {
			writeErr(w, err)
			return
		}
		catchAll, _ := s.GetCatchAllSettings(r.Context())
		writeJSON(w, http.StatusOK, map[string]any{
			"mailboxes":    nonNilSlice(mailboxes),
			"users":        nonNilSlice(users),
			"catch_all":    catchAll,
			"email_domain": s.emailDomain,
		})
	})))

	mux.Handle("GET /api/mail/admin/catch-all", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		if u.Role != "admin" {
			writeErr(w, ErrForbidden)
			return
		}
		cfg, err := s.GetCatchAllSettings(r.Context())
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, cfg)
	})))

	mux.Handle("PUT /api/mail/admin/catch-all", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		if u.Role != "admin" {
			writeErr(w, ErrForbidden)
			return
		}
		var body struct {
			Enabled   bool   `json:"enabled"`
			MailboxID string `json:"mailbox_id"`
			Address   string `json:"address"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		updated, err := s.UpdateCatchAllSettings(r.Context(), u, body.Enabled, body.MailboxID, body.Address)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, updated)
	})))

	mux.Handle("DELETE /api/mail/mailboxes/{id}", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		id := r.PathValue("id")
		mb, err := s.store.GetMailbox(r.Context(), id)
		if err != nil {
			writeErr(w, err)
			return
		}
		if mb.OwnerUserID != u.ID && u.Role != "admin" {
			writeErr(w, ErrForbidden)
			return
		}
		if err := s.store.DeleteMailbox(r.Context(), id); err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))

	// Labels CRUD
	mux.Handle("GET /api/mail/labels", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		labels, err := s.store.ListLabels(r.Context(), u.ID)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"labels": nonNilSlice(labels)})
	})))

	mux.Handle("POST /api/mail/labels", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		var body struct {
			Name  string `json:"name"`
			Color string `json:"color"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil || strings.TrimSpace(body.Name) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "label name is required"})
			return
		}
		lbl, err := s.store.CreateLabel(r.Context(), &Label{
			OwnerUserID: u.ID,
			Name:        strings.TrimSpace(body.Name),
			Color:       strings.TrimSpace(body.Color),
		})
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, lbl)
	})))

	mux.Handle("DELETE /api/mail/labels/{id}", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		if err := s.store.DeleteLabel(r.Context(), u.ID, r.PathValue("id")); err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))

	// Threads listing, detail, update, bulk, delete
	mux.Handle("GET /api/mail/threads", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		_, _, _, _ = s.SyncUserMailboxes(r.Context(), u)
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		offset, _ := strconv.Atoi(q.Get("offset"))
		threads, err := s.store.ListThreads(r.Context(), ThreadListFilter{
			UserID:         u.ID,
			MailboxID:      q.Get("mailbox_id"),
			Folder:         q.Get("folder"),
			LabelID:        q.Get("label_id"),
			Query:          q.Get("q"),
			UnreadOnly:     q.Get("unread") == "1" || q.Get("unread") == "true",
			HasAttachments: q.Get("has_attachments") == "1",
			Limit:          limit,
			Offset:         offset,
		})
		if err != nil {
			writeErr(w, err)
			return
		}
		counts, _ := s.store.GetFolderCounts(r.Context(), u.ID, q.Get("mailbox_id"))
		writeJSON(w, http.StatusOK, map[string]any{
			"threads": nonNilSlice(threads),
			"counts":  counts,
		})
	})))

	mux.Handle("GET /api/mail/threads/{id}", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		detail, err := s.store.GetThread(r.Context(), r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		ok, err := s.store.UserHasMailboxAccess(r.Context(), u.ID, detail.Thread.MailboxID)
		if err != nil || !ok {
			writeErr(w, ErrForbidden)
			return
		}
		if r.URL.Query().Get("remote_images") == "1" {
			for _, m := range detail.Messages {
				if m.HTMLBody != "" {
					san, has := SanitizeEmailHTML(m.HTMLBody, true)
					m.SanitizedHTML = san
					m.HasRemoteImages = has
				}
			}
		}
		writeJSON(w, http.StatusOK, detail)
	})))

	mux.Handle("PATCH /api/mail/threads/{id}", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		id := r.PathValue("id")
		var body UpdateThreadRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		updated, err := s.UpdateThreadAction(r.Context(), u, id, body)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, updated)
	})))

	mux.Handle("DELETE /api/mail/threads/{id}", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		id := r.PathValue("id")
		detail, err := s.store.GetThread(r.Context(), id)
		if err != nil {
			writeErr(w, err)
			return
		}
		role, err := s.store.UserMailboxRole(r.Context(), u.ID, detail.Thread.MailboxID)
		if err != nil || !canSendWithRole(role) {
			writeErr(w, ErrForbidden)
			return
		}
		if err := s.store.DeleteThread(r.Context(), id); err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))

	mux.Handle("POST /api/mail/threads/bulk", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		var body BulkThreadRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		affected := 0
		for _, tid := range body.ThreadIDs {
			if err := s.applyBulkSingle(r.Context(), u, tid, body.Action, body.LabelID); err == nil {
				affected++
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "affected": affected})
	})))

	// Compose, Drafts, Send, Undo-Send
	mux.Handle("POST /api/mail/messages", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		var body ComposeRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		msg, thread, err := s.ComposeOrSend(r.Context(), u, body)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"message": msg, "thread": thread})
	})))

	mux.Handle("POST /api/mail/messages/{id}/undo", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		msg, err := s.UndoSend(r.Context(), u, r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"message": msg})
	})))

	mux.Handle("DELETE /api/mail/messages/{id}", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		msg, err := s.store.GetMessage(r.Context(), r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		role, err := s.store.UserMailboxRole(r.Context(), u.ID, msg.MailboxID)
		if err != nil || !canSendWithRole(role) {
			writeErr(w, ErrForbidden)
			return
		}
		if err := s.store.DeleteMessage(r.Context(), msg.ID); err != nil {
			writeErr(w, err)
			return
		}
		_, _ = s.store.RecomputeThreadStats(r.Context(), msg.ThreadID)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))

	// Direct attachment upload endpoint (stores safely in pkg/media with UUID key).
	mux.Handle("POST /api/mail/attachments", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.mediaStore == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "media storage unavailable"})
			return
		}
		u, _ := auth.UserFromContext(r.Context())
		if err := r.ParseMultipartForm(25 << 20); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid multipart upload"})
			return
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "file field is required"})
			return
		}
		defer func() { _ = file.Close() }()
		asset, err := s.mediaStore.SaveContext(r.Context(), u.ID, file)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		ct := header.Header.Get("Content-Type")
		if ct == "" {
			ct = asset.ContentType
		}
		writeJSON(w, http.StatusCreated, ComposeAttachmentInput{
			MediaAssetID: asset.ID,
			Filename:     header.Filename,
			ContentType:  ct,
			ByteSize:     asset.ByteSize,
		})
	})))

	// AI thread summarize & smart draft reply
	mux.Handle("POST /api/mail/threads/{id}/ai/summarize", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		detail, err := s.store.GetThread(r.Context(), r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		ok, err := s.store.UserHasMailboxAccess(r.Context(), u.ID, detail.Thread.MailboxID)
		if err != nil || !ok {
			writeErr(w, ErrForbidden)
			return
		}
		summary, err := s.ai.SummarizeThread(r.Context(), detail)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, summary)
	})))

	mux.Handle("POST /api/mail/threads/{id}/ai/draft-reply", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		detail, err := s.store.GetThread(r.Context(), r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		ok, err := s.store.UserHasMailboxAccess(r.Context(), u.ID, detail.Thread.MailboxID)
		if err != nil || !ok {
			writeErr(w, ErrForbidden)
			return
		}
		var body struct {
			Tone        string `json:"tone"`
			Instruction string `json:"instruction"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body)
		draft, provider, err := s.ai.DraftReply(r.Context(), detail, detail.Thread.MailboxAddress, body.Tone, body.Instruction)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"draft": draft, "provider": provider})
	})))

	// Filter rules CRUD
	mux.Handle("GET /api/mail/rules", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		rules, err := s.store.ListFilterRules(r.Context(), u.ID)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"rules": nonNilSlice(rules)})
	})))

	mux.Handle("POST /api/mail/rules", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		var body FilterRule
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		if strings.TrimSpace(body.Name) == "" {
			body.Name = "Mail filter"
		}
		body.OwnerUserID = u.ID
		body.Enabled = true
		created, err := s.store.CreateFilterRule(r.Context(), &body)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, created)
	})))

	mux.Handle("DELETE /api/mail/rules/{id}", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		if err := s.store.DeleteFilterRule(r.Context(), u.ID, r.PathValue("id")); err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})))

	// Contacts autocomplete
	mux.Handle("GET /api/mail/contacts", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		list, err := s.store.SearchContacts(r.Context(), u.ID, r.URL.Query().Get("q"), 15)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"contacts": nonNilSlice(list)})
	})))

	// Telnyx inbound + delivery lifecycle webhook (CSRF-exempt prefix /webhooks/comms/).
	mux.HandleFunc("POST /webhooks/comms/email", func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
		if err != nil {
			s.logger.Warn("telnyx webhook read error", "remote_addr", r.RemoteAddr, "err", err)
			http.Error(w, "read error", http.StatusBadRequest)
			return
		}
		hasSig := strings.TrimSpace(r.Header.Get("telnyx-signature-ed25519")) != ""
		tsHeader := strings.TrimSpace(r.Header.Get("telnyx-timestamp"))
		if strings.TrimSpace(telnyxPublicKey) != "" {
			if !VerifyTelnyxWebhookSignature(r, raw, telnyxPublicKey, time.Now().UTC()) {
				s.logger.Warn("telnyx webhook rejected: invalid signature",
					"remote_addr", r.RemoteAddr,
					"bytes", len(raw),
					"has_sig", hasSig,
					"timestamp", tsHeader,
				)
				http.Error(w, "invalid telnyx signature", http.StatusUnauthorized)
				return
			}
		}
		var env TelnyxWebhookEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			s.logger.Warn("telnyx webhook rejected: invalid json",
				"remote_addr", r.RemoteAddr,
				"bytes", len(raw),
				"err", err,
			)
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		evType := firstNonEmpty(env.Data.EventType, env.Data.CanonicalEventType)
		s.logger.Info("telnyx webhook received",
			"event_type", evType,
			"event_id", env.Data.ID,
			"payload_id", firstNonEmpty(env.Data.Payload.ID, env.Data.Payload.MessageID),
			"inbox_id", env.Data.Payload.InboxID,
			"bytes", len(raw),
		)
		if err := s.ProcessTelnyxWebhook(r.Context(), &env); err != nil {
			s.logger.Error("telnyx webhook processing failed", "event_type", evType, "event_id", env.Data.ID, "err", err)
			http.Error(w, "processing error", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	// Cloudflare Email Routing inbound webhook (CSRF-exempt prefix /webhooks/comms/).
	mux.HandleFunc("POST /webhooks/comms/cloudflare", func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(s.cloudflareWebhookSecret) == "" {
			s.logger.Warn("cloudflare email webhook rejected: secret not configured", "remote_addr", r.RemoteAddr)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "cloudflare inbound webhook secret not configured"})
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 32<<20))
		if err != nil {
			s.logger.Warn("cloudflare email webhook read error", "remote_addr", r.RemoteAddr, "err", err)
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "read error"})
			return
		}
		hasSig := strings.TrimSpace(r.Header.Get("X-CF-Email-Signature")) != ""
		tsHeader := strings.TrimSpace(r.Header.Get("X-CF-Email-Timestamp"))
		if !VerifyCloudflareEmailSignature(r, raw, s.cloudflareWebhookSecret, time.Now().UTC()) {
			s.logger.Warn("cloudflare email webhook rejected: invalid signature",
				"remote_addr", r.RemoteAddr,
				"bytes", len(raw),
				"has_sig", hasSig,
				"timestamp", tsHeader,
			)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid signature"})
			return
		}
		var payload CloudflareInboundPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			s.logger.Warn("cloudflare email webhook rejected: invalid json",
				"remote_addr", r.RemoteAddr,
				"bytes", len(raw),
				"err", err,
			)
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		s.logger.Info("cloudflare email webhook received",
			"envelope_from", payload.EnvelopeFrom,
			"envelope_to", payload.EnvelopeTo,
			"message_id", payload.MessageID,
			"attachments", len(payload.Attachments),
			"bytes", len(raw),
		)
		if err := s.ProcessCloudflareInbound(r.Context(), &payload); err != nil {
			s.logger.Error("cloudflare email webhook processing failed",
				"envelope_to", payload.EnvelopeTo,
				"message_id", payload.MessageID,
				"err", err,
			)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "processing error"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	// Localhost dev-only inbound email simulator (strictly gated on AUTH_DEV_LOGIN=1).
	if allowDevSim {
		mux.Handle("POST /api/mail/dev/simulate-inbound", req(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				From      string `json:"from"`
				FromName  string `json:"from_name"`
				To        string `json:"to"`
				Subject   string `json:"subject"`
				TextBody  string `json:"text_body"`
				HTMLBody  string `json:"html_body"`
				InReplyTo string `json:"in_reply_to"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
				return
			}
			var env TelnyxWebhookEnvelope
			env.Data.EventType = "email.received"
			env.Data.Payload.ID = newUUID()
			env.Data.Payload.MessageIDHeader = "<sim-" + randomHex(8) + "@external.example>"
			env.Data.Payload.InReplyTo = body.InReplyTo
			env.Data.Payload.From = TelnyxAddressOrString{Email: firstNonEmpty(body.From, "sender@example.org"), Name: firstNonEmpty(body.FromName, "External Sender")}
			env.Data.Payload.To = TelnyxAddressList{{Email: firstNonEmpty(body.To, "inbox@"+s.emailDomain)}}
			env.Data.Payload.Subject = firstNonEmpty(body.Subject, "Test inbound email")
			env.Data.Payload.TextBody = firstNonEmpty(body.TextBody, "Hello from simulated inbound mail!")
			env.Data.Payload.HTMLBody = body.HTMLBody
			if err := s.ProcessTelnyxWebhook(r.Context(), &env); err != nil {
				writeErr(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		})))
	}
}

// UpdateThreadAction validates mailbox ownership and applies mutations to a thread.
func (s *Service) UpdateThreadAction(ctx context.Context, user *auth.User, threadID string, req UpdateThreadRequest) (*Thread, error) {
	detail, err := s.store.GetThread(ctx, threadID)
	if err != nil {
		return nil, err
	}
	ok, err := s.store.UserHasMailboxAccess(ctx, user.ID, detail.Thread.MailboxID)
	if err != nil || !ok {
		return nil, ErrForbidden
	}
	t := detail.Thread
	if req.Folder != nil {
		switch *req.Folder {
		case "inbox", "sent", "drafts", "archive", "spam", "trash":
			t.Folder = *req.Folder
			if *req.Folder != "inbox" {
				t.SnoozedUntil = nil
			}
		}
	}
	if req.IsStarred != nil {
		t.IsStarred = *req.IsStarred
	}
	if req.IsImportant != nil {
		t.IsImportant = *req.IsImportant
	}
	if req.SnoozedUntil != nil {
		t.SnoozedUntil = req.SnoozedUntil
		t.Folder = "archive"
	}
	if req.ClearSnooze {
		t.SnoozedUntil = nil
		t.Folder = "inbox"
	}
	if err := s.store.UpdateThread(ctx, t); err != nil {
		return nil, err
	}
	if req.IsRead != nil {
		if err := s.store.MarkThreadRead(ctx, threadID, *req.IsRead); err != nil {
			return nil, err
		}
	}
	if req.AddLabelID != "" {
		_ = s.store.SetThreadLabel(ctx, threadID, req.AddLabelID, true)
	}
	if req.RemoveLabelID != "" {
		_ = s.store.SetThreadLabel(ctx, threadID, req.RemoveLabelID, false)
	}
	refreshed, err := s.store.GetThread(ctx, threadID)
	if err != nil {
		return t, nil
	}
	s.publishMailboxEvent(ctx, t.MailboxID, "mail.updated", map[string]any{"thread_id": threadID})
	return refreshed.Thread, nil
}

func (s *Service) applyBulkSingle(ctx context.Context, user *auth.User, threadID, action, labelID string) error {
	switch action {
	case "delete":
		detail, err := s.store.GetThread(ctx, threadID)
		if err != nil {
			return err
		}
		role, err := s.store.UserMailboxRole(ctx, user.ID, detail.Thread.MailboxID)
		if err != nil || !canSendWithRole(role) {
			return ErrForbidden
		}
		return s.store.DeleteThread(ctx, threadID)
	case "archive", "inbox", "trash", "spam":
		f := action
		_, err := s.UpdateThreadAction(ctx, user, threadID, UpdateThreadRequest{Folder: &f})
		return err
	case "read":
		v := true
		_, err := s.UpdateThreadAction(ctx, user, threadID, UpdateThreadRequest{IsRead: &v})
		return err
	case "unread":
		v := false
		_, err := s.UpdateThreadAction(ctx, user, threadID, UpdateThreadRequest{IsRead: &v})
		return err
	case "star":
		v := true
		_, err := s.UpdateThreadAction(ctx, user, threadID, UpdateThreadRequest{IsStarred: &v})
		return err
	case "unstar":
		v := false
		_, err := s.UpdateThreadAction(ctx, user, threadID, UpdateThreadRequest{IsStarred: &v})
		return err
	case "label":
		_, err := s.UpdateThreadAction(ctx, user, threadID, UpdateThreadRequest{AddLabelID: labelID})
		return err
	case "unlabel":
		_, err := s.UpdateThreadAction(ctx, user, threadID, UpdateThreadRequest{RemoveLabelID: labelID})
		return err
	default:
		return errors.New("unsupported bulk action")
	}
}

func nonNilSlice[T any](in []T) []T {
	if in == nil {
		return []T{}
	}
	return in
}
