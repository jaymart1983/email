package domain

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/jaymart1983/modular-web-app-platform/pkg/auth"
	"github.com/jaymart1983/modular-web-app-platform/pkg/media"
	"github.com/jaymart1983/modular-web-app-platform/pkg/notify"
	"github.com/jaymart1983/modular-web-app-platform/pkg/sse"
)

// Options configures the email domain Service.
type Options struct {
	EmailDomain    string
	TelnyxDomainID string
	Store          Store
	Transport      MailTransport
	MediaStore     *media.Store
	Broker         *sse.Broker
	NotifySvc      *notify.Service
	AI             *AIHelper
	Logger         *slog.Logger
}

// Service coordinates mailbox provisioning, inbound webhooks, outbound dispatch, Undo-Send, Snooze, rules, AI, and live notifications.
type Service struct {
	emailDomain    string
	telnyxDomainID string
	store          Store
	transport      MailTransport
	mediaStore     *media.Store
	broker         *sse.Broker
	notifySvc      *notify.Service
	ai             *AIHelper
	logger         *slog.Logger
}

// NewService creates a domain email Service.
func NewService(opts Options) *Service {
	dom := strings.ToLower(strings.TrimSpace(opts.EmailDomain))
	if dom == "" {
		dom = "example.com"
	}
	store := opts.Store
	if store == nil {
		store = NewMemoryStore()
	}
	transport := opts.Transport
	if transport == nil {
		transport = NewTelnyxClient("", "", opts.TelnyxDomainID)
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	ai := opts.AI
	if ai == nil {
		ai = NewAIHelper("", "")
	}
	return &Service{
		emailDomain:    dom,
		telnyxDomainID: strings.TrimSpace(opts.TelnyxDomainID),
		store:          store,
		transport:      transport,
		mediaStore:     opts.MediaStore,
		broker:         opts.Broker,
		notifySvc:      opts.NotifySvc,
		ai:             ai,
		logger:         logger,
	}
}

// EmailDomain returns the configured primary mail domain.
func (s *Service) EmailDomain() string {
	return s.emailDomain
}

// EnsureUserMailbox auto-provisions a default personal mailbox on first sign-in if the user has none yet.
func (s *Service) EnsureUserMailbox(ctx context.Context, user *auth.User) ([]*Mailbox, error) {
	list, err := s.store.ListUserMailboxes(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	hasPersonal := false
	for _, m := range list {
		if m.OwnerUserID == user.ID {
			hasPersonal = true
			break
		}
	}
	if !hasPersonal {
		local := deriveLocalPart(user.DisplayName, user.Email)
		addr := local + "@" + s.emailDomain
		if _, err := s.store.GetMailboxByAddress(ctx, addr); err == nil {
			addr = local + "-" + randomHex(2) + "@" + s.emailDomain
		}
		mb, err := s.store.CreateMailbox(ctx, &Mailbox{
			Address:     addr,
			DisplayName: firstNonEmpty(user.DisplayName, local),
			OwnerUserID: user.ID,
			IsDefault:   true,
			IsCatchAll:  len(list) == 0 && user.Role == "admin",
		})
		if err == nil {
			if inboxID, iErr := s.transport.CreateInbox(ctx, local, s.telnyxDomainID); iErr == nil && inboxID != "" {
				mb.TelnyxInboxID = inboxID
				_, _ = s.store.UpdateMailbox(ctx, mb)
			}
			list = append([]*Mailbox{mb}, list...)
		}
	}
	return list, nil
}

func deriveLocalPart(displayName, googleEmail string) string {
	if parts := strings.Fields(strings.ToLower(strings.TrimSpace(displayName))); len(parts) > 0 {
		clean := sanitizeLocalPart(parts[0])
		if clean != "" {
			return clean
		}
	}
	if at := strings.Index(googleEmail, "@"); at > 0 {
		clean := sanitizeLocalPart(strings.ToLower(googleEmail[:at]))
		if clean != "" {
			return clean
		}
	}
	return "user"
}

func sanitizeLocalPart(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' || r == '+' {
			b.WriteRune(r)
		}
	}
	return strings.Trim(b.String(), ".-_+")
}

