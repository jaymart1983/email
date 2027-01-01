package domain

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jaymart1983/homelab-ops/platform/pkg/ai"
	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
	"github.com/jaymart1983/homelab-ops/platform/pkg/config"
	"github.com/jaymart1983/homelab-ops/platform/pkg/mcp"
	"github.com/jaymart1983/homelab-ops/platform/pkg/media"
)

type mockTransport struct {
	mu            sync.Mutex
	sent          []OutboundMailRequest
	inboxMessages map[string][]TelnyxWebhookPayload
	listCalls     int
}

func (m *mockTransport) Name() string { return "mock" }
func (m *mockTransport) Send(_ context.Context, req OutboundMailRequest) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, req)
	return "tx_" + strconv.Itoa(len(m.sent)), nil
}
func (m *mockTransport) CreateInbox(_ context.Context, _, _ string) (string, error) { return "", nil }
func (m *mockTransport) ListInboxMessages(_ context.Context, inboxID string, _ int) ([]TelnyxWebhookPayload, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.listCalls++
	if m.inboxMessages == nil {
		return nil, nil
	}
	return append([]TelnyxWebhookPayload(nil), m.inboxMessages[inboxID]...), nil
}
func (m *mockTransport) FetchSafeURL(_ context.Context, _ string, _ int64) ([]byte, string, error) {
	return nil, "", nil
}

func setupTestEnv(t *testing.T) (*http.ServeMux, *Service, *mockTransport, *auth.User, string, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)

	cfg, err := config.Load(func(k string) (string, bool) {
		m := map[string]string{
			"APP_SLUG":          "email",
			"APP_NAME":          "Email",
			"APP_PUBLIC_ORIGIN": "http://127.0.0.1:8080",
			"APP_SESSION_KEY":   strings.Repeat("k", 32),
			"AUTH_DEV_LOGIN":    "1",
			"TELNYX_PUBLIC_KEY": pubB64,
		}
		v, ok := m[k]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	authStore := auth.NewMemoryStore()
	authSvc := auth.NewService(cfg, authStore, nil)
	mcpSrv := mcp.NewServer(cfg, mcp.NewMemoryStore(), authSvc, authStore)
	mt := &mockTransport{}
	svc := NewService(Options{
		EmailDomain: "example.test",
		Store:       NewMemoryStore(),
		Transport:   mt,
	})
	mux := http.NewServeMux()
	authSvc.RegisterRoutes(mux)
	mcpSrv.RegisterRoutes(mux)
	Register(mux, authSvc, authStore, mcpSrv, svc, pubB64, true)

	user, err := authStore.UpsertUser(context.Background(), &auth.User{
		GoogleSub:   "sub-1",
		Email:       "alice@gmail.com",
		DisplayName: "Alice Martin",
		Role:        "admin",
		Active:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return mux, svc, mt, user, pubB64, priv
}

func TestBootstrapRequiresAuth(t *testing.T) {
	mux, _, _, _, _, _ := setupTestEnv(t)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/mail/bootstrap", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", rec.Code)
	}
}

func TestHTMLSanitizerStripsXSSAndBlocksRemoteImages(t *testing.T) {
	raw := `<p>Hello</p><script>alert(1)</script><img src="https://tracker.evil/pixel.png" onerror="alert(2)"><a href="javascript:alert(3)">bad</a><a href="https://example.com">good</a>`
	san, hasRemote := SanitizeEmailHTML(raw, false)
	if !hasRemote {
		t.Fatal("expected remote image detection")
	}
	if strings.Contains(san, "<script") || strings.Contains(san, "onerror=") || strings.Contains(san, "javascript:") {
		t.Fatalf("sanitizer left dangerous markup: %s", san)
	}
	if !strings.Contains(san, `data-blocked-src="https://tracker.evil/pixel.png"`) {
		t.Fatalf("expected remote image src to be blocked, got: %s", san)
	}
	if !strings.Contains(san, `target="_blank"`) || !strings.Contains(san, `rel="noopener noreferrer"`) {
		t.Fatalf("expected safe external link attributes, got: %s", san)
	}
}

func TestTelnyxInboundWebhookVerificationThreadingAndRules(t *testing.T) {
	mux, svc, _, user, _, priv := setupTestEnv(t)
	ctx := context.Background()

	// Provision default mailbox alice@example.test
	mbs, err := svc.EnsureUserMailbox(ctx, user)
	if err != nil || len(mbs) != 1 || mbs[0].Address != "alice@example.test" {
		t.Fatalf("unexpected mailboxes: %+v err=%v", mbs, err)
	}

	// Create a label and filter rule for receipts
	lbl, err := svc.store.CreateLabel(ctx, &Label{OwnerUserID: user.ID, Name: "Receipts", Color: "#047857"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.store.CreateFilterRule(ctx, &FilterRule{
		OwnerUserID:   user.ID,
		Name:          "Tag invoices",
		MatchSubject:  "Invoice",
		ActionLabelID: lbl.ID,
		ActionStar:    true,
		Enabled:       true,
	}); err != nil {
		t.Fatal(err)
	}

	// Signed inbound email webhook
	payload := map[string]any{
		"data": map[string]any{
			"event_type": "email.received",
			"payload": map[string]any{
				"id":                "in-1",
				"message_id_header": "<msg-1@vendor.test>",
				"from":              map[string]string{"email": "billing@vendor.test", "name": "Vendor Billing"},
				"to":                []map[string]string{{"email": "alice@example.test"}},
				"subject":           "Invoice #1042",
				"text_body":         "Your invoice is ready.",
			},
		},
	}
	raw, _ := json.Marshal(payload)
	ts := strconv.FormatInt(time.Now().UTC().Unix(), 10)
	sig := ed25519.Sign(priv, append([]byte(ts+"|"), raw...))

	req := httptest.NewRequest(http.MethodPost, "/webhooks/comms/email", bytes.NewReader(raw))
	req.Header.Set("telnyx-timestamp", ts)
	req.Header.Set("telnyx-signature-ed25519", base64.StdEncoding.EncodeToString(sig))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid signed webhook, got %d: %s", rec.Code, rec.Body.String())
	}

	// Bad signature must be rejected with 401
	reqBad := httptest.NewRequest(http.MethodPost, "/webhooks/comms/email", bytes.NewReader(raw))
	reqBad.Header.Set("telnyx-timestamp", ts)
	reqBad.Header.Set("telnyx-signature-ed25519", base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize)))
	recBad := httptest.NewRecorder()
	mux.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad signature, got %d", recBad.Code)
	}

	// Verify thread exists, starred & labeled by filter rule
	threads, err := svc.store.ListThreads(ctx, ThreadListFilter{UserID: user.ID, Folder: "inbox"})
	if err != nil || len(threads) != 1 {
		t.Fatalf("expected 1 thread, got %d err=%v", len(threads), err)
	}
	if !threads[0].IsStarred || len(threads[0].LabelIDs) != 1 || threads[0].LabelIDs[0] != lbl.ID {
		t.Fatalf("filter rule did not apply: %+v", threads[0])
	}

	// Send a reply in-thread with Undo-Send, undo it, then send immediately
	msg, _, err := svc.ComposeOrSend(ctx, user, ComposeRequest{
		ThreadID:        threads[0].ID,
		To:              []Address{{Email: "billing@vendor.test"}},
		Subject:         "Re: Invoice #1042",
		TextBody:        "Hold on!",
		UndoDelaySecond: 10,
	})
	if err != nil || msg.DeliveryStatus != "pending_undo" {
		t.Fatalf("expected pending_undo, got %+v err=%v", msg, err)
	}
	undone, err := svc.UndoSend(ctx, user, msg.ID)
	if err != nil || !undone.IsDraft || undone.DeliveryStatus != "draft" {
		t.Fatalf("expected draft after undo, got %+v err=%v", undone, err)
	}

	// Now send without delay and verify Telnyx delivery webhook updates status
	sentMsg, _, err := svc.ComposeOrSend(ctx, user, ComposeRequest{
		DraftID:  undone.ID,
		ThreadID: threads[0].ID,
		To:       []Address{{Email: "billing@vendor.test"}},
		Subject:  "Re: Invoice #1042",
		TextBody: "Paid, thank you!",
	})
	if err != nil || sentMsg.DeliveryStatus != "sent" || sentMsg.TelnyxMessageID != "tx_1" {
		t.Fatalf("expected sent message tx_1, got %+v err=%v", sentMsg, err)
	}

	// Deliver status webhook
	delivPayload := map[string]any{
		"data": map[string]any{
			"event_type": "email.delivered",
			"payload": map[string]any{
				"id":     "tx_1",
				"status": "delivered",
			},
		},
	}
	delivRaw, _ := json.Marshal(delivPayload)
	delivSig := ed25519.Sign(priv, append([]byte(ts+"|"), delivRaw...))
	reqDeliv := httptest.NewRequest(http.MethodPost, "/webhooks/comms/email", bytes.NewReader(delivRaw))
	reqDeliv.Header.Set("telnyx-timestamp", ts)
	reqDeliv.Header.Set("telnyx-signature-ed25519", base64.StdEncoding.EncodeToString(delivSig))
	recDeliv := httptest.NewRecorder()
	mux.ServeHTTP(recDeliv, reqDeliv)
	if recDeliv.Code != http.StatusOK {
		t.Fatalf("expected 200 for delivery webhook, got %d", recDeliv.Code)
	}
	refreshed, _ := svc.store.GetMessage(ctx, sentMsg.ID)
	if refreshed.DeliveryStatus != "delivered" {
		t.Fatalf("expected delivered status, got %q", refreshed.DeliveryStatus)
	}
}

