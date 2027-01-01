package domain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresStore implements Store backed by PostgreSQL 16 (schema core).
type PostgresStore struct {
	pool *pgxpool.Pool
}

// NewPostgresStore creates a PostgresStore using pool.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

const pgMailboxAccessClause = `(
	(m.is_shared = FALSE AND m.owner_user_id = $1::uuid)
	OR (m.is_shared = TRUE AND m.shared_access_mode = 'all_users')
	OR (m.is_shared = TRUE AND EXISTS (SELECT 1 FROM core.mailbox_members mm WHERE mm.mailbox_id = m.id AND mm.user_id = $1::uuid))
)`

func (s *PostgresStore) ListUserMailboxes(ctx context.Context, userID string) ([]*Mailbox, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.id::text, m.address, m.display_name, coalesce(m.owner_user_id::text, ''),
		       m.assigned_email, m.is_shared, m.shared_access_mode, m.is_catch_all, m.is_default,
		       m.signature, m.telnyx_inbox_id, m.created_at, m.updated_at,
		       CASE
		         WHEN m.is_shared = FALSE AND m.owner_user_id = $1::uuid THEN 'owner'
		         WHEN EXISTS (SELECT 1 FROM core.mailbox_members mm WHERE mm.mailbox_id = m.id AND mm.user_id = $1::uuid)
		           THEN (SELECT mm.role FROM core.mailbox_members mm WHERE mm.mailbox_id = m.id AND mm.user_id = $1::uuid LIMIT 1)
		         WHEN m.is_shared = TRUE AND m.shared_access_mode = 'all_users' THEN 'send'
		         ELSE ''
		       END AS access_role,
		       (SELECT count(*) FROM core.threads t
		        WHERE t.mailbox_id = m.id AND t.folder = 'inbox' AND t.snoozed_until IS NULL AND t.unread_count > 0) AS unread_count
		FROM core.mailboxes m
		WHERE `+pgMailboxAccessClause+`
		ORDER BY m.is_shared ASC, m.is_default DESC, m.address ASC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Mailbox
	for rows.Next() {
		var m Mailbox
		if err := rows.Scan(&m.ID, &m.Address, &m.DisplayName, &m.OwnerUserID,
			&m.AssignedEmail, &m.IsShared, &m.SharedAccessMode, &m.IsCatchAll, &m.IsDefault,
			&m.Signature, &m.TelnyxInboxID, &m.CreatedAt, &m.UpdatedAt, &m.AccessRole, &m.UnreadCount); err != nil {
			return nil, err
		}
		out = append(out, &m)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListAllMailboxes(ctx context.Context) ([]*Mailbox, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.id::text, m.address, m.display_name, coalesce(m.owner_user_id::text, ''),
		       coalesce(u.email, ''), coalesce(u.display_name, ''), m.assigned_email,
		       m.is_shared, m.shared_access_mode, m.is_catch_all, m.is_default,
		       m.signature, m.telnyx_inbox_id, m.created_at, m.updated_at
		FROM core.mailboxes m
		LEFT JOIN auth.users u ON u.id = m.owner_user_id
		ORDER BY m.is_shared DESC, m.address ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Mailbox
	byID := make(map[string]*Mailbox)
	for rows.Next() {
		var m Mailbox
		if err := rows.Scan(&m.ID, &m.Address, &m.DisplayName, &m.OwnerUserID,
			&m.OwnerEmail, &m.OwnerName, &m.AssignedEmail,
			&m.IsShared, &m.SharedAccessMode, &m.IsCatchAll, &m.IsDefault,
			&m.Signature, &m.TelnyxInboxID, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, &m)
		byID[m.ID] = &m
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	mrows, err := s.pool.Query(ctx, `
		SELECT mm.mailbox_id::text, mm.user_id::text, coalesce(u.email, ''), coalesce(u.display_name, ''), mm.role, mm.created_at
		FROM core.mailbox_members mm
		LEFT JOIN auth.users u ON u.id = mm.user_id
		ORDER BY lower(coalesce(u.email, '')), mm.user_id
	`)
	if err == nil {
		for mrows.Next() {
			var mm MailboxMember
			if mrows.Scan(&mm.MailboxID, &mm.UserID, &mm.Email, &mm.DisplayName, &mm.Role, &mm.CreatedAt) == nil {
				if mb, ok := byID[mm.MailboxID]; ok {
					mb.Members = append(mb.Members, mm)
				}
			}
		}
		mrows.Close()
	}
	return out, nil
}

func (s *PostgresStore) GetMailbox(ctx context.Context, id string) (*Mailbox, error) {
	var m Mailbox
	err := s.pool.QueryRow(ctx, `
		SELECT id::text, address, display_name, coalesce(owner_user_id::text, ''),
		       assigned_email, is_shared, shared_access_mode, is_catch_all, is_default,
		       signature, telnyx_inbox_id, created_at, updated_at
		FROM core.mailboxes WHERE id = $1::uuid
	`, id).Scan(&m.ID, &m.Address, &m.DisplayName, &m.OwnerUserID,
		&m.AssignedEmail, &m.IsShared, &m.SharedAccessMode, &m.IsCatchAll, &m.IsDefault,
		&m.Signature, &m.TelnyxInboxID, &m.CreatedAt, &m.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if m.IsShared {
		m.Members, _ = s.ListMailboxMembers(ctx, m.ID)
	}
	return &m, nil
}

func (s *PostgresStore) GetMailboxByAddress(ctx context.Context, address string) (*Mailbox, error) {
	var m Mailbox
	err := s.pool.QueryRow(ctx, `
		SELECT id::text, address, display_name, coalesce(owner_user_id::text, ''),
		       assigned_email, is_shared, shared_access_mode, is_catch_all, is_default,
		       signature, telnyx_inbox_id, created_at, updated_at
		FROM core.mailboxes WHERE lower(address) = lower($1)
	`, strings.TrimSpace(address)).Scan(&m.ID, &m.Address, &m.DisplayName, &m.OwnerUserID,
		&m.AssignedEmail, &m.IsShared, &m.SharedAccessMode, &m.IsCatchAll, &m.IsDefault,
		&m.Signature, &m.TelnyxInboxID, &m.CreatedAt, &m.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func (s *PostgresStore) GetCatchAllMailbox(ctx context.Context) (*Mailbox, error) {
	var m Mailbox
	err := s.pool.QueryRow(ctx, `
		SELECT id::text, address, display_name, coalesce(owner_user_id::text, ''),
		       assigned_email, is_shared, shared_access_mode, is_catch_all, is_default,
		       signature, telnyx_inbox_id, created_at, updated_at
		FROM core.mailboxes WHERE is_catch_all = TRUE
		ORDER BY created_at ASC LIMIT 1
	`).Scan(&m.ID, &m.Address, &m.DisplayName, &m.OwnerUserID,
		&m.AssignedEmail, &m.IsShared, &m.SharedAccessMode, &m.IsCatchAll, &m.IsDefault,
		&m.Signature, &m.TelnyxInboxID, &m.CreatedAt, &m.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func (s *PostgresStore) CreateMailbox(ctx context.Context, m *Mailbox) (*Mailbox, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	ownerID := m.OwnerUserID
	assignedEmail := strings.ToLower(strings.TrimSpace(m.AssignedEmail))
	isDefault := m.IsDefault
	if m.IsShared {
		ownerID = ""
		assignedEmail = ""
		isDefault = false
	}
	accessMode := normalizeSharedAccessMode(m.SharedAccessMode)

	if m.IsCatchAll {
		if _, err := tx.Exec(ctx, `UPDATE core.mailboxes SET is_catch_all = FALSE WHERE is_catch_all = TRUE`); err != nil {
			return nil, err
		}
	}
	if isDefault && ownerID != "" {
		if _, err := tx.Exec(ctx, `UPDATE core.mailboxes SET is_default = FALSE WHERE is_shared = FALSE AND owner_user_id = $1::uuid`, ownerID); err != nil {
			return nil, err
		}
	}
	var out Mailbox
	err = tx.QueryRow(ctx, `
		INSERT INTO core.mailboxes (
			address, display_name, owner_user_id, assigned_email, is_shared, shared_access_mode,
			is_catch_all, is_default, signature, telnyx_inbox_id
		)
		VALUES (lower($1), $2, NULLIF($3, '')::uuid, $4, $5, $6, $7, $8, $9, $10)
		RETURNING id::text, address, display_name, coalesce(owner_user_id::text, ''),
		          assigned_email, is_shared, shared_access_mode, is_catch_all, is_default,
		          signature, telnyx_inbox_id, created_at, updated_at
	`, strings.TrimSpace(m.Address), m.DisplayName, ownerID, assignedEmail, m.IsShared, accessMode,
		m.IsCatchAll, isDefault, m.Signature, m.TelnyxInboxID).
		Scan(&out.ID, &out.Address, &out.DisplayName, &out.OwnerUserID,
			&out.AssignedEmail, &out.IsShared, &out.SharedAccessMode, &out.IsCatchAll, &out.IsDefault,
			&out.Signature, &out.TelnyxInboxID, &out.CreatedAt, &out.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if out.IsCatchAll {
		_, _ = s.pool.Exec(ctx, `
			INSERT INTO core.mail_settings (id, catch_all_enabled, catch_all_mailbox_id, catch_all_address, updated_at)
			VALUES (1, TRUE, $1::uuid, $2, now())
			ON CONFLICT (id) DO UPDATE SET
				catch_all_enabled = TRUE,
				catch_all_mailbox_id = EXCLUDED.catch_all_mailbox_id,
				catch_all_address = EXCLUDED.catch_all_address,
				updated_at = now()
		`, out.ID, out.Address)
	}
	return &out, nil
}

func (s *PostgresStore) UpdateMailbox(ctx context.Context, m *Mailbox) (*Mailbox, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	ownerID := m.OwnerUserID
	assignedEmail := strings.ToLower(strings.TrimSpace(m.AssignedEmail))
	isDefault := m.IsDefault
	if m.IsShared {
		ownerID = ""
		assignedEmail = ""
		isDefault = false
	}
	accessMode := normalizeSharedAccessMode(m.SharedAccessMode)

	if m.IsCatchAll {
		if _, err := tx.Exec(ctx, `UPDATE core.mailboxes SET is_catch_all = FALSE WHERE is_catch_all = TRUE AND id <> $1::uuid`, m.ID); err != nil {
			return nil, err
		}
	}
	if isDefault && ownerID != "" {
		if _, err := tx.Exec(ctx, `UPDATE core.mailboxes SET is_default = FALSE WHERE is_shared = FALSE AND owner_user_id = $1::uuid AND id <> $2::uuid`, ownerID, m.ID); err != nil {
			return nil, err
		}
	}
	var out Mailbox
	err = tx.QueryRow(ctx, `
		UPDATE core.mailboxes
		SET display_name = $2, signature = $3, is_shared = $4, shared_access_mode = $5,
		    is_catch_all = $6, is_default = $7,
		    owner_user_id = NULLIF($8, '')::uuid, assigned_email = $9,
		    telnyx_inbox_id = CASE WHEN $10 <> '' THEN $10 ELSE telnyx_inbox_id END,
		    updated_at = now()
		WHERE id = $1::uuid
		RETURNING id::text, address, display_name, coalesce(owner_user_id::text, ''),
		          assigned_email, is_shared, shared_access_mode, is_catch_all, is_default,
		          signature, telnyx_inbox_id, created_at, updated_at
	`, m.ID, m.DisplayName, m.Signature, m.IsShared, accessMode,
		m.IsCatchAll, isDefault, ownerID, assignedEmail, m.TelnyxInboxID).
		Scan(&out.ID, &out.Address, &out.DisplayName, &out.OwnerUserID,
			&out.AssignedEmail, &out.IsShared, &out.SharedAccessMode, &out.IsCatchAll, &out.IsDefault,
			&out.Signature, &out.TelnyxInboxID, &out.CreatedAt, &out.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if out.IsCatchAll {
		_, _ = s.pool.Exec(ctx, `
			INSERT INTO core.mail_settings (id, catch_all_enabled, catch_all_mailbox_id, catch_all_address, updated_at)
			VALUES (1, TRUE, $1::uuid, $2, now())
			ON CONFLICT (id) DO UPDATE SET
				catch_all_enabled = TRUE,
				catch_all_mailbox_id = EXCLUDED.catch_all_mailbox_id,
				catch_all_address = EXCLUDED.catch_all_address,
				updated_at = now()
		`, out.ID, out.Address)
	}
	if out.IsShared {
		out.Members, _ = s.ListMailboxMembers(ctx, out.ID)
	}
	return &out, nil
}

func (s *PostgresStore) DeleteMailbox(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM core.mailboxes WHERE id = $1::uuid`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) BindPreassignedMailboxes(ctx context.Context, userID, email string) (int, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if userID == "" || email == "" {
		return 0, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE core.mailboxes
		SET owner_user_id = $1::uuid, assigned_email = '', updated_at = now()
		WHERE is_shared = FALSE AND owner_user_id IS NULL AND lower(assigned_email) = lower($2)
	`, userID, email)
	if err != nil {
		return 0, err
	}
	bound := int(tag.RowsAffected())
	if bound > 0 {
		var hasDefault bool
		_ = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM core.mailboxes WHERE is_shared = FALSE AND owner_user_id = $1::uuid AND is_default = TRUE)`, userID).Scan(&hasDefault)
		if !hasDefault {
			_, _ = tx.Exec(ctx, `
				UPDATE core.mailboxes
				SET is_default = TRUE, updated_at = now()
				WHERE id = (
					SELECT id FROM core.mailboxes
					WHERE is_shared = FALSE AND owner_user_id = $1::uuid
					ORDER BY created_at ASC LIMIT 1
				)
			`, userID)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return bound, nil
}

func (s *PostgresStore) UserHasMailboxAccess(ctx context.Context, userID, mailboxID string) (bool, error) {
	role, err := s.UserMailboxRole(ctx, userID, mailboxID)
	return role != "", err
}

func (s *PostgresStore) UserMailboxRole(ctx context.Context, userID, mailboxID string) (string, error) {
	var role string
	err := s.pool.QueryRow(ctx, `
		SELECT CASE
			WHEN m.is_shared = FALSE AND m.owner_user_id = $1::uuid THEN 'owner'
			WHEN m.is_shared = TRUE AND EXISTS (SELECT 1 FROM core.mailbox_members mm WHERE mm.mailbox_id = m.id AND mm.user_id = $1::uuid)
				THEN (SELECT mm.role FROM core.mailbox_members mm WHERE mm.mailbox_id = m.id AND mm.user_id = $1::uuid LIMIT 1)
			WHEN m.is_shared = TRUE AND m.shared_access_mode = 'all_users' THEN 'send'
			ELSE ''
		END
		FROM core.mailboxes m
		WHERE m.id = $2::uuid
	`, userID, mailboxID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return role, err
}

func (s *PostgresStore) ListMailboxMembers(ctx context.Context, mailboxID string) ([]MailboxMember, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT mm.mailbox_id::text, mm.user_id::text, coalesce(u.email, ''), coalesce(u.display_name, ''), mm.role, mm.created_at
		FROM core.mailbox_members mm
		LEFT JOIN auth.users u ON u.id = mm.user_id
		WHERE mm.mailbox_id = $1::uuid
		ORDER BY lower(coalesce(u.email, '')), mm.user_id
	`, mailboxID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MailboxMember
	for rows.Next() {
		var mm MailboxMember
		if err := rows.Scan(&mm.MailboxID, &mm.UserID, &mm.Email, &mm.DisplayName, &mm.Role, &mm.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, mm)
	}
	return out, rows.Err()
}

func (s *PostgresStore) SetMailboxMembers(ctx context.Context, mailboxID string, members []MailboxMember) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM core.mailboxes WHERE id = $1::uuid)`, mailboxID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	if _, err := tx.Exec(ctx, `DELETE FROM core.mailbox_members WHERE mailbox_id = $1::uuid`, mailboxID); err != nil {
		return err
	}
	for _, mm := range members {
		uid := strings.TrimSpace(mm.UserID)
		if uid == "" {
			continue
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO core.mailbox_members (mailbox_id, user_id, role)
			VALUES ($1::uuid, $2::uuid, $3)
			ON CONFLICT (mailbox_id, user_id) DO UPDATE SET role = EXCLUDED.role
		`, mailboxID, uid, normalizeMemberRole(mm.Role)); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *PostgresStore) ListDirectoryUsers(ctx context.Context) ([]DirectoryUser, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, email, display_name, role, active
		FROM auth.users
		WHERE active = TRUE
		ORDER BY lower(display_name) ASC, lower(email) ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DirectoryUser
	for rows.Next() {
		var u DirectoryUser
		if err := rows.Scan(&u.ID, &u.Email, &u.DisplayName, &u.Role, &u.Active); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListMailboxUserIDs(ctx context.Context, mailboxID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id::text FROM auth.users
		WHERE active = TRUE AND (
			id IN (SELECT owner_user_id FROM core.mailboxes WHERE id = $1::uuid AND is_shared = FALSE AND owner_user_id IS NOT NULL)
			OR id IN (
				SELECT mm.user_id FROM core.mailbox_members mm
				JOIN core.mailboxes m ON m.id = mm.mailbox_id
				WHERE mm.mailbox_id = $1::uuid AND m.is_shared = TRUE
			)
			OR EXISTS (SELECT 1 FROM core.mailboxes WHERE id = $1::uuid AND is_shared = TRUE AND shared_access_mode = 'all_users')
		)
	`, mailboxID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *PostgresStore) GetCatchAllSettings(ctx context.Context) (*CatchAllSettings, error) {
	var out CatchAllSettings
	err := s.pool.QueryRow(ctx, `
		SELECT catch_all_enabled, coalesce(catch_all_mailbox_id::text, ''), catch_all_address, updated_at
		FROM core.mail_settings
		WHERE id = 1
	`).Scan(&out.Enabled, &out.MailboxID, &out.Address, &out.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return &CatchAllSettings{Enabled: true}, nil
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *PostgresStore) SaveCatchAllSettings(ctx context.Context, cfg *CatchAllSettings) (*CatchAllSettings, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	mbID := strings.TrimSpace(cfg.MailboxID)
	addr := strings.ToLower(strings.TrimSpace(cfg.Address))
	if !cfg.Enabled {
		mbID = ""
	}

	var out CatchAllSettings
	err = tx.QueryRow(ctx, `
		INSERT INTO core.mail_settings (id, catch_all_enabled, catch_all_mailbox_id, catch_all_address, updated_at)
		VALUES (1, $1, NULLIF($2, '')::uuid, $3, now())
		ON CONFLICT (id) DO UPDATE SET
			catch_all_enabled = EXCLUDED.catch_all_enabled,
			catch_all_mailbox_id = EXCLUDED.catch_all_mailbox_id,
			catch_all_address = EXCLUDED.catch_all_address,
			updated_at = now()
		RETURNING catch_all_enabled, coalesce(catch_all_mailbox_id::text, ''), catch_all_address, updated_at
	`, cfg.Enabled, mbID, addr).Scan(&out.Enabled, &out.MailboxID, &out.Address, &out.UpdatedAt)
	if err != nil {
		return nil, err
	}

	if _, err := tx.Exec(ctx, `UPDATE core.mailboxes SET is_catch_all = FALSE WHERE is_catch_all = TRUE`); err != nil {
		return nil, err
	}
	if out.Enabled && out.MailboxID != "" {
		if _, err := tx.Exec(ctx, `UPDATE core.mailboxes SET is_catch_all = TRUE, updated_at = now() WHERE id = $1::uuid`, out.MailboxID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *PostgresStore) ListLabels(ctx context.Context, userID string) ([]*Label, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT l.id::text, l.owner_user_id::text, l.name, l.color, l.created_at,
		       count(t.id) FILTER (WHERE t.folder NOT IN ('trash', 'spam')) AS thread_count,
		       count(t.id) FILTER (WHERE t.folder NOT IN ('trash', 'spam') AND t.unread_count > 0) AS unread_count
		FROM core.labels l
		LEFT JOIN core.thread_labels tl ON tl.label_id = l.id
		LEFT JOIN core.threads t ON t.id = tl.thread_id
		WHERE l.owner_user_id = $1::uuid
		GROUP BY l.id
		ORDER BY lower(l.name) ASC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Label
	for rows.Next() {
		var l Label
		if err := rows.Scan(&l.ID, &l.OwnerUserID, &l.Name, &l.Color, &l.CreatedAt, &l.ThreadCount, &l.UnreadCount); err != nil {
			return nil, err
		}
		out = append(out, &l)
	}
	return out, rows.Err()
}

func (s *PostgresStore) CreateLabel(ctx context.Context, l *Label) (*Label, error) {
	color := strings.TrimSpace(l.Color)
	if color == "" {
		color = "#1d4ed8"
	}
	var out Label
	err := s.pool.QueryRow(ctx, `
		INSERT INTO core.labels (owner_user_id, name, color)
		VALUES ($1::uuid, $2, $3)
		RETURNING id::text, owner_user_id::text, name, color, created_at
	`, l.OwnerUserID, strings.TrimSpace(l.Name), color).Scan(&out.ID, &out.OwnerUserID, &out.Name, &out.Color, &out.CreatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		return nil, err
	}
	return &out, nil
}

func (s *PostgresStore) DeleteLabel(ctx context.Context, userID, labelID string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM core.labels WHERE id = $1::uuid AND owner_user_id = $2::uuid`, labelID, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) ListThreads(ctx context.Context, f ThreadListFilter) ([]*Thread, error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	ps := ParseSearchQuery(f.Query)

	conds := []string{pgMailboxAccessClause}
	args := []any{f.UserID}
	argIdx := 2
	addArg := func(v any) string {
		args = append(args, v)
		s := fmt.Sprintf("$%d", argIdx)
		argIdx++
		return s
	}

	if f.MailboxID != "" {
		conds = append(conds, fmt.Sprintf("t.mailbox_id = %s::uuid", addArg(f.MailboxID)))
	}
	if f.LabelID != "" {
		conds = append(conds, fmt.Sprintf("EXISTS (SELECT 1 FROM core.thread_labels tl WHERE tl.thread_id = t.id AND tl.label_id = %s::uuid)", addArg(f.LabelID)))
		conds = append(conds, "t.folder NOT IN ('trash', 'spam')")
	} else if f.Query == "" {
		conds = append(conds, folderSQLCond(f.Folder))
	} else {
		if f.Folder != "" && f.Folder != "all" {
			conds = append(conds, folderSQLCond(f.Folder))
		} else {
			conds = append(conds, "t.folder NOT IN ('trash', 'spam')")
		}
	}
	if f.UnreadOnly || ps.IsUnread {
		conds = append(conds, "t.unread_count > 0")
	}
	if ps.IsStarred {
		conds = append(conds, "t.is_starred = TRUE")
	}
	if f.HasAttachments || ps.HasAttachments {
		conds = append(conds, "t.has_attachments = TRUE")
	}
	if ps.Label != "" {
		conds = append(conds, fmt.Sprintf(`EXISTS (
			SELECT 1 FROM core.thread_labels tl
			JOIN core.labels l ON l.id = tl.label_id
			WHERE tl.thread_id = t.id AND lower(l.name) = lower(%s)
		)`, addArg(ps.Label)))
	}
	if ps.Subject != "" {
		conds = append(conds, fmt.Sprintf("t.subject ILIKE %s", addArg("%"+ps.Subject+"%")))
	}
	if ps.From != "" {
		conds = append(conds, fmt.Sprintf("EXISTS (SELECT 1 FROM core.messages msg WHERE msg.thread_id = t.id AND (msg.from_address ILIKE %s OR msg.from_name ILIKE %s))", addArg("%"+ps.From+"%"), addArg("%"+ps.From+"%")))
	}
	if ps.To != "" {
		conds = append(conds, fmt.Sprintf("EXISTS (SELECT 1 FROM core.messages msg WHERE msg.thread_id = t.id AND msg.to_addresses::text ILIKE %s)", addArg("%"+ps.To+"%")))
	}
	if ps.FreeText != "" {
		p := addArg(ps.FreeText)
		pLike := addArg("%" + ps.FreeText + "%")
		conds = append(conds, fmt.Sprintf(`(
			t.subject ILIKE %s OR t.snippet ILIKE %s OR EXISTS (
				SELECT 1 FROM core.messages msg
				WHERE msg.thread_id = t.id
				  AND (msg.search_tsv @@ websearch_to_tsquery('english', %s) OR msg.from_address ILIKE %s OR msg.text_body ILIKE %s)
			)
		)`, pLike, pLike, p, pLike, pLike))
	}

	limitParam := addArg(f.Limit)
	offsetParam := addArg(f.Offset)

	query := fmt.Sprintf(`
		SELECT t.id::text, t.mailbox_id::text, m.address, t.subject, t.normalized_subject,
		       t.snippet, t.participants, t.message_count, t.unread_count, t.is_starred,
		       t.is_important, t.has_attachments, t.folder, t.snoozed_until,
		       coalesce((SELECT array_agg(tl.label_id::text ORDER BY tl.label_id) FROM core.thread_labels tl WHERE tl.thread_id = t.id), '{}'),
		       t.last_message_at, t.created_at, t.updated_at
		FROM core.threads t
		JOIN core.mailboxes m ON m.id = t.mailbox_id
		WHERE %s
		ORDER BY t.last_message_at DESC
		LIMIT %s OFFSET %s
	`, strings.Join(conds, " AND "), limitParam, offsetParam)

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*Thread, 0)
	for rows.Next() {
		t, err := scanThread(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func folderSQLCond(folder string) string {
	switch strings.ToLower(folder) {
	case "", "inbox":
		return "t.folder = 'inbox' AND t.snoozed_until IS NULL"
	case "starred":
		return "t.is_starred = TRUE AND t.folder NOT IN ('trash', 'spam')"
	case "snoozed":
		return "t.snoozed_until IS NOT NULL AND t.folder NOT IN ('trash', 'spam')"
	case "sent":
		return "t.folder = 'sent'"
	case "drafts":
		return "t.folder = 'drafts'"
	case "archive":
		return "t.folder = 'archive'"
	case "spam":
		return "t.folder = 'spam'"
	case "trash":
		return "t.folder = 'trash'"
	case "all":
		return "t.folder NOT IN ('trash', 'spam')"
	default:
		return "t.folder = 'inbox' AND t.snoozed_until IS NULL"
	}
}

func scanThread(row pgx.Row) (*Thread, error) {
	var t Thread
	var partsRaw []byte
	if err := row.Scan(&t.ID, &t.MailboxID, &t.MailboxAddress, &t.Subject, &t.NormalizedSubject,
		&t.Snippet, &partsRaw, &t.MessageCount, &t.UnreadCount, &t.IsStarred,
		&t.IsImportant, &t.HasAttachments, &t.Folder, &t.SnoozedUntil,
		&t.LabelIDs, &t.LastMessageAt, &t.CreatedAt, &t.UpdatedAt); err != nil {
		return nil, err
	}
	_ = json.Unmarshal(partsRaw, &t.Participants)
	if t.Participants == nil {
		t.Participants = []Address{}
	}
	if t.LabelIDs == nil {
		t.LabelIDs = []string{}
	}
	return &t, nil
}

func (s *PostgresStore) GetFolderCounts(ctx context.Context, userID, mailboxID string) (*FolderCounts, error) {
	fc := &FolderCounts{
		LabelUnreads:  make(map[string]int),
		MailboxUnread: make(map[string]int),
	}

	mbFilter := ""
	args := []any{userID}
	if mailboxID != "" {
		mbFilter = "AND t.mailbox_id = $2::uuid"
		args = append(args, mailboxID)
	}
	err := s.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT
			count(*) FILTER (WHERE t.folder = 'inbox' AND t.snoozed_until IS NULL),
			count(*) FILTER (WHERE t.folder = 'inbox' AND t.snoozed_until IS NULL AND t.unread_count > 0),
			count(*) FILTER (WHERE t.is_starred = TRUE AND t.folder NOT IN ('trash', 'spam')),
			count(*) FILTER (WHERE t.snoozed_until IS NOT NULL AND t.folder NOT IN ('trash', 'spam')),
			count(*) FILTER (WHERE t.folder = 'sent'),
			count(*) FILTER (WHERE t.folder = 'drafts'),
			count(*) FILTER (WHERE t.folder NOT IN ('trash', 'spam')),
			count(*) FILTER (WHERE t.folder = 'spam'),
			count(*) FILTER (WHERE t.folder = 'trash')
		FROM core.threads t
		JOIN core.mailboxes m ON m.id = t.mailbox_id
		WHERE ` + pgMailboxAccessClause + `
		%s
	`, mbFilter), args...).Scan(
		&fc.Inbox, &fc.InboxUnread, &fc.Starred, &fc.Snoozed, &fc.Sent, &fc.Drafts, &fc.All, &fc.Spam, &fc.Trash,
	)
	if err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx, `
		SELECT t.mailbox_id::text, count(*)
		FROM core.threads t
		JOIN core.mailboxes m ON m.id = t.mailbox_id
		WHERE `+pgMailboxAccessClause+`
		  AND t.folder = 'inbox' AND t.snoozed_until IS NULL AND t.unread_count > 0
		GROUP BY t.mailbox_id
	`, userID)
	if err == nil {
		for rows.Next() {
			var mid string
			var cnt int
			if rows.Scan(&mid, &cnt) == nil {
				fc.MailboxUnread[mid] = cnt
			}
		}
		rows.Close()
	}

	lrows, err := s.pool.Query(ctx, `
		SELECT tl.label_id::text, count(*)
		FROM core.thread_labels tl
		JOIN core.labels l ON l.id = tl.label_id
		JOIN core.threads t ON t.id = tl.thread_id
		WHERE l.owner_user_id = $1::uuid AND t.folder NOT IN ('trash', 'spam') AND t.unread_count > 0
		GROUP BY tl.label_id
	`, userID)
	if err == nil {
		for lrows.Next() {
			var lid string
			var cnt int
			if lrows.Scan(&lid, &cnt) == nil {
				fc.LabelUnreads[lid] = cnt
			}
		}
		lrows.Close()
	}

	return fc, nil
}

func (s *PostgresStore) GetThread(ctx context.Context, threadID string) (*ThreadDetail, error) {
	t, err := scanThread(s.pool.QueryRow(ctx, `
		SELECT t.id::text, t.mailbox_id::text, m.address, t.subject, t.normalized_subject,
		       t.snippet, t.participants, t.message_count, t.unread_count, t.is_starred,
		       t.is_important, t.has_attachments, t.folder, t.snoozed_until,
		       coalesce((SELECT array_agg(tl.label_id::text ORDER BY tl.label_id) FROM core.thread_labels tl WHERE tl.thread_id = t.id), '{}'),
		       t.last_message_at, t.created_at, t.updated_at
		FROM core.threads t
		JOIN core.mailboxes m ON m.id = t.mailbox_id
		WHERE t.id = $1::uuid
	`, threadID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id::text, thread_id::text, mailbox_id::text, direction, rfc_message_id, in_reply_to,
		       references_ids, telnyx_message_id, from_address, from_name, to_addresses, cc_addresses,
		       bcc_addresses, reply_to, subject, text_body, html_body, sanitized_html, snippet,
		       is_read, is_starred, is_draft, delivery_status, delivery_error, scheduled_at,
		       undo_until, sent_at, received_at, created_at, updated_at
		FROM core.messages
		WHERE thread_id = $1::uuid
		ORDER BY created_at ASC
	`, threadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var msgs []*Message
	msgMap := make(map[string]*Message)
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		msgs = append(msgs, m)
		msgMap[m.ID] = m
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if len(msgs) > 0 {
		arows, err := s.pool.Query(ctx, `
			SELECT a.id::text, a.message_id::text, a.media_asset_id, a.filename, a.content_type,
			       a.byte_size, a.content_id, a.disposition, a.external_url, a.created_at
			FROM core.attachments a
			JOIN core.messages m ON m.id = a.message_id
			WHERE m.thread_id = $1::uuid
			ORDER BY a.created_at ASC
		`, threadID)
		if err == nil {
			for arows.Next() {
				var a Attachment
				if arows.Scan(&a.ID, &a.MessageID, &a.MediaAssetID, &a.Filename, &a.ContentType,
					&a.ByteSize, &a.ContentID, &a.Disposition, &a.ExternalURL, &a.CreatedAt) == nil {
					if m, ok := msgMap[a.MessageID]; ok {
						m.Attachments = append(m.Attachments, a)
					}
				}
			}
			arows.Close()
		}
	}

	return &ThreadDetail{Thread: t, Messages: msgs}, nil
}

func scanMessage(row pgx.Row) (*Message, error) {
	var m Message
	var toRaw, ccRaw, bccRaw []byte
	if err := row.Scan(&m.ID, &m.ThreadID, &m.MailboxID, &m.Direction, &m.RFCMessageID, &m.InReplyTo,
		&m.ReferencesIDs, &m.TelnyxMessageID, &m.FromAddress, &m.FromName, &toRaw, &ccRaw,
		&bccRaw, &m.ReplyTo, &m.Subject, &m.TextBody, &m.HTMLBody, &m.SanitizedHTML, &m.Snippet,
		&m.IsRead, &m.IsStarred, &m.IsDraft, &m.DeliveryStatus, &m.DeliveryError, &m.ScheduledAt,
		&m.UndoUntil, &m.SentAt, &m.ReceivedAt, &m.CreatedAt, &m.UpdatedAt); err != nil {
		return nil, err
	}
	_ = json.Unmarshal(toRaw, &m.To)
	_ = json.Unmarshal(ccRaw, &m.Cc)
	_ = json.Unmarshal(bccRaw, &m.Bcc)
	if m.To == nil {
		m.To = []Address{}
	}
	m.HasRemoteImages = strings.Contains(m.SanitizedHTML, "data-blocked-src=")
	return &m, nil
}

func (s *PostgresStore) FindThreadForInbound(ctx context.Context, mailboxID, inReplyTo string, refs []string, normSubject string) (*Thread, error) {
	needles := make([]string, 0, len(refs)+1)
	if strings.TrimSpace(inReplyTo) != "" {
		needles = append(needles, strings.TrimSpace(inReplyTo))
	}
	for _, r := range refs {
		if strings.TrimSpace(r) != "" {
			needles = append(needles, strings.TrimSpace(r))
		}
	}
	if len(needles) > 0 {
		var tid string
		err := s.pool.QueryRow(ctx, `
			SELECT thread_id::text FROM core.messages
			WHERE mailbox_id = $1::uuid AND rfc_message_id = ANY($2)
			ORDER BY created_at DESC LIMIT 1
		`, mailboxID, needles).Scan(&tid)
		if err == nil && tid != "" {
			detail, err := s.GetThread(ctx, tid)
			if err == nil {
				return detail.Thread, nil
			}
		}
	}
	if normSubject != "" && normSubject != "(no subject)" {
		var tid string
		err := s.pool.QueryRow(ctx, `
			SELECT id::text FROM core.threads
			WHERE mailbox_id = $1::uuid AND normalized_subject = $2
			  AND folder <> 'trash' AND last_message_at > now() - interval '14 days'
			ORDER BY last_message_at DESC LIMIT 1
		`, mailboxID, normSubject).Scan(&tid)
		if err == nil && tid != "" {
			detail, err := s.GetThread(ctx, tid)
			if err == nil {
				return detail.Thread, nil
			}
		}
	}
	return nil, ErrNotFound
}

func (s *PostgresStore) CreateThread(ctx context.Context, t *Thread) (*Thread, error) {
	partsRaw, _ := json.Marshal(t.Participants)
	if len(partsRaw) == 0 {
		partsRaw = []byte("[]")
	}
	var id string
	err := s.pool.QueryRow(ctx, `
		INSERT INTO core.threads (mailbox_id, subject, normalized_subject, snippet, participants,
		                          message_count, unread_count, is_starred, is_important, has_attachments,
		                          folder, snoozed_until, last_message_at)
		VALUES ($1::uuid, $2, $3, $4, $5::jsonb, $6, $7, $8, $9, $10, $11, $12, coalesce($13, now()))
		RETURNING id::text
	`, t.MailboxID, t.Subject, t.NormalizedSubject, t.Snippet, partsRaw,
		t.MessageCount, t.UnreadCount, t.IsStarred, t.IsImportant, t.HasAttachments,
		firstNonEmpty(t.Folder, "inbox"), t.SnoozedUntil, nullableTime(t.LastMessageAt)).Scan(&id)
	if err != nil {
		return nil, err
	}
	detail, err := s.GetThread(ctx, id)
	if err != nil {
		return nil, err
	}
	return detail.Thread, nil
}

func nullableTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func (s *PostgresStore) UpdateThread(ctx context.Context, t *Thread) error {
	partsRaw, _ := json.Marshal(t.Participants)
	if len(partsRaw) == 0 {
		partsRaw = []byte("[]")
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE core.threads
		SET subject = $2, normalized_subject = $3, snippet = $4, participants = $5::jsonb,
		    message_count = $6, unread_count = $7, is_starred = $8, is_important = $9,
		    has_attachments = $10, folder = $11, snoozed_until = $12, last_message_at = $13,
		    updated_at = now()
		WHERE id = $1::uuid
	`, t.ID, t.Subject, t.NormalizedSubject, t.Snippet, partsRaw,
		t.MessageCount, t.UnreadCount, t.IsStarred, t.IsImportant, t.HasAttachments,
		t.Folder, t.SnoozedUntil, t.LastMessageAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) DeleteThread(ctx context.Context, threadID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM core.threads WHERE id = $1::uuid`, threadID)
	return err
}

func (s *PostgresStore) SetThreadLabel(ctx context.Context, threadID, labelID string, add bool) error {
	if add {
		_, err := s.pool.Exec(ctx, `INSERT INTO core.thread_labels (thread_id, label_id) VALUES ($1::uuid, $2::uuid) ON CONFLICT DO NOTHING`, threadID, labelID)
		return err
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM core.thread_labels WHERE thread_id = $1::uuid AND label_id = $2::uuid`, threadID, labelID)
	return err
}

func (s *PostgresStore) MarkThreadRead(ctx context.Context, threadID string, isRead bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `UPDATE core.messages SET is_read = $2, updated_at = now() WHERE thread_id = $1::uuid`, threadID, isRead); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE core.threads
		SET unread_count = (SELECT count(*) FROM core.messages WHERE thread_id = $1::uuid AND is_read = FALSE AND is_draft = FALSE),
		    updated_at = now()
		WHERE id = $1::uuid
	`, threadID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *PostgresStore) GetMessage(ctx context.Context, messageID string) (*Message, error) {
	m, err := scanMessage(s.pool.QueryRow(ctx, `
		SELECT id::text, thread_id::text, mailbox_id::text, direction, rfc_message_id, in_reply_to,
		       references_ids, telnyx_message_id, from_address, from_name, to_addresses, cc_addresses,
		       bcc_addresses, reply_to, subject, text_body, html_body, sanitized_html, snippet,
		       is_read, is_starred, is_draft, delivery_status, delivery_error, scheduled_at,
		       undo_until, sent_at, received_at, created_at, updated_at
		FROM core.messages WHERE id = $1::uuid
	`, messageID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	arows, err := s.pool.Query(ctx, `
		SELECT id::text, message_id::text, media_asset_id, filename, content_type,
		       byte_size, content_id, disposition, external_url, created_at
		FROM core.attachments WHERE message_id = $1::uuid ORDER BY created_at ASC
	`, messageID)
	if err == nil {
		for arows.Next() {
			var a Attachment
			if arows.Scan(&a.ID, &a.MessageID, &a.MediaAssetID, &a.Filename, &a.ContentType,
				&a.ByteSize, &a.ContentID, &a.Disposition, &a.ExternalURL, &a.CreatedAt) == nil {
				m.Attachments = append(m.Attachments, a)
			}
		}
		arows.Close()
	}
	return m, nil
}

func (s *PostgresStore) GetMessageByRFCID(ctx context.Context, mailboxID, rfcMessageID string) (*Message, error) {
	if strings.TrimSpace(rfcMessageID) == "" {
		return nil, ErrNotFound
	}
	var id string
	err := s.pool.QueryRow(ctx, `SELECT id::text FROM core.messages WHERE mailbox_id = $1::uuid AND rfc_message_id = $2 LIMIT 1`, mailboxID, rfcMessageID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.GetMessage(ctx, id)
}

func (s *PostgresStore) GetMessageByTelnyxID(ctx context.Context, telnyxMessageID string) (*Message, error) {
	if strings.TrimSpace(telnyxMessageID) == "" {
		return nil, ErrNotFound
	}
	var id string
	err := s.pool.QueryRow(ctx, `SELECT id::text FROM core.messages WHERE telnyx_message_id = $1 LIMIT 1`, telnyxMessageID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.GetMessage(ctx, id)
}

func (s *PostgresStore) SaveMessage(ctx context.Context, m *Message) (*Message, error) {
	toRaw, _ := json.Marshal(m.To)
	ccRaw, _ := json.Marshal(m.Cc)
	bccRaw, _ := json.Marshal(m.Bcc)
	if len(toRaw) == 0 || string(toRaw) == "null" {
		toRaw = []byte("[]")
	}
	if len(ccRaw) == 0 || string(ccRaw) == "null" {
		ccRaw = []byte("[]")
	}
	if len(bccRaw) == 0 || string(bccRaw) == "null" {
		bccRaw = []byte("[]")
	}
	refs := m.ReferencesIDs
	if refs == nil {
		refs = []string{}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO core.messages (
			thread_id, mailbox_id, direction, rfc_message_id, in_reply_to, references_ids,
			telnyx_message_id, from_address, from_name, to_addresses, cc_addresses, bcc_addresses,
			reply_to, subject, text_body, html_body, sanitized_html, snippet,
			is_read, is_starred, is_draft, delivery_status, delivery_error,
			scheduled_at, undo_until, sent_at, received_at
		) VALUES (
			$1::uuid, $2::uuid, $3, $4, $5, $6,
			$7, $8, $9, $10::jsonb, $11::jsonb, $12::jsonb,
			$13, $14, $15, $16, $17, $18,
			$19, $20, $21, $22, $23,
			$24, $25, $26, $27
		)
		RETURNING id::text
	`, m.ThreadID, m.MailboxID, m.Direction, m.RFCMessageID, m.InReplyTo, refs,
		m.TelnyxMessageID, m.FromAddress, m.FromName, toRaw, ccRaw, bccRaw,
		m.ReplyTo, m.Subject, m.TextBody, m.HTMLBody, m.SanitizedHTML, m.Snippet,
		m.IsRead, m.IsStarred, m.IsDraft, m.DeliveryStatus, m.DeliveryError,
		m.ScheduledAt, m.UndoUntil, m.SentAt, m.ReceivedAt).Scan(&id)
	if err != nil {
		return nil, err
	}
	for _, att := range m.Attachments {
		if _, err := tx.Exec(ctx, `
			INSERT INTO core.attachments (message_id, media_asset_id, filename, content_type, byte_size, content_id, disposition, external_url)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8)
		`, id, att.MediaAssetID, att.Filename, firstNonEmpty(att.ContentType, "application/octet-stream"), att.ByteSize, att.ContentID, firstNonEmpty(att.Disposition, "attachment"), att.ExternalURL); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.GetMessage(ctx, id)
}

func (s *PostgresStore) UpdateMessage(ctx context.Context, m *Message) error {
	toRaw, _ := json.Marshal(m.To)
	ccRaw, _ := json.Marshal(m.Cc)
	bccRaw, _ := json.Marshal(m.Bcc)
	if len(toRaw) == 0 || string(toRaw) == "null" {
		toRaw = []byte("[]")
	}
	if len(ccRaw) == 0 || string(ccRaw) == "null" {
		ccRaw = []byte("[]")
	}
	if len(bccRaw) == 0 || string(bccRaw) == "null" {
		bccRaw = []byte("[]")
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE core.messages
		SET telnyx_message_id = $2, to_addresses = $3::jsonb, cc_addresses = $4::jsonb, bcc_addresses = $5::jsonb,
		    reply_to = $6, subject = $7, text_body = $8, html_body = $9, sanitized_html = $10, snippet = $11,
		    is_read = $12, is_starred = $13, is_draft = $14, delivery_status = $15, delivery_error = $16,
		    scheduled_at = $17, undo_until = $18, sent_at = $19, updated_at = now()
		WHERE id = $1::uuid
	`, m.ID, m.TelnyxMessageID, toRaw, ccRaw, bccRaw,
		m.ReplyTo, m.Subject, m.TextBody, m.HTMLBody, m.SanitizedHTML, m.Snippet,
		m.IsRead, m.IsStarred, m.IsDraft, m.DeliveryStatus, m.DeliveryError,
		m.ScheduledAt, m.UndoUntil, m.SentAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) DeleteMessage(ctx context.Context, messageID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM core.messages WHERE id = $1::uuid`, messageID)
	return err
}

func (s *PostgresStore) ListDueOutboundMessages(ctx context.Context, now time.Time) ([]*Message, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id::text FROM core.messages
		WHERE (delivery_status = 'pending_undo' AND undo_until IS NOT NULL AND undo_until <= $1)
		   OR (delivery_status = 'scheduled' AND scheduled_at IS NOT NULL AND scheduled_at <= $1 AND telnyx_message_id = '')
		ORDER BY created_at ASC LIMIT 25
	`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	var out []*Message
	for _, id := range ids {
		if m, err := s.GetMessage(ctx, id); err == nil {
			out = append(out, m)
		}
	}
	return out, nil
}

func (s *PostgresStore) WakeSnoozedThreads(ctx context.Context, now time.Time) ([]*Thread, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE core.threads
		SET snoozed_until = NULL,
		    folder = 'inbox',
		    unread_count = GREATEST(unread_count, 1),
		    last_message_at = $1,
		    updated_at = $1
		WHERE snoozed_until IS NOT NULL AND snoozed_until <= $1
		RETURNING id::text
	`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	var woken []*Thread
	for _, id := range ids {
		if d, err := s.GetThread(ctx, id); err == nil {
			woken = append(woken, d.Thread)
		}
	}
	return woken, nil
}

func (s *PostgresStore) RecomputeThreadStats(ctx context.Context, threadID string) (*Thread, error) {
	detail, err := s.GetThread(ctx, threadID)
	if err != nil {
		return nil, err
	}
	t := detail.Thread
	t.MessageCount = len(detail.Messages)
	t.UnreadCount = 0
	t.HasAttachments = false
	seen := make(map[string]bool)
	var parts []Address
	for _, m := range detail.Messages {
		if !m.IsRead && !m.IsDraft {
			t.UnreadCount++
		}
		if len(m.Attachments) > 0 {
			t.HasAttachments = true
		}
		if m.FromAddress != "" && !seen[m.FromAddress] {
			seen[m.FromAddress] = true
			parts = append(parts, Address{Email: m.FromAddress, Name: m.FromName})
		}
		for _, a := range m.To {
			if a.Email != "" && !seen[a.Email] {
				seen[a.Email] = true
				parts = append(parts, a)
			}
		}
	}
	t.Participants = parts
	if len(detail.Messages) > 0 {
		last := detail.Messages[len(detail.Messages)-1]
		t.Snippet = last.Snippet
		t.LastMessageAt = last.CreatedAt
		if last.Subject != "" {
			t.Subject = last.Subject
			t.NormalizedSubject = NormalizeSubject(last.Subject)
		}
	}
	if err := s.UpdateThread(ctx, t); err != nil {
		return nil, err
	}
	return t, nil
}

func (s *PostgresStore) ListFilterRules(ctx context.Context, userID string) ([]*FilterRule, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, owner_user_id::text, name, match_from, match_to, match_subject, match_text,
		       coalesce(action_label_id::text, ''), action_archive, action_star, action_mark_read,
		       action_folder, enabled, created_at
		FROM core.filter_rules WHERE owner_user_id = $1::uuid ORDER BY created_at ASC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*FilterRule
	for rows.Next() {
		var r FilterRule
		if err := rows.Scan(&r.ID, &r.OwnerUserID, &r.Name, &r.MatchFrom, &r.MatchTo, &r.MatchSubject, &r.MatchText,
			&r.ActionLabelID, &r.ActionArchive, &r.ActionStar, &r.ActionMarkRead, &r.ActionFolder, &r.Enabled, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, &r)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListAllEnabledFilterRules(ctx context.Context) ([]*FilterRule, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, owner_user_id::text, name, match_from, match_to, match_subject, match_text,
		       coalesce(action_label_id::text, ''), action_archive, action_star, action_mark_read,
		       action_folder, enabled, created_at
		FROM core.filter_rules WHERE enabled = TRUE ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*FilterRule
	for rows.Next() {
		var r FilterRule
		if err := rows.Scan(&r.ID, &r.OwnerUserID, &r.Name, &r.MatchFrom, &r.MatchTo, &r.MatchSubject, &r.MatchText,
			&r.ActionLabelID, &r.ActionArchive, &r.ActionStar, &r.ActionMarkRead, &r.ActionFolder, &r.Enabled, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, &r)
	}
	return out, rows.Err()
}

func (s *PostgresStore) CreateFilterRule(ctx context.Context, r *FilterRule) (*FilterRule, error) {
	var out FilterRule
	err := s.pool.QueryRow(ctx, `
		INSERT INTO core.filter_rules (
			owner_user_id, name, match_from, match_to, match_subject, match_text,
			action_label_id, action_archive, action_star, action_mark_read, action_folder, enabled
		) VALUES ($1::uuid, $2, $3, $4, $5, $6, NULLIF($7, '')::uuid, $8, $9, $10, $11, $12)
		RETURNING id::text, owner_user_id::text, name, match_from, match_to, match_subject, match_text,
		          coalesce(action_label_id::text, ''), action_archive, action_star, action_mark_read,
		          action_folder, enabled, created_at
	`, r.OwnerUserID, r.Name, r.MatchFrom, r.MatchTo, r.MatchSubject, r.MatchText,
		r.ActionLabelID, r.ActionArchive, r.ActionStar, r.ActionMarkRead, r.ActionFolder, r.Enabled).
		Scan(&out.ID, &out.OwnerUserID, &out.Name, &out.MatchFrom, &out.MatchTo, &out.MatchSubject, &out.MatchText,
			&out.ActionLabelID, &out.ActionArchive, &out.ActionStar, &out.ActionMarkRead, &out.ActionFolder, &out.Enabled, &out.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *PostgresStore) DeleteFilterRule(ctx context.Context, userID, ruleID string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM core.filter_rules WHERE id = $1::uuid AND owner_user_id = $2::uuid`, ruleID, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) UpsertContact(ctx context.Context, ownerUserID, email, displayName string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	if ownerUserID == "" || email == "" {
		return nil
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO core.contacts (owner_user_id, email, display_name, contact_count, last_contacted_at)
		VALUES ($1::uuid, $2, $3, 1, now())
		ON CONFLICT (owner_user_id, lower(email)) DO UPDATE SET
			display_name = CASE WHEN EXCLUDED.display_name <> '' THEN EXCLUDED.display_name ELSE core.contacts.display_name END,
			contact_count = core.contacts.contact_count + 1,
			last_contacted_at = now()
	`, ownerUserID, email, strings.TrimSpace(displayName))
	return err
}

func (s *PostgresStore) SearchContacts(ctx context.Context, ownerUserID, query string, limit int) ([]*Contact, error) {
	if limit <= 0 || limit > 50 {
		limit = 15
	}
	like := "%" + strings.TrimSpace(query) + "%"
	rows, err := s.pool.Query(ctx, `
		SELECT id::text, owner_user_id::text, email, display_name, contact_count, last_contacted_at
		FROM core.contacts
		WHERE owner_user_id = $1::uuid AND (email ILIKE $2 OR display_name ILIKE $2)
		ORDER BY contact_count DESC, last_contacted_at DESC
		LIMIT $3
	`, ownerUserID, like, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Contact
	for rows.Next() {
		var c Contact
		if err := rows.Scan(&c.ID, &c.OwnerUserID, &c.Email, &c.DisplayName, &c.ContactCount, &c.LastContactedAt); err != nil {
			return nil, err
		}
		out = append(out, &c)
	}
	return out, rows.Err()
}