// CreateMailbox adds a new personal or shared email address on the configured domain.
func (s *Service) CreateMailbox(ctx context.Context, user *auth.User, localOrAddr, displayName, signature string, isShared, isCatchAll bool) (*Mailbox, error) {
	if isShared && user.Role != "admin" {
		return nil, ErrForbidden
	}
	if isCatchAll && user.Role != "admin" {
		return nil, ErrForbidden
	}
	raw := strings.ToLower(strings.TrimSpace(localOrAddr))
	var local, addr string
	if strings.Contains(raw, "@") {
		parts := strings.SplitN(raw, "@", 2)
		if parts[1] != s.emailDomain {
			return nil, fmt.Errorf("address domain must be @%s", s.emailDomain)
		}
		local = sanitizeLocalPart(parts[0])
	} else {
		local = sanitizeLocalPart(raw)
	}
	if local == "" {
		return nil, errors.New("valid mailbox local part is required")
	}
	addr = local + "@" + s.emailDomain

	ownerID := user.ID
	if isShared {
		ownerID = ""
	}
	mb, err := s.store.CreateMailbox(ctx, &Mailbox{
		Address:     addr,
		DisplayName: firstNonEmpty(displayName, local),
		OwnerUserID: ownerID,
		IsShared:    isShared,
		IsCatchAll:  isCatchAll,
		Signature:   strings.TrimSpace(signature),
	})
	if err != nil {
		return nil, err
	}
	if inboxID, iErr := s.transport.CreateInbox(ctx, local, s.telnyxDomainID); iErr == nil && inboxID != "" {
		mb.TelnyxInboxID = inboxID
		mb, _ = s.store.UpdateMailbox(ctx, mb)
	}
	return mb, nil
}

