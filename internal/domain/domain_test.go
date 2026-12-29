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
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
	"github.com/jaymart1983/homelab-ops/platform/pkg/config"
	"github.com/jaymart1983/homelab-ops/platform/pkg/mcp"
)

type mockTransport struct {
	mu   sync.Mutex
	sent []OutboundMailRequest
}

func (m *mockTransport) Name() string { return "mock" }
func (m *mockTransport) Send(_ context.Context, req OutboundMailRequest) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, req)
	return "tx_" + strconv.Itoa(len(m.sent)), nil
}
func (m *mockTransport) CreateInbox(_ context.Context, _, _ string) (string, error) { return "", nil }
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
