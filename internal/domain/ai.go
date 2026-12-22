package domain

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// AIHelper provides thread summarization and smart draft replies using Gemini (with a deterministic fallback).
type AIHelper struct {
	APIKey     string
	Model      string
	HTTPClient *http.Client
}

// NewAIHelper constructs an AIHelper from config.
func NewAIHelper(apiKey, model string) *AIHelper {
	if strings.TrimSpace(model) == "" {
		model = "gemini-2.5-flash"
	}
	return &AIHelper{
		APIKey:     strings.TrimSpace(apiKey),
		Model:      strings.TrimSpace(model),
		HTTPClient: &http.Client{Timeout: 30 * time.Second},
	}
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
	if a.APIKey == "" {
		return fallbackSummary(detail), nil
	}

	prompt := fmt.Sprintf(`Summarize this email thread concisely for the inbox owner.
Return strict JSON with keys "summary" (2-3 clear sentences) and "action_items" (array of 0-4 short concrete next steps).

Subject: %s

Messages:
%s`, detail.Thread.Subject, transcript)

	raw, err := a.callGemini(ctx, prompt, true)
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
			Provider: a.Model,
		}, nil
	}
	return &ThreadSummary{
		Summary:     strings.TrimSpace(parsed.Summary),
		ActionItems: parsed.ActionItems,
		Provider:    a.Model,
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
	if a.APIKey == "" {
		return fallbackDraft(detail, instruction), "fallback", nil
	}

	prompt := fmt.Sprintf(`Draft a plain-text email reply on behalf of %s.
Tone: %s.
Extra guidance from user: %s
Do not include a Subject line or markdown fences — output only the email body text ready to send.

Subject: %s

Thread:
%s`, userEmail, tone, strings.TrimSpace(instruction), detail.Thread.Subject, transcript)

	text, err := a.callGemini(ctx, prompt, false)
	if err != nil {
		return fallbackDraft(detail, instruction), "fallback", nil
	}
	return strings.TrimSpace(text), a.Model, nil
}

func (a *AIHelper) callGemini(ctx context.Context, prompt string, jsonMode bool) (string, error) {
	endpoint := fmt.Sprintf("https://generativelanguage.googleapis.com/v1beta/models/%s:generateContent?key=%s", a.Model, a.APIKey)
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
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("gemini http %d", resp.StatusCode)
	}
	var out struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", err
	}
	if len(out.Candidates) == 0 || len(out.Candidates[0].Content.Parts) == 0 {
		return "", fmt.Errorf("empty gemini response")
	}
	return out.Candidates[0].Content.Parts[0].Text, nil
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