// ComposeOrSend saves a draft or queues an outbound email (supporting Undo-Send and Scheduled Send).
func (s *Service) ComposeOrSend(ctx context.Context, user *auth.User, req ComposeRequest) (*Message, *Thread, error) {
	mailboxes, err := s.EnsureUserMailbox(ctx, user)
	if err != nil {
		return nil, nil, err
	}
	var mb *Mailbox
	for _, candidate := range mailboxes {
		if req.MailboxID != "" && candidate.ID == req.MailboxID {
			mb = candidate
			break
		}
		if req.MailboxID == "" && candidate.IsDefault {
			mb = candidate
			break
		}
	}
	if mb == nil && len(mailboxes) > 0 {
		mb = mailboxes[0]
	}
	if mb == nil {
		return nil, nil, errors.New("no accessible mailbox found")
	}

	if !req.SaveAsDraft && len(req.To) == 0 {
		return nil, nil, errors.New("at least one recipient is required")
	}

	subject := strings.TrimSpace(req.Subject)
	if subject == "" {
		subject = "(no subject)"
	}
	textBody := req.TextBody
	htmlBody := strings.TrimSpace(req.HTMLBody)
	if htmlBody == "" && strings.TrimSpace(textBody) != "" {
		htmlBody = TextToBasicHTML(textBody)
	}
	sanitized, hasRemote := SanitizeEmailHTML(htmlBody, false)
	snippet := MakeSnippet(textBody, htmlBody, 140)

	var thread *Thread
	var refs []string
	inReplyTo := strings.TrimSpace(req.InReplyTo)
	if req.ThreadID != "" {
		detail, err := s.store.GetThread(ctx, req.ThreadID)
		if err != nil {
			return nil, nil, err
		}
		ok, err := s.store.UserHasMailboxAccess(ctx, user.ID, detail.Thread.MailboxID)
		if err != nil || !ok {
			return nil, nil, ErrForbidden
		}
		thread = detail.Thread
		for _, m := range detail.Messages {
			if m.RFCMessageID != "" {
				refs = append(refs, m.RFCMessageID)
				if inReplyTo == "" {
					inReplyTo = m.RFCMessageID
				}
			}
		}
	} else {
		folder := "sent"
		if req.SaveAsDraft {
			folder = "drafts"
		}
		thread, err = s.store.CreateThread(ctx, &Thread{
			MailboxID:         mb.ID,
			Subject:           subject,
			NormalizedSubject: NormalizeSubject(subject),
			Snippet:           snippet,
			Folder:            folder,
			LastMessageAt:     time.Now().UTC(),
		})
		if err != nil {
			return nil, nil, err
		}
	}

	now := time.Now().UTC()
	rfcID := fmt.Sprintf("<%s@%s>", randomHex(12), s.emailDomain)
	var atts []Attachment
	for _, a := range req.Attachments {
		if a.Filename == "" {
			continue
		}
		atts = append(atts, Attachment{
			MediaAssetID: a.MediaAssetID,
			Filename:     a.Filename,
			ContentType:  firstNonEmpty(a.ContentType, "application/octet-stream"),
			ByteSize:     a.ByteSize,
			Disposition:  "attachment",
		})
	}

	msg := &Message{
		ID:              req.DraftID,
		ThreadID:        thread.ID,
		MailboxID:       mb.ID,
		Direction:       "outbound",
		RFCMessageID:    rfcID,
		InReplyTo:       inReplyTo,
		ReferencesIDs:   refs,
		FromAddress:     mb.Address,
		FromName:        firstNonEmpty(mb.DisplayName, user.DisplayName),
		To:              req.To,
		Cc:              req.Cc,
		Bcc:             req.Bcc,
		ReplyTo:         strings.TrimSpace(req.ReplyTo),
		Subject:         subject,
		TextBody:        textBody,
		HTMLBody:        htmlBody,
		SanitizedHTML:   sanitized,
		HasRemoteImages: hasRemote,
		Snippet:         snippet,
		IsRead:          true,
		IsDraft:         req.SaveAsDraft,
		Attachments:     atts,
	}

	switch {
	case req.SaveAsDraft:
		msg.DeliveryStatus = "draft"
	case req.ScheduledAt != nil && req.ScheduledAt.After(now.Add(15*time.Second)):
		msg.DeliveryStatus = "scheduled"
		msg.ScheduledAt = req.ScheduledAt
	case req.UndoDelaySecond > 0:
		delay := req.UndoDelaySecond
		if delay > 30 {
			delay = 30
		}
		until := now.Add(time.Duration(delay) * time.Second)
		msg.DeliveryStatus = "pending_undo"
		msg.UndoUntil = &until
	default:
		msg.DeliveryStatus = "queued"
	}

	var saved *Message
	if req.DraftID != "" {
		existing, err := s.store.GetMessage(ctx, req.DraftID)
		if err == nil && existing.IsDraft {
			msg.ID = existing.ID
			msg.RFCMessageID = firstNonEmpty(existing.RFCMessageID, rfcID)
			if err := s.store.UpdateMessage(ctx, msg); err != nil {
				return nil, nil, err
			}
			saved, _ = s.store.GetMessage(ctx, msg.ID)
		}
	}
	if saved == nil {
		msg.ID = ""
		saved, err = s.store.SaveMessage(ctx, msg)
		if err != nil {
			return nil, nil, err
		}
	}

	// If converting a draft thread into a sent message, move from drafts -> sent (unless it already belongs to inbox).
	if !req.SaveAsDraft && thread.Folder == "drafts" {
		thread.Folder = "sent"
		_ = s.store.UpdateThread(ctx, thread)
	}

	// Dispatch immediately if no undo delay & not scheduled.
	if saved.DeliveryStatus == "queued" {
		if err := s.dispatchOutbound(ctx, saved); err != nil {
			s.logger.Warn("outbound dispatch failed", "message_id", saved.ID, "err", err)
		}
		saved, _ = s.store.GetMessage(ctx, saved.ID)
	}

	// Update contacts for recipients.
	if !req.SaveAsDraft {
		for _, r := range append(append([]Address{}, req.To...), req.Cc...) {
			_ = s.store.UpsertContact(ctx, user.ID, r.Email, r.Name)
		}
	}

	updatedThread, _ := s.store.RecomputeThreadStats(ctx, thread.ID)
	s.publishMailboxEvent(ctx, mb.ID, "mail.updated", map[string]any{
		"thread_id":  thread.ID,
		"message_id": saved.ID,
		"status":     saved.DeliveryStatus,
	})
	return saved, updatedThread, nil
}

