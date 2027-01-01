package domain

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// SendAttachment is an outbound attachment payload encoded for Telnyx.
type SendAttachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	ContentB64  string `json:"content"`
	Disposition string `json:"disposition,omitempty"`
	ContentID   string `json:"content_id,omitempty"`
}

// OutboundMailRequest holds everything needed to dispatch an email via Telnyx.
type OutboundMailRequest struct {
	IdempotencyKey string
	From           Address
	To             []Address
	Cc             []Address
	Bcc            []Address
	ReplyTo        string
	Subject        string
	TextBody       string
	HTMLBody       string
	Headers        map[string]string
	Attachments    []SendAttachment
	ScheduledAt    *time.Time
}

// MailTransport abstracts outbound email delivery and Telnyx inbox operations.
type MailTransport interface {
	Name() string
	Send(ctx context.Context, req OutboundMailRequest) (externalID string, err error)
	CreateInbox(ctx context.Context, username, domainID string) (inboxID string, err error)
	ListInboxMessages(ctx context.Context, inboxID string, limit int) ([]TelnyxWebhookPayload, error)
	FetchSafeURL(ctx context.Context, rawURL string, maxBytes int64) ([]byte, string, error)
}

// TelnyxClient implements MailTransport against the Telnyx v2 Email API.
type TelnyxClient struct {
	APIKey     string
	PublicKey  string
	DomainID   string
	BaseURL    string
	HTTPClient *http.Client
}

// NewTelnyxClient constructs a Telnyx Email v2 API client.
func NewTelnyxClient(apiKey, publicKey, domainID string) *TelnyxClient {
	return &TelnyxClient{
		APIKey:     strings.TrimSpace(apiKey),
		PublicKey:  strings.TrimSpace(publicKey),
		DomainID:   strings.TrimSpace(domainID),
		BaseURL:    "https://api.telnyx.com",
		HTTPClient: &http.Client{Timeout: 25 * time.Second},
	}
}

func (c *TelnyxClient) Name() string {
	if c.APIKey == "" {
		return "local-log"
	}
	return "telnyx"
}

func (c *TelnyxClient) baseURL() string {
	if strings.TrimSpace(c.BaseURL) != "" {
		return strings.TrimRight(c.BaseURL, "/")
	}
	return "https://api.telnyx.com"
}

func (c *TelnyxClient) client() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 25 * time.Second}
}

