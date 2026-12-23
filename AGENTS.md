# Agent Guide — Email

Built on `modular-web-app-platform` (Go + CSS @layer + SvelteKit 5 + PostgreSQL 16) — deployable identically to **Unraid**, **Cloudflare Containers**, **Cloud Run / AWS ECS**, or **local Docker / Podman (Windows, macOS, Linux)**.

## Invariants
- Never commit personal emails, domains, OAuth secrets, tunnel tokens, or `.env` files.
- Never use `{@html}` or `innerHTML` in `web/src/`.
- Keep platform plumbing inside `modular-web-app-platform`; put custom domain logic in `internal/domain/` and `web/src/routes/`.
- Keep the container stateless-ready (external Postgres `DATABASE_URL`, `MEDIA_BACKEND=s3` for cloud targets, `PORT` env support).
- Update `docs/DRIVE_ACCESS_GUIDE.md` and sync it to the app's Google Drive folder whenever UI routes or access instructions change.

## Local Checks
```bash
go vet -mod=vendor ./cmd/... ./internal/...
go test -mod=vendor -race ./cmd/... ./internal/...
npm --prefix web run lint && npm --prefix web run check && npm --prefix web run build
```