// UndoSend cancels a pending_undo outbound message and turns it back into an editable draft.
func (s *Service) UndoSend(ctx context.Context, user *auth.User, messageID string) (*Message, error) {
	msg, err := s.store.GetMessage(ctx, messageID)
	if err != nil {
		return nil, err
	}
	ok, err := s.store.UserHasMailboxAccess(ctx, user.ID, msg.MailboxID)
	if err != nil || !ok {
		return nil, ErrForbidden
	}
	if msg.DeliveryStatus != "pending_undo" && msg.DeliveryStatus != "scheduled" {
		return nil, errors.New("message has already been dispatched and cannot be undone")
	}
	msg.IsDraft = true
	msg.DeliveryStatus = "draft"
	msg.UndoUntil = nil
	msg.ScheduledAt = nil
	if err := s.store.UpdateMessage(ctx, msg); err != nil {
		return nil, err
	}
	s.publishMailboxEvent(ctx, msg.MailboxID, "mail.updated", map[string]any{
		"thread_id":  msg.ThreadID,
		"message_id": msg.ID,
		"status":     "draft",
	})
	return msg, nil
}

func (s *Service) dispatchOutbound(ctx context.Context, msg *Message) error {
	headers := map[string]string{}
	if msg.InReplyTo != "" {
		headers["In-Reply-To"] = msg.InReplyTo
	}
	if len(msg.ReferencesIDs) > 0 {
		headers["References"] = strings.Join(msg.ReferencesIDs, " ")
	}

	var sendAtts []SendAttachment
	for _, a := range msg.Attachments {
		if a.MediaAssetID == "" || s.mediaStore == nil {
			continue
		}
		_, rc, err := s.mediaStore.Open(ctx, a.MediaAssetID)
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(rc, 25<<20))
		_ = rc.Close()
		if err != nil {
			continue
		}
		sendAtts = append(sendAtts, SendAttachment{
			Filename:    a.Filename,
			ContentType: firstNonEmpty(a.ContentType, "application/octet-stream"),
			ContentB64:  base64.StdEncoding.EncodeToString(data),
			Disposition: firstNonEmpty(a.Disposition, "attachment"),
			ContentID:   a.ContentID,
		})
	}

	extID, err := s.transport.Send(ctx, OutboundMailRequest{
		IdempotencyKey: msg.ID,
		From:           Address{Email: msg.FromAddress, Name: msg.FromName},
		To:             msg.To,
		Cc:             msg.Cc,
		Bcc:            msg.Bcc,
		ReplyTo:        msg.ReplyTo,
		Subject:        msg.Subject,
		TextBody:       msg.TextBody,
		HTMLBody:       msg.HTMLBody,
		Headers:        headers,
		Attachments:    sendAtts,
	})
	now := time.Now().UTC()
	if err != nil {
		msg.DeliveryStatus = "failed"
		msg.DeliveryError = err.Error()
		_ = s.store.UpdateMessage(ctx, msg)
		s.publishMailboxEvent(ctx, msg.MailboxID, "mail.status", map[string]any{
			"thread_id":  msg.ThreadID,
			"message_id": msg.ID,
			"status":     "failed",
			"error":      err.Error(),
		})
		return err
	}
	msg.TelnyxMessageID = extID
	msg.DeliveryStatus = "sent"
	msg.DeliveryError = ""
	msg.SentAt = &now
	msg.UndoUntil = nil
	if err := s.store.UpdateMessage(ctx, msg); err != nil {
		return err
	}
	s.publishMailboxEvent(ctx, msg.MailboxID, "mail.status", map[string]any{
		"thread_id":  msg.ThreadID,
		"message_id": msg.ID,
		"status":     "sent",
	})
	return nil
}

// ProcessBackgroundTicks dispatches due pending_undo/scheduled outbound messages and wakes snoozed threads.
func (s *Service) ProcessBackgroundTicks(ctx context.Context) error {
	now := time.Now().UTC()
	due, err := s.store.ListDueOutboundMessages(ctx, now)
	if err == nil {
		for _, m := range due {
			if dErr := s.dispatchOutbound(ctx, m); dErr != nil {
				s.logger.Warn("background outbound dispatch failed", "message_id", m.ID, "err", dErr)
			}
		}
	}
	woken, err := s.store.WakeSnoozedThreads(ctx, now)
	if err == nil {
		for _, t := range woken {
			s.publishMailboxEvent(ctx, t.MailboxID, "mail.received", map[string]any{
				"thread_id": t.ID,
				"subject":   t.Subject,
				"snoozed":   true,
			})
			s.notifyMailboxUsers(ctx, t.MailboxID, "Snoozed email returned", t.Subject, "/?thread="+t.ID)
		}
	}
	return nil
}

