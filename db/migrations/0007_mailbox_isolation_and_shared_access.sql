-- migrate:up
-- Additive migration for strict per-user mailbox isolation, admin pre-assignment,
-- shared mailbox access modes (all_users vs selected_users), and granular member permissions (read/send/manage).
-- Strict 5-role least-privilege grants on core; ZERO auth grants to email_readonly/email_explorer.

ALTER TABLE core.mailboxes
    ADD COLUMN IF NOT EXISTS shared_access_mode TEXT NOT NULL DEFAULT 'selected_users'
        CHECK (shared_access_mode IN ('all_users', 'selected_users')),
    ADD COLUMN IF NOT EXISTS assigned_email TEXT NOT NULL DEFAULT '';

-- Preserve visibility for any pre-existing shared mailboxes already live before this migration.
UPDATE core.mailboxes
SET shared_access_mode = 'all_users'
WHERE is_shared = TRUE AND shared_access_mode = 'selected_users';

CREATE INDEX IF NOT EXISTS idx_core_mailboxes_assigned_email
    ON core.mailboxes (lower(assigned_email))
    WHERE assigned_email <> '';

COMMENT ON COLUMN core.mailboxes.shared_access_mode IS 'Shared mailbox visibility: all_users (auto-accessible to all active users) or selected_users (explicit core.mailbox_members grants only).';
COMMENT ON COLUMN core.mailboxes.assigned_email IS 'Optional normalized user email for admin pre-assignment; automatically binds owner_user_id on that user first login.';

-- Upgrade core.mailbox_members.role from legacy (owner/member) to granular (read/send/manage).
ALTER TABLE core.mailbox_members
    DROP CONSTRAINT IF EXISTS mailbox_members_role_check;

UPDATE core.mailbox_members SET role = 'manage' WHERE role = 'owner';
UPDATE core.mailbox_members SET role = 'send' WHERE role = 'member';

ALTER TABLE core.mailbox_members
    ALTER COLUMN role SET DEFAULT 'send',
    ADD CONSTRAINT mailbox_members_role_check CHECK (role IN ('read', 'send', 'manage'));

COMMENT ON COLUMN core.mailbox_members.role IS 'Per-user shared mailbox permission: read (view only), send (read + compose/reply), or manage (read + send + settings/members).';

-- Least-privilege 5-role grants on schema core (zero auth grants to readonly/explorer).
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA core TO email_app, email_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA core TO email_app, email_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA core TO email_explorer, email_readonly;

-- migrate:down
ALTER TABLE core.mailbox_members
    DROP CONSTRAINT IF EXISTS mailbox_members_role_check;

UPDATE core.mailbox_members SET role = 'owner' WHERE role = 'manage';
UPDATE core.mailbox_members SET role = 'member' WHERE role IN ('read', 'send');

ALTER TABLE core.mailbox_members
    ALTER COLUMN role SET DEFAULT 'member',
    ADD CONSTRAINT mailbox_members_role_check CHECK (role IN ('owner', 'member'));

DROP INDEX IF EXISTS core.idx_core_mailboxes_assigned_email;

ALTER TABLE core.mailboxes
    DROP COLUMN IF EXISTS assigned_email,
    DROP COLUMN IF EXISTS shared_access_mode;
