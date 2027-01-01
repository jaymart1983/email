-- migrate:up
-- Additive migration for admin-configurable catch-all inbound mail routing (defaulting to catch-all@<domain>).
-- Strict 5-role least-privilege grants on core; ZERO auth grants to email_readonly/email_explorer.

CREATE TABLE IF NOT EXISTS core.mail_settings (
    id SMALLINT PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    catch_all_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    catch_all_mailbox_id UUID REFERENCES core.mailboxes(id) ON DELETE SET NULL,
    catch_all_address TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE core.mail_settings OWNER TO email_owner;
COMMENT ON TABLE core.mail_settings IS 'Singleton domain-level email routing settings managed by admins.';
COMMENT ON COLUMN core.mail_settings.catch_all_enabled IS 'Whether unmatched domain recipients route to the configured catch-all mailbox.';
COMMENT ON COLUMN core.mail_settings.catch_all_mailbox_id IS 'Optional target mailbox UUID for unmatched inbound mail.';
COMMENT ON COLUMN core.mail_settings.catch_all_address IS 'Configured catch-all address (empty falls back to catch-all@<active-domain>).';

-- Seed singleton row, preserving any pre-existing is_catch_all mailbox if configured.
INSERT INTO core.mail_settings (id, catch_all_enabled, catch_all_mailbox_id, catch_all_address)
SELECT
    1,
    TRUE,
    (SELECT id FROM core.mailboxes WHERE is_catch_all = TRUE ORDER BY created_at ASC LIMIT 1),
    coalesce((SELECT address FROM core.mailboxes WHERE is_catch_all = TRUE ORDER BY created_at ASC LIMIT 1), '')
ON CONFLICT (id) DO NOTHING;

-- Least-privilege 5-role grants on schema core (zero auth grants to readonly/explorer).
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA core TO email_app, email_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA core TO email_app, email_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA core TO email_explorer, email_readonly;

-- migrate:down
DROP TABLE IF EXISTS core.mail_settings;