// ProcessTelnyxWebhook handles inbound email.received and outbound email.* delivery lifecycle events.
func (s *Service) ProcessTelnyxWebhook(ctx context.Context, env *TelnyxWebhookEnvelope) error {
	evType := strings.ToLower(strings.TrimSpace(env.Data.EventType))
	if evType == "" {
		return nil
	}
	if evType == "email.received" {
		return s.ingestInboundTelnyx(ctx, env)
	}
	if strings.HasPrefix(evType, "email.") {
		return s.applyDeliveryEvent(ctx, env)
	}
	return nil
}

func (s *Service) applyDeliveryEvent(ctx context.Context, env *TelnyxWebhookEnvelope) error {
	telnyxID := strings.TrimSpace(env.Data.Payload.ID)
	if telnyxID == "" {
		return nil
	}
	msg, err := s.store.GetMessageByTelnyxID(ctx, telnyxID)
	if err != nil {
		return nil // Unknown or external message; ignore gracefully.
	}
	evType := strings.ToLower(strings.TrimSpace(env.Data.EventType))
	status := strings.TrimPrefix(evType, "email.")
	switch status {
	case "queued", "sent", "delivered", "deferred", "bounced", "failed", "cancelled":
		msg.DeliveryStatus = status
	default:
		return nil
	}
	if env.Data.Payload.ErrorEvidence != nil {
		msg.DeliveryError = strings.TrimSpace(env.Data.Payload.ErrorEvidence.Code + ": " + env.Data.Payload.ErrorEvidence.Message)
	}
	if err := s.store.UpdateMessage(ctx, msg); err != nil {
		return err
	}
	s.publishMailboxEvent(ctx, msg.MailboxID, "mail.status", map[string]any{
		"thread_id":  msg.ThreadID,
		"message_id": msg.ID,
		"status":     msg.DeliveryStatus,
		"error":      msg.DeliveryError,
	})
	return nil
}

