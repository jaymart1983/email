package domain

import (
	"html"
	"net/mail"
	"regexp"
	"strings"
)

var (
	reSubjectPrefix  = regexp.MustCompile(`(?i)^\s*((re|fwd|fw)\s*(\[\d+\])?:\s*)+`)
	reWhitespace     = regexp.MustCompile(`\s+`)
	reDangerousBlock = regexp.MustCompile(`(?is)<\s*(script|style|iframe|object|embed|applet|form|input|button|textarea|select|meta|base|link)\b[^>]*>.*?<\s*/\s*(script|style|iframe|object|embed|applet|form|textarea|select)\s*>`)
	reDangerousVoid  = regexp.MustCompile(`(?is)<\s*(script|iframe|object|embed|applet|form|input|button|meta|base|link)\b[^>]*/?>`)
	reEventAttr      = regexp.MustCompile(`(?i)\s+on[a-z0-9_-]+\s*=\s*("[^"]*"|'[^']*'|[^\s>]+)`)
	reJSURL          = regexp.MustCompile(`(?i)(href|src|action|xlink:href)\s*=\s*("(\s*(javascript|vbscript|data\s*:\s*text/html)[^"]*)"|'(\s*(javascript|vbscript|data\s*:\s*text/html)[^']*)'|(\s*(javascript|vbscript):[^\s>]+))`)
	reRemoteImg      = regexp.MustCompile(`(?i)<img\b([^>]*?)\bsrc\s*=\s*("https?://[^"]+"|'https?://[^']+')([^>]*)>`)
	reAnchorOpen     = regexp.MustCompile(`(?i)<a\b([^>]*)>`)
	reTagStrip       = regexp.MustCompile(`(?s)<[^>]+>`)
)

// NormalizeSubject strips Re:/Fwd: prefixes and normalizes whitespace for conversation grouping.
func NormalizeSubject(subject string) string {
	s := strings.TrimSpace(subject)
	s = reSubjectPrefix.ReplaceAllString(s, "")
	s = reWhitespace.ReplaceAllString(s, " ")
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return "(no subject)"
	}
	return s
}

// MakeSnippet creates a clean single-line preview snippet from text or HTML body.
func MakeSnippet(textBody, htmlBody string, maxLen int) string {
	if maxLen <= 0 {
		maxLen = 140
	}
	src := strings.TrimSpace(textBody)
	if src == "" && htmlBody != "" {
		src = html.UnescapeString(reTagStrip.ReplaceAllString(reDangerousBlock.ReplaceAllString(htmlBody, " "), " "))
	}
	src = reWhitespace.ReplaceAllString(strings.TrimSpace(src), " ")
	runes := []rune(src)
	if len(runes) > maxLen {
		return strings.TrimSpace(string(runes[:maxLen-1])) + "…"
	}
	return src
}

// SanitizeEmailHTML removes active/script content, rewrites links to open safely in a new tab,
// and optionally blocks remote tracking images unless allowRemoteImages is true.
// Returns sanitized HTML fragment and whether remote images were detected.
func SanitizeEmailHTML(raw string, allowRemoteImages bool) (string, bool) {
	if strings.TrimSpace(raw) == "" {
		return "", false
	}
	s := reDangerousBlock.ReplaceAllString(raw, "")
	s = reDangerousVoid.ReplaceAllString(s, "")
	s = reEventAttr.ReplaceAllString(s, "")
	s = reJSURL.ReplaceAllString(s, `$1="#"`)

	hasRemote := reRemoteImg.MatchString(s)
	if hasRemote && !allowRemoteImages {
		s = reRemoteImg.ReplaceAllString(s, `<img$1 data-blocked-src=$2 alt="[Remote image blocked]"$3>`)
	}

	s = reAnchorOpen.ReplaceAllStringFunc(s, func(tag string) string {
		lower := strings.ToLower(tag)
		out := strings.TrimSuffix(tag, ">")
		if !strings.Contains(lower, "target=") {
			out += ` target="_blank"`
		}
		if !strings.Contains(lower, "rel=") {
			out += ` rel="noopener noreferrer"`
		}
		return out + ">"
	})

	return strings.TrimSpace(s), hasRemote
}

// TextToBasicHTML safely converts plain text into simple HTML paragraphs for outbound multipart email.
func TextToBasicHTML(text string) string {
	escaped := html.EscapeString(strings.TrimSpace(text))
	if escaped == "" {
		return ""
	}
	paras := strings.Split(escaped, "\n\n")
	var b strings.Builder
	b.WriteString(`<div style="font-family:system-ui,-apple-system,Segoe UI,Roboto,sans-serif;font-size:15px;line-height:1.55;color:#111827">`)
	for _, p := range paras {
		p = strings.ReplaceAll(p, "\n", "<br>")
		b.WriteString("<p style=\"margin:0 0 12px 0\">")
		b.WriteString(p)
		b.WriteString("</p>")
	}
	b.WriteString("</div>")
	return b.String()
}

// ParseAddress parses a raw RFC 5322 email address or bare address into Address.
func ParseAddress(raw string) Address {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Address{}
	}
	if a, err := mail.ParseAddress(raw); err == nil {
		return Address{
			Email: strings.ToLower(strings.TrimSpace(a.Address)),
			Name:  strings.TrimSpace(a.Name),
		}
	}
	return Address{Email: strings.ToLower(strings.Trim(raw, "<> "))}
}

// ParseAddressList parses a comma/semicolon-separated address list.
func ParseAddressList(raw string) []Address {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if list, err := mail.ParseAddressList(raw); err == nil {
		out := make([]Address, 0, len(list))
		for _, a := range list {
			out = append(out, Address{
				Email: strings.ToLower(strings.TrimSpace(a.Address)),
				Name:  strings.TrimSpace(a.Name),
			})
		}
		return out
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' })
	out := make([]Address, 0, len(parts))
	for _, p := range parts {
		addr := ParseAddress(p)
		if addr.Email != "" {
			out = append(out, addr)
		}
	}
	return out
}

// ParsedSearch breaks a Gmail-style search string (from:, to:, subject:, is:unread, is:starred, has:attachment, label:) into structured clauses.
type ParsedSearch struct {
	From           string
	To             string
	Subject        string
	Label          string
	IsUnread       bool
	IsStarred      bool
	HasAttachments bool
	FreeText       string
}

// ParseSearchQuery parses Gmail-style search operators.
func ParseSearchQuery(q string) ParsedSearch {
	var ps ParsedSearch
	var terms []string
	for _, tok := range strings.Fields(strings.TrimSpace(q)) {
		lower := strings.ToLower(tok)
		switch {
		case strings.HasPrefix(lower, "from:"):
			ps.From = strings.Trim(strings.TrimPrefix(lower, "from:"), `"'`)
		case strings.HasPrefix(lower, "to:"):
			ps.To = strings.Trim(strings.TrimPrefix(lower, "to:"), `"'`)
		case strings.HasPrefix(lower, "subject:"):
			ps.Subject = strings.Trim(strings.TrimPrefix(lower, "subject:"), `"'`)
		case strings.HasPrefix(lower, "label:"):
			ps.Label = strings.Trim(strings.TrimPrefix(lower, "label:"), `"'`)
		case lower == "is:unread":
			ps.IsUnread = true
		case lower == "is:starred":
			ps.IsStarred = true
		case lower == "has:attachment" || lower == "has:attachments":
			ps.HasAttachments = true
		default:
			terms = append(terms, tok)
		}
	}
	ps.FreeText = strings.TrimSpace(strings.Join(terms, " "))
	return ps
}
