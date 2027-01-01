package domain

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jaymart1983/homelab-ops/platform/pkg/ai"
	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
)

// AIHelper provides thread summarization and smart draft replies using pkg/ai
// (supporting AI_PROVIDER=agy with strict multi-user scoping and automatic Gemini fallback,
// plus a deterministic local fallback when no AI provider is configured).
type AIHelper struct {
	APIKey     string
	Model      string
	AppSlug    string
	AIConfig   *ai.Config
	HTTPClient *http.Client
}

// NewAIHelper constructs an AIHelper from config.
func NewAIHelper(apiKey, model string) *AIHelper {
	if strings.TrimSpace(model) == "" {
		model = ai.DefaultGeminiModel
	}
	appSlug := strings.ToLower(strings.TrimSpace(os.Getenv("APP_SLUG")))
	if appSlug == "" {
		appSlug = "email"
	}
	return &AIHelper{
		APIKey:     strings.TrimSpace(apiKey),
		Model:      strings.TrimSpace(model),
		AppSlug:    appSlug,
		HTTPClient: &http.Client{Timeout: 60 * time.Second},
	}
}

// IsConfigured reports whether AI is available via AI_PROVIDER=agy bridge or GEMINI_API_KEY.
func (a *AIHelper) IsConfigured() bool {
	if a == nil {
		return false
	}
	if a.AIConfig != nil {
		cfg := *a.AIConfig
		if a.APIKey != "" && cfg.GeminiAPIKey == "" {
			cfg.GeminiAPIKey = a.APIKey
		}
		return cfg.IsConfigured()
	}
	return ai.IsConfigured(a.APIKey)
}

// ThreadSummary is returned by SummarizeThread.
type ThreadSummary struct {
	Summary     string   `json:"summary"`
	ActionItems []string `json:"action_items"`
	Provider    string   `json:"provider"`
}

// SummarizeThread summarizes an email thread into concise bullets and action items.
func (a *AIHelper) SummarizeThread(ctx context.Context, detail *ThreadDetail) (*ThreadSummary, error) {
	if detail == nil || detail.Thread == nil {
		return nil, fmt.Errorf("thread is empty")
	}
	transcript := buildThreadTranscript(detail, 12000)
	if !a.IsConfigured() {
		return fallbackSummary(detail), nil
	}

	prompt := fmt.Sprintf(`Summarize this email thread concisely for the inbox owner.
Return strict JSON with keys "summary" (2-3 clear sentences) and "action_items" (array of 0-4 short concrete next steps).

Subject: %s

Messages:
%s`, detail.Thread.Subject, transcript)

	userID := resolveMailUserID(ctx, detail, "")
	raw, provider, err := a.callAI(ctx, prompt, true, userID, detail.Thread.ID)
	if err != nil {
		fb := fallbackSummary(detail)
		fb.Provider = "fallback"
		return fb, nil
	}
	var parsed struct {
		Summary     string   `json:"summary"`
		ActionItems []string `json:"action_items"`
	}
	clean := trimCodeFence(raw)
	if err := json.Unmarshal([]byte(clean), &parsed); err != nil || strings.TrimSpace(parsed.Summary) == "" {
		return &ThreadSummary{
			Summary:  strings.TrimSpace(raw),
			Provider: provider,
		}, nil
	}
	return &ThreadSummary{
		Summary:     strings.TrimSpace(parsed.Summary),
		ActionItems: parsed.ActionItems,
		Provider:    provider,
	}, nil
}

// DraftReply generates a contextual reply draft for the user to review and edit before sending.
func (a *AIHelper) DraftReply(ctx context.Context, detail *ThreadDetail, userEmail, tone, instruction string) (string, string, error) {
	if detail == nil || detail.Thread == nil {
		return "", "", fmt.Errorf("thread is empty")
	}
	if tone == "" {
		tone = "concise and friendly"
	}
	transcript := buildThreadTranscript(detail, 12000)
	if !a.IsConfigured() {
		return fallbackDraft(detail, instruction), "fallback", nil
	}

	prompt := fmt.Sprintf(`Draft a plain-text email reply on behalf of %s.
Tone: %s.
Extra guidance from user: %s
Do not include a Subject line or markdown fences — output only the email body text ready to send.

Subject: %s

Thread:
%s`, userEmail, tone, strings.TrimSpace(instruction), detail.Thread.Subject, transcript)

	userID := resolveMailUserID(ctx, detail, userEmail)
	text, provider, err := a.callAI(ctx, prompt, false, userID, detail.Thread.ID)
	if err != nil {
		return fallbackDraft(detail, instruction), "fallback", nil
	}
	return strings.TrimSpace(text), provider, nil
}

