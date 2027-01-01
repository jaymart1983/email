# Email — Access & Operations Guide

*(Upload/update a domain-bound copy of this document in the app's Google Drive folder — NEVER paste actual secret values here.)*

## 1. Live URLs & Deployment Target
- **Active Deployment Target:** Unraid (Compose + dedicated `cloudflared` sidecar, zero host ports) — also portable to Cloudflare Containers, Cloud Run / ECS, or local Docker/Podman
- **Production UI & PWA:** `https://email.<domain>`
- **MCP Endpoint:** `https://email.<domain>/mcp`
- **Cloudflare Inbound Email Webhook:** `https://email.<domain>/webhooks/comms/cloudflare` (HMAC-SHA256 signed by `workers/cf-email-inbound`)
- **Telnyx Delivery Lifecycle Webhook:** `https://email.<domain>/webhooks/comms/email`
- **Health Check:** `https://email.<domain>/healthz`
- **Local Dev (Docker/Podman):** `http://127.0.0.1:8080` (`./ops/local-up.sh` or `./ops/local-up.ps1`)

## 2. UI Routes & Capabilities
| Route | Purpose |
|---|---|
| `/` | Gmail-style inbox workspace (first-sign-in personal `@<domain>` alias onboarding, separated My Mailboxes & Shared Mailboxes sidebar, threads, labels, stars, snooze, undo-send, attachments, split reader, AI summary & smart drafts, keyboard shortcuts `?`, live SSE) |
| `/assistant` | Conversational AI email assistant (`pkg/aithread`) |
| `/settings` | Personal `@<domain>` aliases, Admin shared mailboxes (`All Users` vs `Specific Users Only` with `read`/`send`/`manage` permissions), Admin ownership reassignment & email pre-assignment, catch-all toggle, filter rules, Light/Dark/Accent themes, Undo-Send delay, PWA Web Push notifications, Connected AI & MCP Clients, PATs |

## 3. Mobile & Desktop PWA Installation
- **iOS Safari:** Open `https://email.<domain>` → Share → **Add to Home Screen**.
- **Android Chrome / Desktop Chrome & Edge:** Open `https://email.<domain>` → click **Install App** in the address bar.
- Enable **Push Notifications** under `/settings` → **Appearance, Undo-Send & PWA Push**.

## 4. Google Cloud OAuth Checklist (Shared Homelab OIDC Client)
- Uses the single shared Homelab Google OAuth 2.0 Web Client (`HOMELAB_GOOGLE_CLIENT_ID` / `HOMELAB_GOOGLE_CLIENT_SECRET`).
- Authorized Redirect URI (Prod): `https://email.<domain>/auth/google/callback`
- Authorized Redirect URI (Preview): `https://email-preview.<domain>/auth/google/callback`

## 5. Cloudflare Tunnel & Telnyx Email Checklist
- **Cloudflare Tunnel:** `email.<domain>` → `http://app:8080` (catch-all `http_status:404`).
- **Cache Bypass:** `/mcp`, `/auth/*`, `/authorize`, `/token`, `/register`, `/revoke`, `/.well-known/*`, `/api/*`, `/webhooks/*`.
- **Cloudflare Access:** OFF on `/mcp`, `/.well-known/*`, and `/webhooks/*`.
- **Cloudflare Turnstile & SSO Handoff:** Optional Turnstile applies strictly to human Google sign-in (`/auth/google/start`) while `/mcp`, `/.well-known/*`, `/register`, `/token`, `/auth/sso/handoff`, and `/webhooks/*` stay exempt. Direct visits prompt for Google sign-in; cross-app SSO handoff enters via `/auth/sso/handoff` and outbound switching uses `/auth/sso/launch` + `/.well-known/jwks.json`.
- **Telnyx Email Domain (`<domain>`):** Ownership TXT, DKIM TXT (`telnyx1._domainkey`), MX (`10 mx.telnyx.com`), SPF (`v=spf1 include:spf.telnyx.com ~all`), DMARC (`_dmarc`), inbound catch-all enabled, domain webhook subscribed to `https://email.<domain>/webhooks/comms/email`.

## 6. Required Environment Variables (Names Only — Never Paste Values)
- `EMAIL_APP_URL` (`APP_PUBLIC_ORIGIN`)
- `EMAIL_DOMAIN`
- `EMAIL_SESSION_SECRET` (`APP_SESSION_KEY`)
- `HOMELAB_GOOGLE_CLIENT_ID` / `HOMELAB_GOOGLE_CLIENT_SECRET` *(shared Homelab Google OIDC client)*
- `EMAIL_AUTH_ALLOWED_EMAILS` / `EMAIL_AUTH_ADMIN_EMAILS` / `EMAIL_AUTH_DEFAULT_ROLE` / `EMAIL_AUTH_PROFILE_FIELDS` / `EMAIL_AUTH_SESSION_DAYS`
- `EMAIL_AUTH_PASSKEY_ENABLED` / `EMAIL_AUTH_EMAIL_OTP_ENABLED` / `EMAIL_AUTH_SMS_OTP_ENABLED` / `EMAIL_AUTH_TOTP_ENABLED`
- `EMAIL_AUTH_SSO_TRUSTED_ISSUERS` / `EMAIL_AUTH_SSO_APPS` / `EMAIL_AUTH_SSO_ALLOWED_TARGETS` / `EMAIL_AUTH_SSO_ISSUER_ENABLED` / `EMAIL_AUTH_START_RATE_LIMIT`
- `EMAIL_TURNSTILE_SITE_KEY` / `EMAIL_TURNSTILE_SECRET_KEY`
- `EMAIL_DB_PASSWORD` / `EMAIL_DB_APP_PASSWORD`
- `EMAIL_CLOUDFLARE_TUNNEL_TOKEN`
- `EMAIL_TELNYX_API_KEY` / `EMAIL_TELNYX_PUBLIC_KEY` / `EMAIL_TELNYX_DOMAIN_ID`
- `CLOUDFLARE_EMAIL_WEBHOOK_SECRET` *(shared HMAC-SHA256 secret with `workers/cf-email-inbound`)*
- `AUTH_POLICY_HUB_URL` / `AUTH_POLICY_TOKEN` / `EMAIL_AUTH_GOOGLE_ENABLED`
- `AI_PROVIDER` / `AI_BRIDGE_URL` / `AI_BRIDGE_TOKEN` *(multi-user `agy` bridge with automatic Gemini fallback)*
- `EMAIL_GEMINI_API_KEY` / `EMAIL_GEMINI_MODEL`
- `EMAIL_VAPID_PUBLIC_KEY` / `EMAIL_VAPID_PRIVATE_KEY` / `EMAIL_VAPID_SUBJECT`

## 7. Unraid Deployment & Backup Paths
- **Compose & Source:** `/mnt/user/appdata/email/src/ops/compose.yml`
- **Host Secrets (`chmod 600`):** `/mnt/user/appdata/email/env/email.env`
- **PostgreSQL NVMe Data:** `/mnt/cache/appdata/email/pgdata`
- **Attachments SSD Storage:** `/mnt/main/data/email`
- **30-Day Backups:** `/mnt/main/backups/email`