// Send dispatches an email via POST /v2/email_messages.
func (c *TelnyxClient) Send(ctx context.Context, req OutboundMailRequest) (string, error) {
	if c.APIKey == "" {
		// Local dev / dry-run fallback when TELNYX_API_KEY is unset.
		return "local_" + randomHex(8), nil
	}
	if req.From.Email == "" || len(req.To) == 0 {
		return "", errors.New("from and at least one to recipient are required")
	}

	payload := map[string]any{
		"from":      telnyxAddrObj(req.From),
		"to":        telnyxAddrList(req.To),
		"subject":   req.Subject,
		"text_body": req.TextBody,
	}
	if len(req.Cc) > 0 {
		payload["cc"] = telnyxAddrList(req.Cc)
	}
	if len(req.Bcc) > 0 {
		payload["bcc"] = telnyxAddrList(req.Bcc)
	}
	if strings.TrimSpace(req.ReplyTo) != "" {
		payload["reply_to"] = strings.TrimSpace(req.ReplyTo)
	}
	if strings.TrimSpace(req.HTMLBody) != "" {
		payload["html_body"] = req.HTMLBody
	}
	if len(req.Headers) > 0 {
		payload["headers"] = req.Headers
	}
	if len(req.Attachments) > 0 {
		payload["attachments"] = req.Attachments
	}
	if req.ScheduledAt != nil && req.ScheduledAt.After(time.Now().UTC().Add(15*time.Second)) {
		payload["scheduled_at"] = req.ScheduledAt.UTC().Format(time.RFC3339)
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal telnyx send payload: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL()+"/v2/email_messages", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.APIKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	// Telnyx Edge caps idempotency-keyed single sends at 8 MB on the wire; omit key for larger attachment sends.
	if req.IdempotencyKey != "" && len(raw) < 7_500_000 {
		httpReq.Header.Set("Idempotency-Key", req.IdempotencyKey)
	}

	resp, err := c.client().Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("telnyx request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("telnyx send failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var out struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(respBody, &out)
	return out.Data.ID, nil
}

// CreateInbox registers an address in Telnyx Email Inboxes (optional when catch-all is enabled).
func (c *TelnyxClient) CreateInbox(ctx context.Context, username, domainID string) (string, error) {
	if c.APIKey == "" {
		return "", nil
	}
	if domainID == "" {
		domainID = c.DomainID
	}
	if domainID == "" || strings.TrimSpace(username) == "" {
		return "", nil
	}
	body, _ := json.Marshal(map[string]string{
		"username":  strings.ToLower(strings.TrimSpace(username)),
		"domain_id": domainID,
	})
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL()+"/v2/email_inboxes", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.APIKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	resp, err := c.client().Do(httpReq)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("telnyx create inbox HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var out struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(respBody, &out)
	return out.Data.ID, nil
}

// ListInboxMessages fetches recent messages from GET /v2/email_inboxes/{inboxID}/messages as a periodic
// self-healing fallback for missed inbound webhooks.
func (c *TelnyxClient) ListInboxMessages(ctx context.Context, inboxID string, limit int) ([]TelnyxWebhookPayload, error) {
	if c.APIKey == "" || strings.TrimSpace(inboxID) == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	endpoint := fmt.Sprintf("%s/v2/email_inboxes/%s/messages?page[size]=%d",
		c.baseURL(), url.PathEscape(strings.TrimSpace(inboxID)), limit)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.APIKey)
	httpReq.Header.Set("Accept", "application/json")
	resp, err := c.client().Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("telnyx list inbox messages failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("telnyx list inbox messages HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var out struct {
		Data []TelnyxWebhookPayload `json:"data"`
	}
	if err := json.Unmarshal(respBody, &out); err != nil {
		return nil, fmt.Errorf("decode telnyx inbox messages: %w", err)
	}
	return out.Data, nil
}

// IsAllowedTelnyxBodyHost strictly restricts offloaded URL fetching to Telnyx-owned HTTPS hosts (SSRF guard).
func IsAllowedTelnyxBodyHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme != "https" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	allowed := []string{"telnyx.com", "telnyxstorage.com"}
	for _, base := range allowed {
		if host == base || strings.HasSuffix(host, "."+base) {
			return true
		}
	}
	return false
}

// FetchSafeURL downloads an offloaded body or attachment strictly from Telnyx-owned HTTPS hosts.
func (c *TelnyxClient) FetchSafeURL(ctx context.Context, rawURL string, maxBytes int64) ([]byte, string, error) {
	if !IsAllowedTelnyxBodyHost(rawURL) {
		return nil, "", fmt.Errorf("refused to fetch non-telnyx host: %s", rawURL)
	}
	if maxBytes <= 0 {
		maxBytes = 10 << 20
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	if c.APIKey != "" && strings.Contains(strings.ToLower(rawURL), "api.telnyx.com") {
		httpReq.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.client().Do(httpReq)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("fetch %s returned HTTP %d", rawURL, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if err != nil {
		return nil, "", err
	}
	return data, resp.Header.Get("Content-Type"), nil
}

// VerifyTelnyxWebhookSignature verifies Ed25519 signature over "{timestamp}|{raw_body}" and enforces a 5-minute replay window.
func VerifyTelnyxWebhookSignature(r *http.Request, rawBody []byte, publicKeyB64 string, now time.Time) bool {
	sigB64 := strings.TrimSpace(r.Header.Get("telnyx-signature-ed25519"))
	tsStr := strings.TrimSpace(r.Header.Get("telnyx-timestamp"))
	if sigB64 == "" || tsStr == "" || strings.TrimSpace(publicKeyB64) == "" {
		return false
	}
	if tsSec, err := strconv.ParseInt(tsStr, 10, 64); err == nil {
		if now.IsZero() {
			now = time.Now().UTC()
		}
		diff := now.Sub(time.Unix(tsSec, 0))
		if diff < -5*time.Minute || diff > 5*time.Minute {
			return false
		}
	}
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(publicKeyB64))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return false
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	signed := make([]byte, 0, len(tsStr)+1+len(rawBody))
	signed = append(signed, tsStr...)
	signed = append(signed, '|')
	signed = append(signed, rawBody...)
	return ed25519.Verify(ed25519.PublicKey(pub), signed, sig)
}

func telnyxAddrObj(a Address) map[string]string {
	m := map[string]string{"email": strings.ToLower(strings.TrimSpace(a.Email))}
	if strings.TrimSpace(a.Name) != "" {
		m["name"] = strings.TrimSpace(a.Name)
	}
	return m
}

func telnyxAddrList(list []Address) []map[string]string {
	out := make([]map[string]string, 0, len(list))
	for _, a := range list {
		if strings.TrimSpace(a.Email) == "" {
			continue
		}
		out = append(out, telnyxAddrObj(a))
	}
	return out
}

// TelnyxAddressOrString unmarshals either "a@b.com" or {"email":"a@b.com","name":"Alice"}.
type TelnyxAddressOrString struct {
	Email string `json:"email"`
	Name  string `json:"name"`
}

func (a *TelnyxAddressOrString) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		parsed := ParseAddress(s)
		a.Email = parsed.Email
		a.Name = parsed.Name
		return nil
	}
	var obj struct {
		Email string `json:"email"`
		Name  string `json:"name"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	a.Email = strings.ToLower(strings.TrimSpace(obj.Email))
	a.Name = strings.TrimSpace(obj.Name)
	return nil
}

// TelnyxAddressList unmarshals either a single address/object or an array of addresses/objects.
type TelnyxAddressList []TelnyxAddressOrString

func (l *TelnyxAddressList) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '[' {
		var arr []TelnyxAddressOrString
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			return err
		}
		*l = arr
		return nil
	}
	var single TelnyxAddressOrString
	if err := json.Unmarshal(trimmed, &single); err != nil {
		return err
	}
	if single.Email != "" {
		*l = []TelnyxAddressOrString{single}
	}
	return nil
}

// TelnyxAttachmentPayload represents an attachment inside a Telnyx webhook or inbox message response.
type TelnyxAttachmentPayload struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	URL         string `json:"url"`
	Content     string `json:"content"`
	Disposition string `json:"disposition"`
	ContentID   string `json:"content_id"`
}

// TelnyxWebhookPayload represents the payload of a Telnyx email event or inbox message listing item.
type TelnyxWebhookPayload struct {
	ID              string                    `json:"id"`
	MessageID       string                    `json:"message_id"`
	MessageIDHeader string                    `json:"message_id_header"`
	InReplyTo       string                    `json:"in_reply_to"`
	References      []string                  `json:"references"`
	InboxID         string                    `json:"inbox_id"`
	Direction       string                    `json:"direction"`
	Status          string                    `json:"status"`
	From            TelnyxAddressOrString     `json:"from"`
	To              TelnyxAddressList         `json:"to"`
	Cc              TelnyxAddressList         `json:"cc"`
	ReplyTo         string                    `json:"reply_to"`
	Subject         string                    `json:"subject"`
	ReplyText       string                    `json:"reply_text"`
	TextBody        string                    `json:"text_body"`
	HTMLBody        string                    `json:"html_body"`
	TextBodyURL     string                    `json:"text_body_url"`
	HTMLBodyURL     string                    `json:"html_body_url"`
	Headers         map[string]string         `json:"headers"`
	Attachments     []TelnyxAttachmentPayload `json:"attachments"`
	ErrorEvidence   *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error_evidence"`
}

// TelnyxWebhookEnvelope parses Telnyx v2 email.received and email.* delivery lifecycle events.
type TelnyxWebhookEnvelope struct {
	Data struct {
		ID                 string               `json:"id"`
		EventType          string               `json:"event_type"`
		CanonicalEventType string               `json:"canonical_event_type"`
		OccurredAt         string               `json:"occurred_at"`
		Payload            TelnyxWebhookPayload `json:"payload"`
	} `json:"data"`
}