func (s *Service) ingestInboundTelnyx(ctx context.Context, env *TelnyxWebhookEnvelope) error {
	p := env.Data.Payload
	fromEmail := strings.ToLower(strings.TrimSpace(p.From.Email))
	fromName := strings.TrimSpace(p.From.Name)

	toList := make([]Address, 0, len(p.To))
	for _, a := range p.To {
		if a.Email != "" {
			toList = append(toList, Address{Email: strings.ToLower(a.Email), Name: a.Name})
		}
	}
	ccList := make([]Address, 0, len(p.Cc))
	for _, a := range p.Cc {
		if a.Email != "" {
			ccList = append(ccList, Address{Email: strings.ToLower(a.Email), Name: a.Name})
		}
	}

	// Resolve target mailbox(es) from To/Cc; fall back to catch-all mailbox.
	var targetMailboxes []*Mailbox
	seenMB := make(map[string]bool)
	for _, rcpt := range append(append([]Address{}, toList...), ccList...) {
		if mb, err := s.store.GetMailboxByAddress(ctx, rcpt.Email); err == nil && !seenMB[mb.ID] {
			seenMB[mb.ID] = true
			targetMailboxes = append(targetMailboxes, mb)
		}
	}
	if len(targetMailboxes) == 0 {
		if ca, err := s.store.GetCatchAllMailbox(ctx); err == nil {
			targetMailboxes = append(targetMailboxes, ca)
		} else {
			// Auto-create a shared catch-all inbox so inbound mail is never silently dropped.
			mb, err := s.store.CreateMailbox(ctx, &Mailbox{
				Address:     "inbox@" + s.emailDomain,
				DisplayName: "Household Inbox",
				IsShared:    true,
				IsCatchAll:  true,
			})
			if err != nil {
				return err
			}
			targetMailboxes = append(targetMailboxes, mb)
		}
	}

	textBody := strings.TrimSpace(p.TextBody)
	if textBody == "" {
		textBody = strings.TrimSpace(p.ReplyText)
	}
	htmlBody := strings.TrimSpace(p.HTMLBody)

	// Fetch offloaded body URLs if Telnyx offloaded large bodies to telnyxstorage.com (SSRF-guarded).
	if textBody == "" && p.TextBodyURL != "" {
		if data, _, err := s.transport.FetchSafeURL(ctx, p.TextBodyURL, 2<<20); err == nil {
			textBody = string(data)
		}
	}
	if htmlBody == "" && p.HTMLBodyURL != "" {
		if data, _, err := s.transport.FetchSafeURL(ctx, p.HTMLBodyURL, 4<<20); err == nil {
			htmlBody = string(data)
		}
	}

	rfcID := strings.TrimSpace(firstNonEmpty(p.MessageIDHeader, p.Headers["Message-ID"], p.Headers["Message-Id"], p.MessageID, p.ID))
	inReplyTo := strings.TrimSpace(firstNonEmpty(p.InReplyTo, p.Headers["In-Reply-To"]))
	refs := p.References
	if len(refs) == 0 && p.Headers["References"] != "" {
		refs = strings.Fields(p.Headers["References"])
	}
	subject := firstNonEmpty(p.Subject, "(no subject)")
	normSubj := NormalizeSubject(subject)
	sanitized, hasRemote := SanitizeEmailHTML(htmlBody, false)
	snippet := MakeSnippet(textBody, htmlBody, 140)
	now := time.Now().UTC()

	// Process inbound attachments into pkg/media when present.
	var storedAtts []Attachment
	for _, a := range p.Attachments {
		att := Attachment{
			Filename:    firstNonEmpty(a.Filename, "attachment"),
			ContentType: firstNonEmpty(a.ContentType, "application/octet-stream"),
			ByteSize:    a.SizeBytes,
			ContentID:   a.ContentID,
			Disposition: firstNonEmpty(a.Disposition, "attachment"),
			ExternalURL: a.URL,
		}
		if s.mediaStore != nil {
			var rawBytes []byte
			if a.Content != "" {
				rawBytes, _ = base64.StdEncoding.DecodeString(a.Content)
			} else if a.URL != "" && IsAllowedTelnyxBodyHost(a.URL) {
				rawBytes, _, _ = s.transport.FetchSafeURL(ctx, a.URL, 25<<20)
			}
			if len(rawBytes) > 0 {
				if asset, err := s.mediaStore.SaveContext(ctx, "inbound", bytes.NewReader(rawBytes)); err == nil {
					att.MediaAssetID = asset.ID
					att.ByteSize = asset.ByteSize
				}
			}
		}
		storedAtts = append(storedAtts, att)
	}

	rules, _ := s.store.ListAllEnabledFilterRules(ctx)

	for _, mb := range targetMailboxes {
		// Deduplicate webhook retries by RFC Message-ID or Telnyx message ID.
		if rfcID != "" {
			if _, err := s.store.GetMessageByRFCID(ctx, mb.ID, rfcID); err == nil {
				continue
			}
		}

		thread, err := s.store.FindThreadForInbound(ctx, mb.ID, inReplyTo, refs, normSubj)
		if err != nil {
			thread, err = s.store.CreateThread(ctx, &Thread{
				MailboxID:         mb.ID,
				Subject:           subject,
				NormalizedSubject: normSubj,
				Snippet:           snippet,
				Folder:            "inbox",
				LastMessageAt:     now,
			})
			if err != nil {
				return err
			}
		} else {
			// New inbound reply pops archived/sent/snoozed threads back to Inbox!
			if thread.Folder != "spam" && thread.Folder != "trash" {
				thread.Folder = "inbox"
				thread.SnoozedUntil = nil
				_ = s.store.UpdateThread(ctx, thread)
			}
		}

		msg := &Message{
			ThreadID:        thread.ID,
			MailboxID:       mb.ID,
			Direction:       "inbound",
			RFCMessageID:    rfcID,
			InReplyTo:       inReplyTo,
			ReferencesIDs:   refs,
			TelnyxMessageID: firstNonEmpty(p.ID, p.MessageID),
			FromAddress:     fromEmail,
			FromName:        fromName,
			To:              toList,
			Cc:              ccList,
			ReplyTo:         strings.TrimSpace(p.ReplyTo),
			Subject:         subject,
			TextBody:        textBody,
			HTMLBody:        htmlBody,
			SanitizedHTML:   sanitized,
			HasRemoteImages: hasRemote,
			Snippet:         snippet,
			IsRead:          false,
			DeliveryStatus:  "received",
			ReceivedAt:      &now,
			Attachments:     storedAtts,
		}
		saved, err := s.store.SaveMessage(ctx, msg)
		if err != nil {
			return err
		}

		// Apply matching user filter rules.
		s.applyFilterRules(ctx, mb, thread, saved, rules)

		// Update thread stats & contacts.
		updatedThread, _ := s.store.RecomputeThreadStats(ctx, thread.ID)
		if mb.OwnerUserID != "" {
			_ = s.store.UpsertContact(ctx, mb.OwnerUserID, fromEmail, fromName)
		}

		s.publishMailboxEvent(ctx, mb.ID, "mail.received", map[string]any{
			"thread_id":  thread.ID,
			"message_id": saved.ID,
			"mailbox_id": mb.ID,
			"from":       firstNonEmpty(fromName, fromEmail),
			"subject":    subject,
		})
		if updatedThread != nil && updatedThread.Folder == "inbox" && !saved.IsRead {
			s.notifyMailboxUsers(ctx, mb.ID, firstNonEmpty(fromName, fromEmail), subject+" — "+snippet, "/?thread="+thread.ID)
		}
	}
	return nil
}

