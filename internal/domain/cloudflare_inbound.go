package domain

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// CloudflareInboundAttachment represents a base64-encoded attachment forwarded by the Cloudflare Email Worker.
type CloudflareInboundAttachment struct {
	Filename      string `json:"filename"`
	ContentType   string `json:"content_type"`
	ContentBase64 string `json:"content_base64"`
	ContentID     string `json:"content_id,omitempty"`
	Disposition   string `json:"disposition,omitempty"`
}

// CloudflareInboundPayload is the signed JSON contract POSTed by workers/cf-email-inbound to POST /webhooks/comms/cloudflare.
type CloudflareInboundPayload struct {
	EnvelopeFrom string                        `json:"envelope_from"`
	EnvelopeTo   string                        `json:"envelope_to"`
	FromAddress  string                        `json:"from_address"`
	FromName     string                        `json:"from_name"`
	ToAddresses  []string                      `json:"to_addresses"`
	CcAddresses  []string                      `json:"cc_addresses"`
	ReplyTo      string                        `json:"reply_to"`
	Subject      string                        `json:"subject"`
	MessageID    string                        `json:"message_id"`
	InReplyTo    string                        `json:"in_reply_to"`
	References   []string                      `json:"references"`
	TextBody     string                        `json:"text_body"`
	HTMLBody     string                        `json:"html_body"`
	Attachments  []CloudflareInboundAttachment `json:"attachments"`
}

// ComputeCloudflareEmailSignature computes hex-encoded HMAC-SHA256(secret, timestamp + "." + rawBody).
func ComputeCloudflareEmailSignature(secret, timestamp string, rawBody []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(rawBody)
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyCloudflareEmailSignature verifies X-CF-Email-Timestamp (±5 min replay window) and
// X-CF-Email-Signature (constant-time HMAC-SHA256 over "{timestamp}.{rawBody}").
func VerifyCloudflareEmailSignature(r *http.Request, rawBody []byte, secret string, now time.Time) bool {
	secret = strings.TrimSpace(secret)
	tsStr := strings.TrimSpace(r.Header.Get("X-CF-Email-Timestamp"))
	sigHex := strings.TrimSpace(r.Header.Get("X-CF-Email-Signature"))
	sigHex = strings.TrimPrefix(strings.ToLower(sigHex), "sha256=")
	if secret == "" || tsStr == "" || sigHex == "" {
		return false
	}
	tsSec, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	diff := now.Sub(time.Unix(tsSec, 0))
	if diff < -5*time.Minute || diff > 5*time.Minute {
		return false
	}
	provided, err := hex.DecodeString(sigHex)
	if err != nil || len(provided) != sha256.Size {
		return false
	}
	expectedHex := ComputeCloudflareEmailSignature(secret, tsStr, rawBody)
	expected, err := hex.DecodeString(expectedHex)
	if err != nil {
		return false
	}
	return hmac.Equal(expected, provided)
}

// ProcessCloudflareInbound converts a verified Cloudflare Email Worker payload into the unified inbound
// ingestion pipeline (resolving envelope_to / to_addresses / cc_addresses / catch-all, deduplicating by
// rfc_message_id, saving attachments to pkg/media, applying filter rules, and publishing SSE/push events).
func (s *Service) ProcessCloudflareInbound(ctx context.Context, p *CloudflareInboundPayload) error {
	if p == nil {
		return nil
	}

	fromEmail := strings.ToLower(strings.TrimSpace(firstNonEmpty(p.FromAddress, p.EnvelopeFrom)))
	fromName := strings.TrimSpace(p.FromName)
	if strings.Contains(fromEmail, "<") {
		parsed := ParseAddress(fromEmail)
		fromEmail = parsed.Email
		if fromName == "" {
			fromName = parsed.Name
		}
	}

	parseStrList := func(raw []string) TelnyxAddressList {
		out := make(TelnyxAddressList, 0, len(raw))
		for _, entry := range raw {
			entry = strings.TrimSpace(entry)
			if entry == "" {
				continue
			}
			parsed := ParseAddress(entry)
			if parsed.Email != "" {
				out = append(out, TelnyxAddressOrString{Email: parsed.Email, Name: parsed.Name})
			}
		}
		return out
	}

	toList := parseStrList(p.ToAddresses)
	ccList := parseStrList(p.CcAddresses)

	envTo := ""
	if strings.TrimSpace(p.EnvelopeTo) != "" {
		parsed := ParseAddress(p.EnvelopeTo)
		envTo = strings.ToLower(strings.TrimSpace(parsed.Email))
	}
	if len(toList) == 0 && envTo != "" {
		toList = TelnyxAddressList{{Email: envTo}}
	}

	var atts []TelnyxAttachmentPayload
	for _, a := range p.Attachments {
		var byteSize int64
		if a.ContentBase64 != "" {
			if raw, err := base64.StdEncoding.DecodeString(a.ContentBase64); err == nil {
				byteSize = int64(len(raw))
			} else if raw, err := base64.RawStdEncoding.DecodeString(a.ContentBase64); err == nil {
				byteSize = int64(len(raw))
			}
		}
		atts = append(atts, TelnyxAttachmentPayload{
			Filename:    firstNonEmpty(strings.TrimSpace(a.Filename), "attachment"),
			ContentType: firstNonEmpty(strings.TrimSpace(a.ContentType), "application/octet-stream"),
			SizeBytes:   byteSize,
			Content:     a.ContentBase64,
			ContentID:   strings.TrimSpace(a.ContentID),
			Disposition: firstNonEmpty(strings.TrimSpace(a.Disposition), "attachment"),
		})
	}

	var env TelnyxWebhookEnvelope
	env.Data.EventType = "email.received"
	env.Data.Payload = TelnyxWebhookPayload{
		ID:              firstNonEmpty(strings.TrimSpace(p.MessageID), "cf_"+randomHex(10)),
		MessageIDHeader: strings.TrimSpace(p.MessageID),
		InReplyTo:       strings.TrimSpace(p.InReplyTo),
		References:      p.References,
		Direction:       "inbound",
		From:            TelnyxAddressOrString{Email: fromEmail, Name: fromName},
		To:              toList,
		Cc:              ccList,
		ReplyTo:         strings.TrimSpace(p.ReplyTo),
		Subject:         p.Subject,
		TextBody:        p.TextBody,
		HTMLBody:        p.HTMLBody,
		Attachments:     atts,
	}

	var extraTargets []string
	if envTo != "" {
		extraTargets = append(extraTargets, envTo)
	}
	return s.ingestInbound(ctx, &env, extraTargets...)
}