func TestSnoozeWakeupAndSSRFGuard(t *testing.T) {
	_, svc, _, user, _, _ := setupTestEnv(t)
	ctx := context.Background()
	_, _ = svc.EnsureUserMailbox(ctx, user)

	_, thread, err := svc.ComposeOrSend(ctx, user, ComposeRequest{
		To:       []Address{{Email: "friend@example.org"}},
		Subject:  "Dinner Friday?",
		TextBody: "Let's meet at 7pm.",
	})
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().UTC().Add(-1 * time.Minute)
	if _, err := svc.UpdateThreadAction(ctx, user, thread.ID, UpdateThreadRequest{SnoozedUntil: &past}); err != nil {
		t.Fatal(err)
	}
	if err := svc.ProcessBackgroundTicks(ctx); err != nil {
		t.Fatal(err)
	}
	detail, err := svc.store.GetThread(ctx, thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Thread.Folder != "inbox" || detail.Thread.SnoozedUntil != nil || detail.Thread.UnreadCount == 0 {
		t.Fatalf("expected snoozed thread to wake in inbox unread, got %+v", detail.Thread)
	}

	if !IsAllowedTelnyxBodyHost("https://cdn.telnyxstorage.com/obj/123") {
		t.Fatal("expected telnyxstorage.com to be allowed")
	}
	if IsAllowedTelnyxBodyHost("http://169.254.169.254/latest/meta-data") || IsAllowedTelnyxBodyHost("https://evil-telnyx.com/x") {
		t.Fatal("expected SSRF host to be rejected")
	}
}

type stubTurnstileVerifier struct {
	expectedToken string
}

func (s stubTurnstileVerifier) Verify(_ context.Context, token, _ string) error {
	if token == "" || token != s.expectedToken {
		return auth.ErrTurnstileFailed
	}
	return nil
}

func TestSSOHandoffDirectVisitAndTurnstileMCPExemptions(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)

	trustedIssuer := "https://hub.example.test"
	hubSigner, err := auth.NewSSOSigner(trustedIssuer, []byte(strings.Repeat("h", 32)))
	if err != nil {
		t.Fatal(err)
	}
	jwksServer := httptest.NewServer(http.HandlerFunc(hubSigner.HandleJWKS))
	defer jwksServer.Close()

	cfg, err := config.Load(func(k string) (string, bool) {
		m := map[string]string{
			"APP_SLUG":                 "email",
			"APP_NAME":                 "Email",
			"APP_PUBLIC_ORIGIN":        "https://email.example.test",
			"APP_SESSION_KEY":          strings.Repeat("e", 32),
			"GOOGLE_CLIENT_ID":         "test-google-client-id",
			"GOOGLE_CLIENT_SECRET":     "test-google-client-secret",
			"AUTH_ALLOWED_EMAILS":      "alice@example.test",
			"AUTH_ADMIN_EMAILS":        "alice@example.test",
			"AUTH_SSO_TRUSTED_ISSUERS": trustedIssuer,
			"AUTH_SSO_APPS":            "hub=https://hub.example.test|Hub,email=https://email.example.test|Email",
			"AUTH_SSO_ISSUER_ENABLED":  "1",
			"TURNSTILE_SITE_KEY":       "0x-test-site-key",
			"TURNSTILE_SECRET_KEY":     "0x-test-secret-key",
			"TELNYX_PUBLIC_KEY":        pubB64,
		}
		v, ok := m[k]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}

	authStore := auth.NewMemoryStore()
	authSvc := auth.NewService(cfg, authStore, nil)
	authSvc.SSOVerifier().SetIssuerJWKSURL(trustedIssuer, jwksServer.URL)
	authSvc.SSOVerifier().SetHTTPClient(jwksServer.Client())
	authSvc.SetTurnstileVerifier(stubTurnstileVerifier{expectedToken: "valid-cf-token"})

	mcpSrv := mcp.NewServer(cfg, mcp.NewMemoryStore(), authSvc, authStore)
	svc := NewService(Options{
		EmailDomain: "example.test",
		Store:       NewMemoryStore(),
		Transport:   &mockTransport{},
	})
	mux := http.NewServeMux()
	authSvc.RegisterRoutes(mux)
	mcpSrv.RegisterRoutes(mux)
	Register(mux, authSvc, authStore, mcpSrv, svc, pubB64, false)

	// 1. Direct unauthenticated visit: /api/me returns authenticated=false + Turnstile config, /api/mail/bootstrap is 401.
	meRec := httptest.NewRecorder()
	mux.ServeHTTP(meRec, httptest.NewRequest(http.MethodGet, "/api/me", nil))
	if meRec.Code != http.StatusOK {
		t.Fatalf("GET /api/me status = %d", meRec.Code)
	}
	var meAnon struct {
		Authenticated    bool   `json:"authenticated"`
		AppSlug          string `json:"app_slug"`
		TurnstileEnabled bool   `json:"turnstile_enabled"`
		TurnstileSiteKey string `json:"turnstile_site_key"`
		SSOEnabled       bool   `json:"sso_enabled"`
	}
	if err := json.Unmarshal(meRec.Body.Bytes(), &meAnon); err != nil {
		t.Fatal(err)
	}
	if meAnon.Authenticated || !meAnon.TurnstileEnabled || meAnon.TurnstileSiteKey != "0x-test-site-key" || !meAnon.SSOEnabled {
		t.Fatalf("unexpected direct-visit /api/me payload: %+v", meAnon)
	}

	cfgRec := httptest.NewRecorder()
	mux.ServeHTTP(cfgRec, httptest.NewRequest(http.MethodGet, "/auth/config", nil))
	if cfgRec.Code != http.StatusOK || !strings.Contains(cfgRec.Body.String(), "0x-test-site-key") {
		t.Fatalf("unexpected /auth/config response: %d %s", cfgRec.Code, cfgRec.Body.String())
	}

	// 2. Turnstile enforced on /auth/google/start:
	//    - Interactive GET without token redirects back to SignInCard (/?next=...) to solve Turnstile first.
	//    - POST without token (or with invalid token) fails closed with 403.
	//    - Unauthenticated MCP /authorize redirects cleanly to /?next=... (Turnstile-safe).
	startGetNoTok := httptest.NewRecorder()
	mux.ServeHTTP(startGetNoTok, httptest.NewRequest(http.MethodGet, "/auth/google/start?next=/settings", nil))
	if startGetNoTok.Code != http.StatusFound || startGetNoTok.Header().Get("Location") != "/?next=%2Fsettings" {
		t.Fatalf("expected 302 -> /?next=%%2Fsettings on GET /auth/google/start without turnstile token, got %d loc=%q", startGetNoTok.Code, startGetNoTok.Header().Get("Location"))
	}

	startPostNoTok := httptest.NewRecorder()
	postNoTokReq := httptest.NewRequest(http.MethodPost, "/auth/google/start", strings.NewReader("next=%2Fsettings"))
	postNoTokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(startPostNoTok, postNoTokReq)
	if startPostNoTok.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on POST /auth/google/start without turnstile token, got %d", startPostNoTok.Code)
	}

	authzRec := httptest.NewRecorder()
	mux.ServeHTTP(authzRec, httptest.NewRequest(http.MethodGet, "/authorize?client_id=test&redirect_uri=https%3A%2F%2Fclient.example.test%2Fcb&response_type=code", nil))
	if authzRec.Code != http.StatusFound || !strings.HasPrefix(authzRec.Header().Get("Location"), "/?next=%2Fauthorize") {
		t.Fatalf("expected Turnstile-safe 302 -> /?next=%%2Fauthorize... on unauthenticated /authorize, got %d loc=%q", authzRec.Code, authzRec.Header().Get("Location"))
	}

	form := url.Values{
		"next":                  {"/settings"},
		"cf-turnstile-response": {"valid-cf-token"},
	}
	startReq := httptest.NewRequest(http.MethodPost, "/auth/google/start", strings.NewReader(form.Encode()))
	startReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	startOK := httptest.NewRecorder()
	mux.ServeHTTP(startOK, startReq)
	if startOK.Code != http.StatusFound || !strings.Contains(startOK.Header().Get("Location"), "accounts.google.com") {
		t.Fatalf("expected 302 redirect to Google OIDC with valid turnstile token, got %d loc=%q", startOK.Code, startOK.Header().Get("Location"))
	}

	// 3. Machine / OAuth / MCP / JWKS / Telnyx webhook routes remain completely exempt from Turnstile.
	for _, path := range []string{
		"/.well-known/oauth-protected-resource/mcp",
		"/.well-known/oauth-authorization-server",
		"/.well-known/jwks.json",
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 on %s without turnstile, got %d", path, rec.Code)
		}
	}

	regBody := `{"client_name":"Test MCP Client","redirect_uris":["https://client.example.test/cb"],"grant_types":["authorization_code"],"response_types":["code"],"token_endpoint_auth_method":"none"}`
	regReq := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(regBody))
	regReq.Header.Set("Content-Type", "application/json")
	regRec := httptest.NewRecorder()
	mux.ServeHTTP(regRec, regReq)
	if regRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 on /register without turnstile, got %d: %s", regRec.Code, regRec.Body.String())
	}

	tokReq := httptest.NewRequest(http.MethodPost, "/token", strings.NewReader("grant_type=authorization_code"))
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokRec := httptest.NewRecorder()
	mux.ServeHTTP(tokRec, tokReq)
	if tokRec.Code == http.StatusForbidden {
		t.Fatalf("expected /token to bypass turnstile (not 403), got %d", tokRec.Code)
	}

	mcpReq := httptest.NewRequest(http.MethodPost, "https://email.example.test/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	mcpReq.Header.Set("Content-Type", "application/json")
	mcpRec := httptest.NewRecorder()
	mux.ServeHTTP(mcpRec, mcpReq)
	if mcpRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 bearer challenge on /mcp (not 403 turnstile), got %d", mcpRec.Code)
	}

	// Telnyx webhook also exempt from Turnstile.
	whRaw := []byte(`{"data":{"event_type":"email.delivered","payload":{"id":"unknown-id"}}}`)
	ts := strconv.FormatInt(time.Now().UTC().Unix(), 10)
	whSig := ed25519.Sign(priv, append([]byte(ts+"|"), whRaw...))
	whReq := httptest.NewRequest(http.MethodPost, "/webhooks/comms/email", bytes.NewReader(whRaw))
	whReq.Header.Set("telnyx-timestamp", ts)
	whReq.Header.Set("telnyx-signature-ed25519", base64.StdEncoding.EncodeToString(whSig))
	whRec := httptest.NewRecorder()
	mux.ServeHTTP(whRec, whReq)
	if whRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on signed /webhooks/comms/email without turnstile, got %d", whRec.Code)
	}

	// 4. SSO Handoff from trusted issuer logs in seamlessly, sets session cookie, and rejects replay / untrusted / denied.
	handoffJWT, err := hubSigner.MintHandoffToken("https://email.example.test", "google-sub-alice", "alice@example.test", "Alice Example", 45*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	handoffRec := httptest.NewRecorder()
	mux.ServeHTTP(handoffRec, httptest.NewRequest(http.MethodGet, "/auth/sso/handoff?token="+url.QueryEscape(handoffJWT)+"&next=%2Fsettings", nil))
	if handoffRec.Code != http.StatusSeeOther || handoffRec.Header().Get("Location") != "/settings" {
		t.Fatalf("expected 303 -> /settings on valid SSO handoff, got %d loc=%q body=%q", handoffRec.Code, handoffRec.Header().Get("Location"), handoffRec.Body.String())
	}
	var sessionCookie *http.Cookie
	for _, c := range handoffRec.Result().Cookies() {
		if c.Name == cfg.SessionCookieName() {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" {
		t.Fatalf("expected session cookie %q after SSO handoff", cfg.SessionCookieName())
	}

	// Session cookie authenticates /api/me (with sso_apps) and /api/mail/bootstrap.
	meAuthReq := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	meAuthReq.AddCookie(sessionCookie)
	meAuthRec := httptest.NewRecorder()
	mux.ServeHTTP(meAuthRec, meAuthReq)
	if meAuthRec.Code != http.StatusOK || !strings.Contains(meAuthRec.Body.String(), `"authenticated":true`) || !strings.Contains(meAuthRec.Body.String(), `"https://hub.example.test"`) {
		t.Fatalf("expected authenticated /api/me with sso_apps, got %d %s", meAuthRec.Code, meAuthRec.Body.String())
	}

	bootReq := httptest.NewRequest(http.MethodGet, "/api/mail/bootstrap", nil)
	bootReq.AddCookie(sessionCookie)
	bootRec := httptest.NewRecorder()
	mux.ServeHTTP(bootRec, bootReq)
	if bootRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/mail/bootstrap after SSO handoff, got %d: %s", bootRec.Code, bootRec.Body.String())
	}

	// Outbound /auth/sso/launch mints handoff back to Hub.
	launchReq := httptest.NewRequest(http.MethodGet, "/auth/sso/launch?app=hub&next=%2F", nil)
	launchReq.AddCookie(sessionCookie)
	launchRec := httptest.NewRecorder()
	mux.ServeHTTP(launchRec, launchReq)
	if launchRec.Code != http.StatusFound || !strings.HasPrefix(launchRec.Header().Get("Location"), "https://hub.example.test/auth/sso/handoff?") {
		t.Fatalf("expected 302 to hub /auth/sso/handoff, got %d loc=%q", launchRec.Code, launchRec.Header().Get("Location"))
	}

	// Single-use JTI replay must fail with 401.
	replayRec := httptest.NewRecorder()
	mux.ServeHTTP(replayRec, httptest.NewRequest(http.MethodGet, "/auth/sso/handoff?token="+url.QueryEscape(handoffJWT), nil))
	if replayRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on replayed SSO handoff JWT, got %d", replayRec.Code)
	}

	// Non-allowlisted email from trusted issuer must fail with 403.
	deniedJWT, err := hubSigner.MintHandoffToken("https://email.example.test", "google-sub-mallory", "mallory@example.test", "Mallory", 45*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	deniedRec := httptest.NewRecorder()
	mux.ServeHTTP(deniedRec, httptest.NewRequest(http.MethodGet, "/auth/sso/handoff?token="+url.QueryEscape(deniedJWT), nil))
	if deniedRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-allowlisted user in SSO handoff, got %d", deniedRec.Code)
	}

	// Untrusted issuer must fail with 401.
	rogueSigner, err := auth.NewSSOSigner("https://rogue.example.test", []byte(strings.Repeat("r", 32)))
	if err != nil {
		t.Fatal(err)
	}
	rogueJWT, err := rogueSigner.MintHandoffToken("https://email.example.test", "google-sub-alice", "alice@example.test", "Alice Example", 45*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	rogueRec := httptest.NewRecorder()
	mux.ServeHTTP(rogueRec, httptest.NewRequest(http.MethodGet, "/auth/sso/handoff?token="+url.QueryEscape(rogueJWT), nil))
	if rogueRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for untrusted issuer SSO handoff, got %d", rogueRec.Code)
	}
}

