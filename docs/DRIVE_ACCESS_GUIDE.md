# Email — Access & Operations Guide

*(Upload/update this document in the app's Google Drive folder for easy review — NEVER paste actual secret values here.)*

## 1. Live URLs & Deployment Target
- **Active Deployment Target:** *(Unraid / Cloudflare Containers / Cloud Run / Local Docker-Podman)*
- **Production UI:** `https://email.<domain>`
- **Preview UI:** `https://email-preview.<domain>`
- **MCP Endpoint:** `https://email.<domain>/mcp`
- **Health Check:** `https://email.<domain>/healthz`
- **Local Dev (Docker/Podman):** `http://127.0.0.1:8080` (`./ops/local-up.sh` or `./ops/local-up.ps1`)

## 2. UI Routes & Access
| Route | Purpose |
|---|---|
| `/` | Main Email workspace |
| `/assistant` | AI Threads & Confirm/Deny action approvals |
| `/settings` | Theme picker, Connected AI & MCP Clients, Personal Access Tokens |

## 3. Google Cloud OAuth Checklist
- Authorized Redirect URI (Prod): `https://email.<domain>/auth/google/callback`
- Authorized Redirect URI (Preview): `https://email-preview.<domain>/auth/google/callback`

## 4. Edge / Cloudflare Checklist
- **Unraid Tunnel:** `email.<domain>` → `http://app:8080`; cache bypass on `/mcp`, `/auth/*`, `/authorize`, `/token`, `/register`, `/.well-known/*`, `/api/*`; Cloudflare Access **OFF** on `/mcp` & `/.well-known/*`.
- **Cloudflare Containers:** Deployed from `ops/cloudflare/` via `wrangler deploy` (`instance_type: lite`, `sleepAfter: 10m`, external Postgres + R2 `MEDIA_BACKEND=s3`).

## 5. Required Environment Variables (Names Only — Never Paste Values)
- `EMAIL_APP_URL` (`APP_PUBLIC_ORIGIN`)
- `EMAIL_SESSION_SECRET` (`APP_SESSION_KEY`)
- `EMAIL_GOOGLE_CLIENT_ID` / `EMAIL_GOOGLE_CLIENT_SECRET`
- `EMAIL_AUTH_ALLOWED_EMAILS` / `EMAIL_AUTH_ADMIN_EMAILS`
- `DATABASE_URL` (local Postgres on Unraid/Docker-Podman, or Neon/Supabase/RDS for cloud)
- `EMAIL_CLOUDFLARE_TUNNEL_TOKEN` *(Unraid only)*
- `MEDIA_BACKEND` (`local` on Unraid/Docker-Podman; `s3` + `S3_ENDPOINT`/`S3_BUCKET`/`S3_ACCESS_KEY_ID`/`S3_SECRET_ACCESS_KEY` for R2/S3 in cloud)
- `JOB_CRON_SECRET` & `JOBS_DISABLE_INTERNAL_SCHEDULER=1` *(scale-to-zero cloud cron triggers)*
