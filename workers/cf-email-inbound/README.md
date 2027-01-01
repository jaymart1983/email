# Cloudflare Inbound Email Worker (`cf-email-inbound`)

Portable Cloudflare Email Routing Worker that receives inbound SMTP mail, parses MIME content and attachments via `postal-mime`, signs the JSON payload with HMAC-SHA256 (`X-CF-Email-Timestamp` + `X-CF-Email-Signature`), and POSTs it to `POST /webhooks/comms/cloudflare`.

## Setup & Deploy
```bash
cd workers/cf-email-inbound
npm install
cp wrangler.toml.example wrangler.toml
# Edit wrangler.toml -> set EMAIL_WEBHOOK_URL = "https://email.<your-domain>/webhooks/comms/cloudflare"
npx wrangler secret put CLOUDFLARE_EMAIL_WEBHOOK_SECRET
npx wrangler deploy
```

Then in Cloudflare Dashboard → **Email Routing** → **Routing Rules**, bind your catch-all (or specific addresses) to the `email-inbound-worker` Worker.