func TestProfileAvatarAndDefaultRoleBootstrap(t *testing.T) {
	cfg, err := config.Load(func(k string) (string, bool) {
		m := map[string]string{
			"APP_SLUG":            "email",
			"APP_NAME":            "Email",
			"APP_PUBLIC_ORIGIN":   "https://email.example.test",
			"APP_SESSION_KEY":     strings.Repeat("p", 32),
			"GOOGLE_CLIENT_ID":    "test-google-client-id",
			"GOOGLE_CLIENT_SECRET": "test-google-client-secret",
			"AUTH_ALLOWED_EMAILS": "first@example.test,second@example.test",
			"AUTH_DEFAULT_ROLE":   "member",
			"AUTH_PROFILE_FIELDS": "about_me,phone,address",
		}
		v, ok := m[k]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}

	authStore := auth.NewMemoryStore()
	authSvc := auth.NewService(cfg, authStore, nil)
	mux := http.NewServeMux()
	authSvc.RegisterRoutes(mux)

	// First user atomically bootstraps as admin; subsequent non-admin user gets AUTH_DEFAULT_ROLE (member).
	firstUser, err := authSvc.ResolveFederatedUser(context.Background(), "sub-first", "first@example.test", "First User")
	if err != nil || firstUser.Role != "admin" {
		t.Fatalf("expected first user to bootstrap as admin, got user=%+v err=%v", firstUser, err)
	}
	secondUser, err := authSvc.ResolveFederatedUser(context.Background(), "sub-second", "second@example.test", "Second User")
	if err != nil || secondUser.Role != "member" {
		t.Fatalf("expected second user to receive default role member, got user=%+v err=%v", secondUser, err)
	}

	// Authenticate via SSO handoff from a trusted issuer to obtain a real session cookie.
	trustedIssuer := "https://hub.example.test"
	signer, err := auth.NewSSOSigner(trustedIssuer, []byte(strings.Repeat("s", 32)))
	if err != nil {
		t.Fatal(err)
	}
	jwksSrv := httptest.NewServer(http.HandlerFunc(signer.HandleJWKS))
	defer jwksSrv.Close()
	verifier := auth.NewSSOVerifier(cfg.PublicOrigin, []string{trustedIssuer}, auth.NewMemoryJTIStore(), jwksSrv.Client())
	verifier.SetIssuerJWKSURL(trustedIssuer, jwksSrv.URL)
	authSvc.SetSSOVerifier(verifier)

	tok, err := signer.MintHandoffToken(cfg.PublicOrigin, "sub-second", "second@example.test", "Second User", 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	hRec := httptest.NewRecorder()
	mux.ServeHTTP(hRec, httptest.NewRequest(http.MethodGet, "/auth/sso/handoff?token="+url.QueryEscape(tok), nil))
	if hRec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on SSO handoff, got %d", hRec.Code)
	}
	var sessCookie *http.Cookie
	for _, c := range hRec.Result().Cookies() {
		if c.Name == cfg.SessionCookieName() {
			sessCookie = c
			break
		}
	}
	if sessCookie == nil {
		t.Fatal("missing session cookie")
	}

	// PATCH /api/me/profile rejects disabled fields fail-closed (400 profile_field_disabled).
	badPatchReq := httptest.NewRequest(http.MethodPatch, "/api/me/profile", strings.NewReader(`{"timezone":"UTC"}`))
	badPatchReq.Header.Set("Content-Type", "application/json")
	badPatchReq.AddCookie(sessCookie)
	badPatchRec := httptest.NewRecorder()
	mux.ServeHTTP(badPatchRec, badPatchReq)
	if badPatchRec.Code != http.StatusBadRequest || !strings.Contains(badPatchRec.Body.String(), "profile_field_disabled") {
		t.Fatalf("expected 400 profile_field_disabled for disabled timezone field, got %d body=%s", badPatchRec.Code, badPatchRec.Body.String())
	}

	// PATCH /api/me/profile updates display_name + enabled fields.
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/me/profile", strings.NewReader(`{"display_name":"Updated Member","about_me":"Hello","phone":"555-0100","address":"123 Main St"}`))
	patchReq.Header.Set("Content-Type", "application/json")
	patchReq.AddCookie(sessCookie)
	patchRec := httptest.NewRecorder()
	mux.ServeHTTP(patchRec, patchReq)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/me/profile status = %d body=%s", patchRec.Code, patchRec.Body.String())
	}
	if !strings.Contains(patchRec.Body.String(), `"Updated Member"`) || !strings.Contains(patchRec.Body.String(), `"555-0100"`) {
		t.Fatalf("unexpected profile response: %s", patchRec.Body.String())
	}

	// POST /api/me/avatar uploads valid PNG and GET /api/users/{id}/avatar serves it.
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 29, G: 78, B: 216, A: 255})
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("avatar", "avatar.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(pngBuf.Bytes())
	_ = mw.Close()

	upReq := httptest.NewRequest(http.MethodPost, "/api/me/avatar", &body)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upReq.AddCookie(sessCookie)
	upRec := httptest.NewRecorder()
	mux.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusOK || !strings.Contains(upRec.Body.String(), "/api/users/"+secondUser.ID+"/avatar") {
		t.Fatalf("POST /api/me/avatar status = %d body=%s", upRec.Code, upRec.Body.String())
	}

	getAvReq := httptest.NewRequest(http.MethodGet, "/api/users/"+secondUser.ID+"/avatar", nil)
	getAvReq.AddCookie(sessCookie)
	getAvRec := httptest.NewRecorder()
	mux.ServeHTTP(getAvRec, getAvReq)
	if getAvRec.Code != http.StatusOK || getAvRec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("GET avatar status=%d ct=%q", getAvRec.Code, getAvRec.Header().Get("Content-Type"))
	}

	delAvReq := httptest.NewRequest(http.MethodDelete, "/api/me/avatar", nil)
	delAvReq.AddCookie(sessCookie)
	delAvRec := httptest.NewRecorder()
	mux.ServeHTTP(delAvRec, delAvReq)
	if delAvRec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/me/avatar status=%d body=%s", delAvRec.Code, delAvRec.Body.String())
	}
}