func (s *Service) applyFilterRules(ctx context.Context, mb *Mailbox, t *Thread, m *Message, rules []*FilterRule) {
	toJoined := ""
	for _, a := range m.To {
		toJoined += " " + strings.ToLower(a.Email)
	}
	for _, r := range rules {
		if mb.OwnerUserID != "" && r.OwnerUserID != mb.OwnerUserID {
			continue
		}
		if r.MatchFrom != "" && !strings.Contains(strings.ToLower(m.FromAddress+" "+m.FromName), strings.ToLower(r.MatchFrom)) {
			continue
		}
		if r.MatchTo != "" && !strings.Contains(toJoined, strings.ToLower(r.MatchTo)) {
			continue
		}
		if r.MatchSubject != "" && !strings.Contains(strings.ToLower(m.Subject), strings.ToLower(r.MatchSubject)) {
			continue
		}
		if r.MatchText != "" && !strings.Contains(strings.ToLower(m.TextBody), strings.ToLower(r.MatchText)) {
			continue
		}
		// Matched!
		if r.ActionLabelID != "" {
			_ = s.store.SetThreadLabel(ctx, t.ID, r.ActionLabelID, true)
		}
		changedThread := false
		if r.ActionStar {
			t.IsStarred = true
			changedThread = true
		}
		if r.ActionArchive {
			t.Folder = "archive"
			changedThread = true
		}
		if r.ActionFolder != "" {
			t.Folder = r.ActionFolder
			changedThread = true
		}
		if changedThread {
			_ = s.store.UpdateThread(ctx, t)
		}
		if r.ActionMarkRead {
			m.IsRead = true
			_ = s.store.UpdateMessage(ctx, m)
		}
	}
}

func (s *Service) publishMailboxEvent(ctx context.Context, mailboxID, evtType string, data map[string]any) {
	if s.broker == nil {
		return
	}
	userIDs, err := s.store.ListMailboxUserIDs(ctx, mailboxID)
	if err != nil || len(userIDs) == 0 {
		s.broker.Broadcast(sse.Event{Type: evtType, Data: data})
		return
	}
	for _, uid := range userIDs {
		s.broker.Publish(uid, sse.Event{Type: evtType, Data: data})
	}
}

func (s *Service) notifyMailboxUsers(ctx context.Context, mailboxID, title, body, linkURL string) {
	if s.notifySvc == nil {
		return
	}
	userIDs, err := s.store.ListMailboxUserIDs(ctx, mailboxID)
	if err != nil {
		return
	}
	for _, uid := range userIDs {
		s.notifySvc.Send(ctx, notify.Notification{
			UserID:  uid,
			Title:   title,
			Body:    body,
			LinkURL: linkURL,
			Level:   "info",
		})
	}
}