func resolveMailUserID(ctx context.Context, detail *ThreadDetail, fallbackEmail string) string {
	if u, ok := auth.UserFromContext(ctx); ok && u != nil && strings.TrimSpace(u.ID) != "" {
		return strings.TrimSpace(u.ID)
	}
	if detail != nil && detail.Thread != nil {
		if addr := strings.TrimSpace(detail.Thread.MailboxAddress); addr != "" {
			return addr
		}
		if mbID := strings.TrimSpace(detail.Thread.MailboxID); mbID != "" {
			return mbID
		}
	}
	return strings.TrimSpace(fallbackEmail)
}

func (a *AIHelper) callAI(ctx context.Context, prompt string, jsonMode bool, userID, threadID string) (string, string, error) {
	genCfg := map[string]any{"temperature": 0.3}
	if jsonMode {
		genCfg["responseMimeType"] = "application/json"
	}
	payload := map[string]any{
		"contents": []map[string]any{
			{"role": "user", "parts": []map[string]string{{"text": prompt}}},
		},
		"generationConfig": genCfg,
	}
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return "", "", err
	}

	var aiCfg ai.Config
	if a.AIConfig != nil {
		aiCfg = *a.AIConfig
	}
	raw, err := ai.DoGeminiGenerateContent(ctx, ai.GeminiCallOptions{
		Config:       aiCfg,
		AppSlug:      a.AppSlug,
		UserID:       userID,
		ThreadID:     threadID,
		GeminiAPIKey: a.APIKey,
		HTTPClient:   a.HTTPClient,
	}, a.Model, rawPayload)
	if err != nil {
		return "", "", err
	}
	text, err := ai.ExtractGeminiText(raw.Body)
	if err != nil {
		return "", "", err
	}
	if strings.TrimSpace(text) == "" {
		return "", "", fmt.Errorf("empty ai response")
	}
	providerLabel := a.Model
	if raw.Provider == ai.ProviderAgy {
		providerLabel = ai.ProviderAgy
	}
	return text, providerLabel, nil
}

func buildThreadTranscript(detail *ThreadDetail, maxChars int) string {
	var b strings.Builder
	for i, m := range detail.Messages {
		if i > 0 {
			b.WriteString("\n---\n")
		}
		fmt.Fprintf(&b, "From: %s <%s>\nDate: %s\n\n%s\n", m.FromName, m.FromAddress, m.CreatedAt.Format(time.RFC3339), m.TextBody)
		if b.Len() > maxChars {
			break
		}
	}
	s := b.String()
	if len(s) > maxChars {
		return s[:maxChars]
	}
	return s
}

func fallbackSummary(detail *ThreadDetail) *ThreadSummary {
	count := len(detail.Messages)
	latest := ""
	if count > 0 {
		m := detail.Messages[count-1]
		latest = fmt.Sprintf("Latest message from %s: %s", firstNonEmpty(m.FromName, m.FromAddress), MakeSnippet(m.TextBody, m.HTMLBody, 160))
	}
	return &ThreadSummary{
		Summary:  fmt.Sprintf("%d message(s) on %q. %s", count, detail.Thread.Subject, latest),
		Provider: "local",
	}
}

func fallbackDraft(detail *ThreadDetail, instruction string) string {
	greeting := "Hi,"
	if len(detail.Messages) > 0 {
		last := detail.Messages[len(detail.Messages)-1]
		if last.FromName != "" {
			parts := strings.Fields(last.FromName)
			if len(parts) > 0 {
				greeting = "Hi " + parts[0] + ","
			}
		}
	}
	body := "Thanks for your email! I'll follow up shortly."
	if strings.TrimSpace(instruction) != "" {
		body = strings.TrimSpace(instruction)
	}
	return greeting + "\n\n" + body + "\n\nBest,"
}

func trimCodeFence(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	return strings.TrimSpace(s)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