func TestPasskeyTOTPAndInviteAuthConfig(t *testing.T) {
	cfg, err := config.Load(func(k string) (string, bool) {
		m := map[string]string{
			"APP_SLUG":                 "email",
			"APP_NAME":                 "Email",
			"APP_PUBLIC_ORIGIN":        "https://email.example.test",
			"APP_SESSION_KEY":          strings.Repeat("v", 32),
			"GOOGLE_CLIENT_ID":         "test-google-client-id",
			"GOOGLE_CLIENT_SECRET":     "test-google-client-secret",
			"AUTH_ALLOWED_EMAILS":      "admin@example.test,member@example.test",
			"AUTH_ADMIN_EMAILS":        "admin@example.test",
			"AUTH_ALLOW_PUBLIC_SIGNUP": "false",
			"AUTH_PASSWORD_ENABLED":    "false",
			"AUTH_PASSKEY_ENABLED":     "true",
			"AUTH_EMAIL_OTP_ENABLED":   "true",
			"AUTH_SMS_OTP_ENABLED":     "false",
			"AUTH_TOTP_ENABLED":        "true",
		}
		v, ok := m[k]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}

	authStore := auth.NewMemoryStore()
	authSvc := auth.NewService(cfg, authStore, nil)
	var sentInviteTo, sentInviteBody string
	authSvc.SetEmailSender(func(_ context.Context, to, _, body string) error {
		sentInviteTo = to
		sentInviteBody = body
		return nil
	})
	mux := http.NewServeMux()
	authSvc.RegisterRoutes(mux)

	// 1. /auth/config advertises passkey + email OTP + TOTP enabled while keeping public signup & password auth disabled.
	cfgRec := httptest.NewRecorder()
	mux.ServeHTTP(cfgRec, httptest.NewRequest(http.MethodGet, "/auth/config", nil))
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("GET /auth/config status=%d", cfgRec.Code)
	}
	var ac struct {
		PasskeyEnabled      bool `json:"passkey_enabled"`
		EmailOTPEnabled     bool `json:"email_otp_enabled"`
		TOTPEnabled         bool `json:"totp_enabled"`
		SMSOTPEnabled       bool `json:"sms_otp_enabled"`
		AllowPublicSignup   bool `json:"allow_public_signup"`
		PasswordAuthEnabled bool `json:"password_auth_enabled"`
	}
	if err := json.Unmarshal(cfgRec.Body.Bytes(), &ac); err != nil {
		t.Fatal(err)
	}
	if !ac.PasskeyEnabled || !ac.EmailOTPEnabled || !ac.TOTPEnabled || ac.SMSOTPEnabled || ac.AllowPublicSignup || ac.PasswordAuthEnabled {
		t.Fatalf("unexpected /auth/config flags: %+v", ac)
	}

	// 2. Discoverable WebAuthn passkey login begin succeeds cleanly.
	pkBegin := httptest.NewRecorder()
	mux.ServeHTTP(pkBegin, httptest.NewRequest(http.MethodPost, "/auth/passkey/login/begin", nil))
	if pkBegin.Code != http.StatusOK || !strings.Contains(pkBegin.Body.String(), `"challenge_id"`) {
		t.Fatalf("POST /auth/passkey/login/begin status=%d body=%s", pkBegin.Code, pkBegin.Body.String())
	}

	// 3. Authenticate admin via trusted SSO handoff, then verify TOTP enrollment (SVG QR) + admin invite endpoint.
	trustedIssuer := "https://hub.example.test"
	signer, err := auth.NewSSOSigner(trustedIssuer, []byte(strings.Repeat("a", 32)))
	if err != nil {
		t.Fatal(err)
	}
	jwksSrv := httptest.NewServer(http.HandlerFunc(signer.HandleJWKS))
	defer jwksSrv.Close()
	verifier := auth.NewSSOVerifier(cfg.PublicOrigin, []string{trustedIssuer}, auth.NewMemoryJTIStore(), jwksSrv.Client())
	verifier.SetIssuerJWKSURL(trustedIssuer, jwksSrv.URL)
	authSvc.SetSSOVerifier(verifier)

	tok, err := signer.MintHandoffToken(cfg.PublicOrigin, "sub-admin", "admin@example.test", "Admin", 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	hRec := httptest.NewRecorder()
	mux.ServeHTTP(hRec, httptest.NewRequest(http.MethodGet, "/auth/sso/handoff?token="+url.QueryEscape(tok), nil))
	if hRec.Code != http.StatusSeeOther {
		t.Fatalf("SSO handoff status=%d", hRec.Code)
	}
	var adminCookie *http.Cookie
	for _, c := range hRec.Result().Cookies() {
		if c.Name == cfg.SessionCookieName() {
			adminCookie = c
			break
		}
	}
	if adminCookie == nil {
		t.Fatal("missing admin session cookie")
	}

	totpReq := httptest.NewRequest(http.MethodPost, "/api/me/totp/begin", nil)
	totpReq.AddCookie(adminCookie)
	totpRec := httptest.NewRecorder()
	mux.ServeHTTP(totpRec, totpReq)
	var totpResp struct {
		QRSVG      string `json:"qr_svg"`
		OTPAuthURI string `json:"otpauth_uri"`
	}
	if totpRec.Code != http.StatusOK || json.Unmarshal(totpRec.Body.Bytes(), &totpResp) != nil || !strings.HasPrefix(totpResp.QRSVG, "<svg") || !strings.HasPrefix(totpResp.OTPAuthURI, "otpauth://totp/") {
		t.Fatalf("POST /api/me/totp/begin status=%d body=%s", totpRec.Code, totpRec.Body.String())
	}

	invReq := httptest.NewRequest(http.MethodPost, "/api/auth/invite", strings.NewReader(`{"email":"member@example.test"}`))
	invReq.Header.Set("Content-Type", "application/json")
	invReq.AddCookie(adminCookie)
	invRec := httptest.NewRecorder()
	mux.ServeHTTP(invRec, invReq)
	if invRec.Code != http.StatusOK || sentInviteTo != "member@example.test" || !strings.Contains(sentInviteBody, "https://email.example.test/?auth_action=invite") {
		t.Fatalf("POST /api/auth/invite status=%d to=%q body=%s emailBody=%q", invRec.Code, sentInviteTo, invRec.Body.String(), sentInviteBody)
	}
}

func TestPerUserIsolationOnboardingPreAssignAndSharedPermissions(t *testing.T) {
	ctx := context.Background()
	cfg, err := config.Load(func(k string) (string, bool) {
		m := map[string]string{
			"APP_SLUG":            "email",
			"APP_NAME":            "Email",
			"APP_PUBLIC_ORIGIN":    "https://email.example.test",
			"APP_SESSION_KEY":      strings.Repeat("p", 32),
			"GOOGLE_CLIENT_ID":     "test-client-id",
			"GOOGLE_CLIENT_SECRET": "test-client-secret",
			"AUTH_ALLOWED_EMAILS":  "alice@example.org,bob@example.org,carol@example.org",
			"AUTH_ADMIN_EMAILS":   "alice@example.org",
		}
		v, ok := m[k]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	authStore := auth.NewMemoryStore()
	authSvc := auth.NewService(cfg, authStore, nil)
	mcpSrv := mcp.NewServer(cfg, mcp.NewMemoryStore(), authSvc, authStore)
	mt := &mockTransport{}
	svc := NewService(Options{
		EmailDomain: "example.test",
		Store:       NewMemoryStore(),
		AuthStore:   authStore,
		Transport:   mt,
	})
	mux := http.NewServeMux()
	authSvc.RegisterRoutes(mux)
	mcpSrv.RegisterRoutes(mux)
	Register(mux, authSvc, authStore, mcpSrv, svc, "", false)

	// Configure trusted SSO handoff helper to mint real authenticated cookies for multiple users.
	trustedIssuer := "https://hub.example.test"
	signer, err := auth.NewSSOSigner(trustedIssuer, []byte(strings.Repeat("s", 32)))
	if err != nil {
		t.Fatal(err)
	}
	jwksSrv := httptest.NewServer(http.HandlerFunc(signer.HandleJWKS))
	defer jwksSrv.Close()
	verifier := auth.NewSSOVerifier(cfg.PublicOrigin, []string{trustedIssuer}, auth.NewMemoryJTIStore(), jwksSrv.Client())
	verifier.SetIssuerJWKSURL(trustedIssuer, jwksSrv.URL)
	authSvc.SetSSOVerifier(verifier)

	loginAs := func(sub, email, name string) (*http.Cookie, *auth.User) {
		t.Helper()
		tok, err := signer.MintHandoffToken(cfg.PublicOrigin, sub, email, name, 30*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/sso/handoff?token="+url.QueryEscape(tok), nil))
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("handoff for %s failed: %d %s", email, rec.Code, rec.Body.String())
		}
		var cookie *http.Cookie
		for _, c := range rec.Result().Cookies() {
			if c.Name == cfg.SessionCookieName() {
				cookie = c
				break
			}
		}
		if cookie == nil {
			t.Fatalf("missing session cookie for %s", email)
		}
		u, err := authStore.GetUserByEmail(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		return cookie, u
	}

	doJSON := func(cookie *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	aliceCookie, aliceUser := loginAs("sub-alice", "alice@example.org", "Alice One")
	bobCookie, bobUser := loginAs("sub-bob", "bob@example.org", "Bob Two")

	// 1. First-sign-in onboarding: Alice gets needs_onboarding=true, zero auto-created personal mailboxes.
	bootA := doJSON(aliceCookie, http.MethodGet, "/api/mail/bootstrap", "")
	if bootA.Code != http.StatusOK {
		t.Fatalf("alice bootstrap failed: %d %s", bootA.Code, bootA.Body.String())
	}
	var bootRespA struct {
		NeedsOnboarding bool       `json:"needs_onboarding"`
		SuggestedAlias  string     `json:"suggested_alias"`
		Mailboxes       []*Mailbox `json:"mailboxes"`
	}
	if err := json.Unmarshal(bootA.Body.Bytes(), &bootRespA); err != nil {
		t.Fatal(err)
	}
	if !bootRespA.NeedsOnboarding || len(bootRespA.Mailboxes) != 0 || bootRespA.SuggestedAlias != "alice" {
		t.Fatalf("expected onboarding prompt for alice, got %+v", bootRespA)
	}

	// Live availability check works and catches invalid syntax.
	chkOk := doJSON(aliceCookie, http.MethodGet, "/api/mail/mailboxes/check?alias=alice", "")
	var chk AliasAvailability
	if chkOk.Code != http.StatusOK || json.Unmarshal(chkOk.Body.Bytes(), &chk) != nil || !chk.Valid || !chk.Available || chk.Address != "alice@example.test" {
		t.Fatalf("unexpected check response: %d %s", chkOk.Code, chkOk.Body.String())
	}

	// Alice claims alice@example.test; duplicate claim by Bob must return 409 Conflict.
	onboardA := doJSON(aliceCookie, http.MethodPost, "/api/mail/mailboxes/onboard", `{"alias":"alice","display_name":"Alice"}`)
	if onboardA.Code != http.StatusCreated {
		t.Fatalf("alice onboard failed: %d %s", onboardA.Code, onboardA.Body.String())
	}
	var aliceMB Mailbox
	_ = json.Unmarshal(onboardA.Body.Bytes(), &aliceMB)
	if aliceMB.Address != "alice@example.test" || !aliceMB.IsDefault || aliceMB.OwnerUserID != aliceUser.ID {
		t.Fatalf("unexpected alice mailbox: %+v", aliceMB)
	}

	chkTaken := doJSON(bobCookie, http.MethodGet, "/api/mail/mailboxes/check?alias=alice", "")
	_ = json.Unmarshal(chkTaken.Body.Bytes(), &chk)
	if chk.Available {
		t.Fatalf("expected alice@example.test to be unavailable")
	}
	dupBob := doJSON(bobCookie, http.MethodPost, "/api/mail/mailboxes/onboard", `{"alias":"alice","display_name":"Bob"}`)
	if dupBob.Code != http.StatusConflict {
		t.Fatalf("expected 409 on duplicate alias claim, got %d", dupBob.Code)
	}

	// Bob claims bob@example.test.
	onboardB := doJSON(bobCookie, http.MethodPost, "/api/mail/mailboxes/onboard", `{"alias":"bob","display_name":"Bob"}`)
	if onboardB.Code != http.StatusCreated {
		t.Fatalf("bob onboard failed: %d %s", onboardB.Code, onboardB.Body.String())
	}
	var bobMB Mailbox
	_ = json.Unmarshal(onboardB.Body.Bytes(), &bobMB)

	// 2. Strict Per-User Isolation: Bob's personal thread is invisible even to Admin Alice, and Alice's is invisible to Bob.
	bobSent := doJSON(bobCookie, http.MethodPost, "/api/mail/messages", `{"to":[{"email":"friend@example.net"}],"subject":"Bob Private Note","text_body":"Top secret"}`)
	if bobSent.Code != http.StatusCreated {
		t.Fatalf("bob send failed: %d %s", bobSent.Code, bobSent.Body.String())
	}
	var bobSentResp struct {
		Thread Thread `json:"thread"`
	}
	_ = json.Unmarshal(bobSent.Body.Bytes(), &bobSentResp)

	// Admin Alice cannot view Bob's personal thread or send from Bob's personal mailbox.
	if rec := doJSON(aliceCookie, http.MethodGet, "/api/mail/threads/"+bobSentResp.Thread.ID, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("admin alice must NOT read bob private thread, got %d", rec.Code)
	}
	if rec := doJSON(aliceCookie, http.MethodPost, "/api/mail/messages", `{"mailbox_id":"`+bobMB.ID+`","to":[{"email":"x@example.net"}],"subject":"Impersonate","text_body":"nope"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("admin alice must NOT send from bob private mailbox, got %d", rec.Code)
	}
	// Bob cannot access admin mailbox management endpoint.
	if rec := doJSON(bobCookie, http.MethodGet, "/api/mail/admin/mailboxes", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin bob must get 403 on /api/mail/admin/mailboxes, got %d", rec.Code)
	}

	// 3. Admin Pre-Assignment: Alice pre-assigns carol@example.test to carol@example.org BEFORE Carol ever signs in.
	preRec := doJSON(aliceCookie, http.MethodPost, "/api/mail/mailboxes", `{"address":"carol","display_name":"Carol","is_shared":false,"assigned_email":"carol@example.org"}`)
	if preRec.Code != http.StatusCreated {
		t.Fatalf("admin pre-assign failed: %d %s", preRec.Code, preRec.Body.String())
	}
	var preMB Mailbox
	_ = json.Unmarshal(preRec.Body.Bytes(), &preMB)
	if preMB.OwnerUserID != "" || preMB.AssignedEmail != "carol@example.org" {
		t.Fatalf("expected pre-assigned unassigned mailbox, got %+v", preMB)
	}

	// Carol signs in for the first time -> automatically bound, needs_onboarding=false!
	carolCookie, carolUser := loginAs("sub-carol", "carol@example.org", "Carol Three")
	bootC := doJSON(carolCookie, http.MethodGet, "/api/mail/bootstrap", "")
	var bootRespC struct {
		NeedsOnboarding bool       `json:"needs_onboarding"`
		Mailboxes       []*Mailbox `json:"mailboxes"`
	}
	_ = json.Unmarshal(bootC.Body.Bytes(), &bootRespC)
	if bootRespC.NeedsOnboarding || len(bootRespC.Mailboxes) != 1 || bootRespC.Mailboxes[0].Address != "carol@example.test" || bootRespC.Mailboxes[0].OwnerUserID != carolUser.ID {
		t.Fatalf("expected pre-assigned mailbox to auto-bind on Carol first login, got %+v", bootRespC)
	}

	// 4. Shared Mailboxes: all_users vs selected_users (read / send / manage).
	// 4a. Create family@example.test with all_users -> visible & sendable for Alice, Bob, and Carol.
	famRec := doJSON(aliceCookie, http.MethodPost, "/api/mail/mailboxes", `{"address":"family","display_name":"Family","is_shared":true,"shared_access_mode":"all_users"}`)
	if famRec.Code != http.StatusCreated {
		t.Fatalf("create all_users shared mailbox failed: %d %s", famRec.Code, famRec.Body.String())
	}
	var famMB Mailbox
	_ = json.Unmarshal(famRec.Body.Bytes(), &famMB)
	if !famMB.IsShared || famMB.SharedAccessMode != SharedAccessAllUsers {
		t.Fatalf("unexpected family mailbox: %+v", famMB)
	}
	if rec := doJSON(carolCookie, http.MethodPost, "/api/mail/messages", `{"mailbox_id":"`+famMB.ID+`","to":[{"email":"school@example.net"}],"subject":"Family update","text_body":"Hi all"}`); rec.Code != http.StatusCreated {
		t.Fatalf("carol should send from all_users shared mailbox, got %d %s", rec.Code, rec.Body.String())
	}

	// 4b. Create bills@example.test with selected_users -> Alice (manage), Bob (read), Carol (none).
	billsBody := `{"address":"bills","display_name":"Bills","is_shared":true,"shared_access_mode":"selected_users","members":[{"user_id":"` + aliceUser.ID + `","role":"manage"},{"user_id":"` + bobUser.ID + `","role":"read"}]}`
	billsRec := doJSON(aliceCookie, http.MethodPost, "/api/mail/mailboxes", billsBody)
	if billsRec.Code != http.StatusCreated {
		t.Fatalf("create selected_users shared mailbox failed: %d %s", billsRec.Code, billsRec.Body.String())
	}
	var billsMB Mailbox
	_ = json.Unmarshal(billsRec.Body.Bytes(), &billsMB)

	// Alice posts a thread in bills@example.test.
	billSend := doJSON(aliceCookie, http.MethodPost, "/api/mail/messages", `{"mailbox_id":"`+billsMB.ID+`","to":[{"email":"utility@example.net"}],"subject":"Water Bill","text_body":"Paid"}`)
	if billSend.Code != http.StatusCreated {
		t.Fatalf("alice send from bills failed: %d %s", billSend.Code, billSend.Body.String())
	}
	var billSendResp struct {
		Thread Thread `json:"thread"`
	}
	_ = json.Unmarshal(billSend.Body.Bytes(), &billSendResp)

	// Carol is NOT a member -> cannot see bills@example.test or read its thread.
	if rec := doJSON(carolCookie, http.MethodGet, "/api/mail/threads/"+billSendResp.Thread.ID, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("carol must NOT read selected_users bills thread, got %d", rec.Code)
	}
	// Bob has read-only access -> CAN read thread, CANNOT send/reply or delete thread.
	if rec := doJSON(bobCookie, http.MethodGet, "/api/mail/threads/"+billSendResp.Thread.ID, ""); rec.Code != http.StatusOK {
		t.Fatalf("bob (read role) should read bills thread, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(bobCookie, http.MethodPost, "/api/mail/messages", `{"mailbox_id":"`+billsMB.ID+`","to":[{"email":"utility@example.net"}],"subject":"Reply","text_body":"Trying"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("bob (read role) must NOT send from bills, got %d", rec.Code)
	}
	if rec := doJSON(bobCookie, http.MethodDelete, "/api/mail/threads/"+billSendResp.Thread.ID, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("bob (read role) must NOT delete bills thread, got %d", rec.Code)
	}

	// Admin upgrades Bob to "send" via PUT /api/mail/mailboxes/{id}/members -> Bob can now send!
	updMembers := doJSON(aliceCookie, http.MethodPut, "/api/mail/mailboxes/"+billsMB.ID+"/members", `{"members":[{"user_id":"`+aliceUser.ID+`","role":"manage"},{"user_id":"`+bobUser.ID+`","role":"send"}]}`)
	if updMembers.Code != http.StatusOK {
		t.Fatalf("update members failed: %d %s", updMembers.Code, updMembers.Body.String())
	}
	if rec := doJSON(bobCookie, http.MethodPost, "/api/mail/messages", `{"mailbox_id":"`+billsMB.ID+`","thread_id":"`+billSendResp.Thread.ID+`","to":[{"email":"utility@example.net"}],"subject":"Re: Water Bill","text_body":"Confirmed"}`); rec.Code != http.StatusCreated {
		t.Fatalf("bob (upgraded to send) should now reply in bills, got %d %s", rec.Code, rec.Body.String())
	}

	// 5. Admin Ownership Reassignment: Alice reassigns bob@example.test to Carol -> Bob loses access, Carol gains access!
	reRec := doJSON(aliceCookie, http.MethodPatch, "/api/mail/mailboxes/"+bobMB.ID, `{"owner_user_id":"`+carolUser.ID+`"}`)
	if reRec.Code != http.StatusOK {
		t.Fatalf("admin reassign failed: %d %s", reRec.Code, reRec.Body.String())
	}
	if rec := doJSON(bobCookie, http.MethodGet, "/api/mail/threads/"+bobSentResp.Thread.ID, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("bob should lose access after ownership reassignment, got %d", rec.Code)
	}
	if rec := doJSON(carolCookie, http.MethodGet, "/api/mail/threads/"+bobSentResp.Thread.ID, ""); rec.Code != http.StatusOK {
		t.Fatalf("carol should gain access after ownership reassignment, got %d", rec.Code)
	}
}

func TestTelnyxWebhookLoggingAndInboxSyncFallback(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	cfg, err := config.Load(func(k string) (string, bool) {
		m := map[string]string{
			"APP_SLUG":          "email",
			"APP_NAME":          "Email",
			"APP_PUBLIC_ORIGIN": "http://127.0.0.1:8080",
			"APP_SESSION_KEY":   strings.Repeat("z", 32),
			"AUTH_DEV_LOGIN":    "1",
			"TELNYX_PUBLIC_KEY": pubB64,
		}
		v, ok := m[k]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	authStore := auth.NewMemoryStore()
	authSvc := auth.NewService(cfg, authStore, nil)
	mcpSrv := mcp.NewServer(cfg, mcp.NewMemoryStore(), authSvc, authStore)
	mt := &mockTransport{
		inboxMessages: map[string][]TelnyxWebhookPayload{
			"inbox_123": {
				{
					ID:              "tx_missed_1",
					MessageIDHeader: "<missed-1@sender.test>",
					Direction:       "inbound",
					From:            TelnyxAddressOrString{Email: "hello@sender.test", Name: "Sender"},
					To:              TelnyxAddressList{{Email: "alice@example.test"}},
					Subject:         "Missed Webhook Email",
					TextBody:        "Recovered via periodic Telnyx inbox sync!",
				},
			},
		},
	}
	svc := NewService(Options{
		EmailDomain:       "example.test",
		InboxSyncInterval: time.Millisecond,
		Store:             NewMemoryStore(),
		AuthStore:         authStore,
		Transport:         mt,
		Logger:            logger,
	})
	mux := http.NewServeMux()
	authSvc.RegisterRoutes(mux)
	mcpSrv.RegisterRoutes(mux)
	Register(mux, authSvc, authStore, mcpSrv, svc, pubB64, false)

	ctx := context.Background()
	user, err := authStore.UpsertUser(ctx, &auth.User{
		GoogleSub:   "sub-sync",
		Email:       "alice@example.org",
		DisplayName: "Alice",
		Role:        "admin",
		Active:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	mb, err := svc.ClaimPersonalMailbox(ctx, user, "alice", "Alice")
	if err != nil {
		t.Fatal(err)
	}
	mb.TelnyxInboxID = "inbox_123"
	if _, err := svc.store.UpdateMailbox(ctx, mb); err != nil {
		t.Fatal(err)
	}

	// 1. Invalid signature must return 401 and log cleanly.
	ts := strconv.FormatInt(time.Now().UTC().Unix(), 10)
	badReq := httptest.NewRequest(http.MethodPost, "/webhooks/comms/email", strings.NewReader(`{"data":{"event_type":"email.received"}}`))
	badReq.Header.Set("telnyx-timestamp", ts)
	badReq.Header.Set("telnyx-signature-ed25519", base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize)))
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", badRec.Code)
	}

	// 2. Signed unhandled event type returns 200 and logs warning.
	unhandledRaw := []byte(`{"data":{"id":"ev-9","event_type":"call.initiated","payload":{}}}`)
	sig := ed25519.Sign(priv, append([]byte(ts+"|"), unhandledRaw...))
	unhReq := httptest.NewRequest(http.MethodPost, "/webhooks/comms/email", bytes.NewReader(unhandledRaw))
	unhReq.Header.Set("telnyx-timestamp", ts)
	unhReq.Header.Set("telnyx-signature-ed25519", base64.StdEncoding.EncodeToString(sig))
	unhRec := httptest.NewRecorder()
	mux.ServeHTTP(unhRec, unhReq)
	if unhRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for unhandled event, got %d", unhRec.Code)
	}

	logs := logBuf.String()
	if !strings.Contains(logs, "telnyx webhook rejected: invalid signature") ||
		!strings.Contains(logs, "telnyx webhook received") ||
		!strings.Contains(logs, "telnyx webhook unhandled event type") {
		t.Fatalf("expected webhook logs to capture 401, received, and unhandled events; got:\n%s", logs)
	}

	// 3. Periodic Telnyx inbox sync recovers missed email and deduplicates on repeat ticks.
	if err := svc.ProcessBackgroundTicks(ctx); err != nil {
		t.Fatal(err)
	}
	threads, err := svc.store.ListThreads(ctx, ThreadListFilter{UserID: user.ID, Folder: "inbox"})
	if err != nil || len(threads) != 1 || threads[0].Subject != "Missed Webhook Email" {
		t.Fatalf("expected 1 recovered thread, got %+v err=%v", threads, err)
	}

	time.Sleep(2 * time.Millisecond)
	recovered, err := svc.SyncTelnyxInboxes(ctx)
	if err != nil || recovered != 0 {
		t.Fatalf("expected 0 duplicates on second sync, got recovered=%d err=%v", recovered, err)
	}
	threadsAfter, _ := svc.store.ListThreads(ctx, ThreadListFilter{UserID: user.ID, Folder: "inbox"})
	if len(threadsAfter) != 1 || threadsAfter[0].MessageCount != 1 {
		t.Fatalf("expected deduplicated single message, got %+v", threadsAfter)
	}
}

func TestCloudflareInboundWebhookAuthRoutingAndDedup(t *testing.T) {
	ctx := context.Background()
	cfg, err := config.Load(func(k string) (string, bool) {
		m := map[string]string{
			"APP_SLUG":          "email",
			"APP_NAME":          "Email",
			"APP_PUBLIC_ORIGIN": "http://127.0.0.1:8080",
			"APP_SESSION_KEY":   strings.Repeat("c", 32),
			"AUTH_DEV_LOGIN":    "1",
		}
		v, ok := m[k]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Secret not configured -> 503 Service Unavailable.
	var unconfLogs bytes.Buffer
	authStore0 := auth.NewMemoryStore()
	authSvc0 := auth.NewService(cfg, authStore0, nil)
	mcpSrv0 := mcp.NewServer(cfg, mcp.NewMemoryStore(), authSvc0, authStore0)
	svc0 := NewService(Options{
		EmailDomain: "example.test",
		Store:       NewMemoryStore(),
		AuthStore:   authStore0,
		Logger:      slog.New(slog.NewJSONHandler(&unconfLogs, nil)),
	})
	mux0 := http.NewServeMux()
	Register(mux0, authSvc0, authStore0, mcpSrv0, svc0, "", false)
	rec503 := httptest.NewRecorder()
	mux0.ServeHTTP(rec503, httptest.NewRequest(http.MethodPost, "/webhooks/comms/cloudflare", strings.NewReader(`{}`)))
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when secret unset, got %d: %s", rec503.Code, rec503.Body.String())
	}
	if !strings.Contains(unconfLogs.String(), "secret not configured") {
		t.Fatalf("expected 503 log entry, got: %s", unconfLogs.String())
	}

	// 2. Configured secret + media store + mailboxes (personal, shared, catch-all).
	const secret = "test-cf-webhook-hmac-secret-0123456789"
	var logBuf bytes.Buffer
	authStore := auth.NewMemoryStore()
	authSvc := auth.NewService(cfg, authStore, nil)
	mcpSrv := mcp.NewServer(cfg, mcp.NewMemoryStore(), authSvc, authStore)
	mediaStore, err := media.NewStore(cfg, t.TempDir(), 25<<20)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(Options{
		EmailDomain:             "example.test",
		CloudflareWebhookSecret: secret,
		Store:                   NewMemoryStore(),
		AuthStore:               authStore,
		MediaStore:              mediaStore,
		Logger:                  slog.New(slog.NewJSONHandler(&logBuf, nil)),
	})
	mux := http.NewServeMux()
	Register(mux, authSvc, authStore, mcpSrv, svc, "", false)

	alice, err := authStore.UpsertUser(ctx, &auth.User{
		GoogleSub:   "sub-cf-alice",
		Email:       "alice@example.org",
		DisplayName: "Alice",
		Role:        "admin",
		Active:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	aliceMB, err := svc.ClaimPersonalMailbox(ctx, alice, "alice", "Alice")
	if err != nil {
		t.Fatal(err)
	}
	catchAllMB, err := svc.CreateMailboxWithOptions(ctx, alice, CreateMailboxOptions{
		Address:          "family",
		DisplayName:      "Family Catch-All",
		IsShared:         true,
		SharedAccessMode: SharedAccessAllUsers,
		IsCatchAll:       true,
	})
	if err != nil {
		t.Fatal(err)
	}

	postCF := func(ts string, sig string, raw []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/webhooks/comms/cloudflare", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		if ts != "" {
			req.Header.Set("X-CF-Email-Timestamp", ts)
		}
		if sig != "" {
			req.Header.Set("X-CF-Email-Signature", sig)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	nowTS := strconv.FormatInt(time.Now().UTC().Unix(), 10)
	staleTS := strconv.FormatInt(time.Now().UTC().Add(-10*time.Minute).Unix(), 10)

	// 2a. Invalid signature & stale replay timestamp -> 401.
	sampleRaw := []byte(`{"envelope_from":"sender@example.net","envelope_to":"alice@example.test","subject":"Hi"}`)
	if rec := postCF(nowTS, "deadbeef", sampleRaw); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad signature, got %d", rec.Code)
	}
	staleSig := ComputeCloudflareEmailSignature(secret, staleTS, sampleRaw)
	if rec := postCF(staleTS, staleSig, sampleRaw); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for expired replay timestamp, got %d", rec.Code)
	}

	// 2b. Valid signed Bcc/envelope_to inbound email with attachment -> routes to Alice's personal mailbox & saves attachment.
	attBytes := []byte("hello attachment payload")
	payload := CloudflareInboundPayload{
		EnvelopeFrom: "sender@example.net",
		EnvelopeTo:   "alice@example.test",
		FromAddress:  "sender@example.net",
		FromName:     "External Sender",
		ToAddresses:  []string{"undisclosed-list@example.net"},
		Subject:      "Cloudflare Inbound Test",
		MessageID:    "<cf-msg-1@sender.example.net>",
		TextBody:     "Plain text body via Cloudflare Email Worker.",
		HTMLBody:     "<p>Hello <b>Alice</b></p>",
		Attachments: []CloudflareInboundAttachment{
			{
				Filename:      "note.txt",
				ContentType:   "text/plain",
				ContentBase64: base64.StdEncoding.EncodeToString(attBytes),
			},
		},
	}
	raw1, _ := json.Marshal(payload)
	sig1 := ComputeCloudflareEmailSignature(secret, nowTS, raw1)
	if rec := postCF(nowTS, sig1, raw1); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid signed webhook, got %d: %s", rec.Code, rec.Body.String())
	}

	aliceThreads, err := svc.store.ListThreads(ctx, ThreadListFilter{UserID: alice.ID, MailboxID: aliceMB.ID, Folder: "inbox"})
	if err != nil || len(aliceThreads) != 1 || aliceThreads[0].Subject != "Cloudflare Inbound Test" {
		t.Fatalf("expected 1 thread in alice personal mailbox, got %+v err=%v", aliceThreads, err)
	}
	detail, err := svc.store.GetThread(ctx, aliceThreads[0].ID)
	if err != nil || len(detail.Messages) != 1 || len(detail.Messages[0].Attachments) != 1 {
		t.Fatalf("expected 1 message with 1 attachment, got %+v err=%v", detail, err)
	}
	att := detail.Messages[0].Attachments[0]
	if att.Filename != "note.txt" || att.MediaAssetID == "" || att.ByteSize != int64(len(attBytes)) {
		t.Fatalf("unexpected saved attachment: %+v", att)
	}

	// 2c. Duplicate delivery with same Message-ID must deduplicate cleanly.
	if rec := postCF(nowTS, sig1, raw1); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on duplicate delivery, got %d", rec.Code)
	}
	detailAfterDup, _ := svc.store.GetThread(ctx, aliceThreads[0].ID)
	if len(detailAfterDup.Messages) != 1 {
		t.Fatalf("expected deduplication to keep 1 message, got %d", len(detailAfterDup.Messages))
	}

	// 2d. Unknown recipient falls back to shared catch-all mailbox (family@example.test).
	unknownPayload := CloudflareInboundPayload{
		EnvelopeFrom: "shop@example.net",
		EnvelopeTo:   "random-alias@example.test",
		FromAddress:  "shop@example.net",
		ToAddresses:  []string{"random-alias@example.test"},
		Subject:      "Order Confirmation",
		MessageID:    "<cf-msg-2@shop.example.net>",
		TextBody:     "Thanks for your order!",
	}
	raw2, _ := json.Marshal(unknownPayload)
	sig2 := ComputeCloudflareEmailSignature(secret, nowTS, raw2)
	if rec := postCF(nowTS, sig2, raw2); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for catch-all delivery, got %d: %s", rec.Code, rec.Body.String())
	}
	catchAllThreads, err := svc.store.ListThreads(ctx, ThreadListFilter{UserID: alice.ID, MailboxID: catchAllMB.ID, Folder: "inbox"})
	if err != nil || len(catchAllThreads) != 1 || catchAllThreads[0].Subject != "Order Confirmation" {
		t.Fatalf("expected unknown recipient to route to catch-all mailbox, got %+v err=%v", catchAllThreads, err)
	}

	// Verify structured logging captured both 401 rejections and received webhooks.
	logs := logBuf.String()
	if !strings.Contains(logs, "cloudflare email webhook rejected: invalid signature") ||
		!strings.Contains(logs, "cloudflare email webhook received") {
		t.Fatalf("expected structured cloudflare webhook logs, got:\n%s", logs)
	}
}

func TestAdminCatchAllRoutingDefaultCustomAndDisabled(t *testing.T) {
	ctx := context.Background()
	const secret = "test-cf-catchall-secret-0123456789"
	cfg, err := config.Load(func(k string) (string, bool) {
		m := map[string]string{
			"APP_SLUG":             "email",
			"APP_NAME":             "Email",
			"APP_PUBLIC_ORIGIN":    "https://email.example.test",
			"APP_SESSION_KEY":      strings.Repeat("q", 32),
			"GOOGLE_CLIENT_ID":     "test-client-id",
			"GOOGLE_CLIENT_SECRET": "test-client-secret",
			"AUTH_ALLOWED_EMAILS":  "alice@example.org,bob@example.org",
			"AUTH_ADMIN_EMAILS":    "alice@example.org",
		}
		v, ok := m[k]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}

	authStore := auth.NewMemoryStore()
	authSvc := auth.NewService(cfg, authStore, nil)
	mcpSrv := mcp.NewServer(cfg, mcp.NewMemoryStore(), authSvc, authStore)
	svc := NewService(Options{
		EmailDomain:             "example.test",
		CloudflareWebhookSecret: secret,
		Store:                   NewMemoryStore(),
		AuthStore:               authStore,
		Transport:               &mockTransport{},
	})
	mux := http.NewServeMux()
	authSvc.RegisterRoutes(mux)
	mcpSrv.RegisterRoutes(mux)
	Register(mux, authSvc, authStore, mcpSrv, svc, "", false)

	trustedIssuer := "https://hub.example.test"
	signer, err := auth.NewSSOSigner(trustedIssuer, []byte(strings.Repeat("r", 32)))
	if err != nil {
		t.Fatal(err)
	}
	jwksSrv := httptest.NewServer(http.HandlerFunc(signer.HandleJWKS))
	defer jwksSrv.Close()
	verifier := auth.NewSSOVerifier(cfg.PublicOrigin, []string{trustedIssuer}, auth.NewMemoryJTIStore(), jwksSrv.Client())
	verifier.SetIssuerJWKSURL(trustedIssuer, jwksSrv.URL)
	authSvc.SetSSOVerifier(verifier)

	loginAs := func(sub, email, name string) (*http.Cookie, *auth.User) {
		t.Helper()
		tok, err := signer.MintHandoffToken(cfg.PublicOrigin, sub, email, name, 30*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/sso/handoff?token="+url.QueryEscape(tok), nil))
		var cookie *http.Cookie
		for _, c := range rec.Result().Cookies() {
			if c.Name == cfg.SessionCookieName() {
				cookie = c
				break
			}
		}
		u, err := authStore.GetUserByEmail(ctx, email)
		if err != nil || cookie == nil {
			t.Fatalf("login failed for %s: err=%v", email, err)
		}
		return cookie, u
	}

	doJSON := func(cookie *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	sendCF := func(envelopeTo, subject, msgID string) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(CloudflareInboundPayload{
			EnvelopeFrom: "sender@example.net",
			EnvelopeTo:   envelopeTo,
			FromAddress:  "sender@example.net",
			ToAddresses:  []string{envelopeTo},
			Subject:      subject,
			MessageID:    msgID,
			TextBody:     "Hello " + subject,
		})
		ts := strconv.FormatInt(time.Now().UTC().Unix(), 10)
		sig := ComputeCloudflareEmailSignature(secret, ts, raw)
		req := httptest.NewRequest(http.MethodPost, "/webhooks/comms/cloudflare", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CF-Email-Timestamp", ts)
		req.Header.Set("X-CF-Email-Signature", sig)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	aliceCookie, alice := loginAs("sub-ca-alice", "alice@example.org", "Alice")
	bobCookie, bob := loginAs("sub-ca-bob", "bob@example.org", "Bob")
	aliceMB, err := svc.ClaimPersonalMailbox(ctx, alice, "alice", "Alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ClaimPersonalMailbox(ctx, bob, "bob", "Bob"); err != nil {
		t.Fatal(err)
	}

	// 1. Non-admin Bob gets 403 on GET/PUT /api/mail/admin/catch-all.
	if rec := doJSON(bobCookie, http.MethodGet, "/api/mail/admin/catch-all", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin GET catch-all, got %d", rec.Code)
	}
	if rec := doJSON(bobCookie, http.MethodPut, "/api/mail/admin/catch-all", `{"enabled":false}`); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin PUT catch-all, got %d", rec.Code)
	}

	// 2. Default state: enabled=true, effective_address=catch-all@example.test; unmatched inbound auto-creates & routes to catch-all@example.test.
	getDefault := doJSON(aliceCookie, http.MethodGet, "/api/mail/admin/catch-all", "")
	var caCfg CatchAllSettings
	if getDefault.Code != http.StatusOK || json.Unmarshal(getDefault.Body.Bytes(), &caCfg) != nil || !caCfg.Enabled || caCfg.EffectiveAddress != "catch-all@example.test" {
		t.Fatalf("unexpected default catch-all settings: %d %s", getDefault.Code, getDefault.Body.String())
	}

	if rec := sendCF("unmatched-1@example.test", "Default Catch-All Mail", "<ca-1@sender.test>"); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for unmatched inbound, got %d: %s", rec.Code, rec.Body.String())
	}
	defaultMB, err := svc.store.GetMailboxByAddress(ctx, "catch-all@example.test")
	if err != nil || !defaultMB.IsShared || !defaultMB.IsCatchAll {
		t.Fatalf("expected auto-created shared catch-all@example.test mailbox, got %+v err=%v", defaultMB, err)
	}
	caThreads, _ := svc.store.ListThreads(ctx, ThreadListFilter{UserID: bob.ID, MailboxID: defaultMB.ID, Folder: "inbox"})
	if len(caThreads) != 1 || caThreads[0].Subject != "Default Catch-All Mail" {
		t.Fatalf("expected unmatched mail in catch-all@example.test, got %+v", caThreads)
	}

	// 3. Admin configures custom alias info@example.test -> auto-creates shared mailbox & routes unmatched mail there.
	updCustom := doJSON(aliceCookie, http.MethodPut, "/api/mail/admin/catch-all", `{"enabled":true,"address":"info"}`)
	if updCustom.Code != http.StatusOK || json.Unmarshal(updCustom.Body.Bytes(), &caCfg) != nil || !caCfg.Enabled || caCfg.EffectiveAddress != "info@example.test" {
		t.Fatalf("failed setting custom catch-all info@: %d %s", updCustom.Code, updCustom.Body.String())
	}
	if rec := sendCF("unmatched-2@example.test", "Info Catch-All Mail", "<ca-2@sender.test>"); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for custom catch-all inbound, got %d", rec.Code)
	}
	infoMB, err := svc.store.GetMailboxByAddress(ctx, "info@example.test")
	if err != nil || !infoMB.IsCatchAll {
		t.Fatalf("expected info@example.test to exist and be catch-all, got %+v err=%v", infoMB, err)
	}
	infoThreads, _ := svc.store.ListThreads(ctx, ThreadListFilter{UserID: alice.ID, MailboxID: infoMB.ID, Folder: "inbox"})
	if len(infoThreads) != 1 || infoThreads[0].Subject != "Info Catch-All Mail" {
		t.Fatalf("expected unmatched mail in info@example.test, got %+v", infoThreads)
	}

	// 4. Admin points catch-all to an existing personal mailbox (alice@example.test) -> routes there cleanly.
	updPersonal := doJSON(aliceCookie, http.MethodPut, "/api/mail/admin/catch-all", `{"enabled":true,"mailbox_id":"`+aliceMB.ID+`"}`)
	if updPersonal.Code != http.StatusOK || json.Unmarshal(updPersonal.Body.Bytes(), &caCfg) != nil || caCfg.MailboxID != aliceMB.ID || caCfg.EffectiveAddress != "alice@example.test" {
		t.Fatalf("failed setting personal catch-all target: %d %s", updPersonal.Code, updPersonal.Body.String())
	}
	if rec := sendCF("unmatched-3@example.test", "Personal Catch-All Mail", "<ca-3@sender.test>"); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for personal catch-all inbound, got %d", rec.Code)
	}
	aliceThreads, _ := svc.store.ListThreads(ctx, ThreadListFilter{UserID: alice.ID, MailboxID: aliceMB.ID, Folder: "inbox"})
	if len(aliceThreads) != 1 || aliceThreads[0].Subject != "Personal Catch-All Mail" {
		t.Fatalf("expected unmatched mail in alice@example.test, got %+v", aliceThreads)
	}

	// 5. Admin disables catch-all -> unmatched mail is skipped (not stored anywhere), while matched alice@example.test still delivers.
	updOff := doJSON(aliceCookie, http.MethodPut, "/api/mail/admin/catch-all", `{"enabled":false}`)
	if updOff.Code != http.StatusOK || json.Unmarshal(updOff.Body.Bytes(), &caCfg) != nil || caCfg.Enabled || caCfg.EffectiveAddress != "" {
		t.Fatalf("failed disabling catch-all: %d %s", updOff.Code, updOff.Body.String())
	}
	if rec := sendCF("unmatched-4@example.test", "Should Be Ignored", "<ca-4@sender.test>"); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 even when unmatched mail skipped, got %d", rec.Code)
	}
	aliceAfterSkip, _ := svc.store.ListThreads(ctx, ThreadListFilter{UserID: alice.ID, Folder: "all"})
	for _, th := range aliceAfterSkip {
		if th.Subject == "Should Be Ignored" {
			t.Fatalf("expected disabled catch-all to skip unmatched email, but found thread %+v", th)
		}
	}
	if rec := sendCF("alice@example.test", "Direct Matched Mail", "<ca-5@sender.test>"); rec.Code != http.StatusOK {
		t.Fatalf("expected direct matched email to succeed when catch-all disabled, got %d", rec.Code)
	}
	aliceDirect, _ := svc.store.ListThreads(ctx, ThreadListFilter{UserID: alice.ID, MailboxID: aliceMB.ID, Folder: "inbox"})
	if len(aliceDirect) != 2 {
		t.Fatalf("expected direct matched email in alice@example.test (total 2 threads), got %d", len(aliceDirect))
	}
}

func TestAIHelperRoutesViaAgyBridgeWithUserScopingAndFallback(t *testing.T) {
	var seenAuth, seenApp, seenUser, seenThread string
	bridgeStatus := http.StatusOK
	bridgeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenApp = r.Header.Get("X-MWAP-App")
		seenUser = r.Header.Get("X-MWAP-User-ID")
		seenThread = r.Header.Get("X-MWAP-Thread-ID")
		if bridgeStatus >= 400 {
			http.Error(w, "bridge unavailable", bridgeStatus)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []map[string]any{
				{
					"content": map[string]any{
						"parts": []map[string]string{
							{"text": `{"summary":"Bridge summarized the thread.","action_items":["Reply tomorrow"]}`},
						},
					},
				},
			},
		})
	}))
	defer bridgeSrv.Close()

	var geminiHits int
	geminiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		geminiHits++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []map[string]any{
				{
					"content": map[string]any{
						"parts": []map[string]string{
							{"text": "Sounds great, see you Tuesday!"},
						},
					},
				},
			},
		})
	}))
	defer geminiSrv.Close()

	helper := NewAIHelper("", "gemini-2.5-flash")
	helper.AppSlug = "email"
	helper.AIConfig = &ai.Config{
		Provider:      ai.ProviderAgy,
		BridgeURL:     bridgeSrv.URL,
		BridgeToken:   "bridge-secret-tok",
		GeminiBaseURL: geminiSrv.URL,
	}

	// 1. IsConfigured reports true even with empty GEMINI_API_KEY when agy bridge is configured.
	if !helper.IsConfigured() {
		t.Fatal("expected AIHelper.IsConfigured() == true when AI_PROVIDER=agy bridge is configured")
	}

	detail := &ThreadDetail{
		Thread: &Thread{
			ID:             "thread-99",
			MailboxID:      "mb-1",
			MailboxAddress: "alice@example.test",
			Subject:        "Project Kickoff",
		},
		Messages: []*Message{
			{
				FromName:    "Bob",
				FromAddress: "bob@example.net",
				TextBody:    "Can we meet Tuesday at 2pm?",
				CreatedAt:   time.Now().UTC(),
			},
		},
	}

	// 2. SummarizeThread routes through agy bridge with strict multi-user isolation headers.
	ctxWithUser := auth.WithUser(context.Background(), &auth.User{ID: "user-42", Email: "alice@example.org"})
	summary, err := helper.SummarizeThread(ctxWithUser, detail)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Provider != ai.ProviderAgy || summary.Summary != "Bridge summarized the thread." || len(summary.ActionItems) != 1 {
		t.Fatalf("unexpected agy bridge summary: %+v", summary)
	}
	if seenAuth != "Bearer bridge-secret-tok" || seenApp != "email" || seenUser != "user-42" || seenThread != "thread-99" {
		t.Fatalf("unexpected isolation headers: auth=%q app=%q user=%q thread=%q", seenAuth, seenApp, seenUser, seenThread)
	}

	// 3. Bridge 503 fails over automatically to Gemini REST when GeminiAPIKey is set.
	bridgeStatus = http.StatusServiceUnavailable
	helper.APIKey = "fallback-gemini-key"
	helper.AIConfig.GeminiAPIKey = "fallback-gemini-key"
	draft, provider, err := helper.DraftReply(ctxWithUser, detail, "alice@example.test", "concise", "confirm Tuesday")
	if err != nil {
		t.Fatal(err)
	}
	if geminiHits != 1 || provider != "gemini-2.5-flash" || draft != "Sounds great, see you Tuesday!" {
		t.Fatalf("expected automatic Gemini fallback, hits=%d provider=%q draft=%q", geminiHits, provider, draft)
	}
}
