package domain

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
	"github.com/jaymart1983/homelab-ops/platform/pkg/media"
	"github.com/jaymart1983/homelab-ops/platform/pkg/notify"
	"github.com/jaymart1983/homelab-ops/platform/pkg/sse"
)

// Options configures the email domain Service.
type Options struct {
	EmailDomain             string
	TelnyxDomainID          string
	CloudflareWebhookSecret string
	InboxSyncInterval       time.Duration
	Store                   Store
	AuthStore               auth.Store
	Transport               MailTransport
	MediaStore              *media.Store
	Broker                  *sse.Broker
	NotifySvc               *notify.Service
	AI                      *AIHelper
	Logger                  *slog.Logger
}

// Service coordinates mailbox provisioning, inbound webhooks, outbound dispatch, Undo-Send, Snooze, rules, AI, and live notifications.
type Service struct {
	emailDomain             string
	telnyxDomainID          string
	cloudflareWebhookSecret string
	inboxSyncInterval       time.Duration
	syncMu                  sync.Mutex
	lastInboxSync           time.Time
	store                   Store
	authStore               auth.Store
	transport               MailTransport
	mediaStore              *media.Store
	broker                  *sse.Broker
	notifySvc               *notify.Service
	ai                      *AIHelper
	logger                  *slog.Logger
}

// NewService creates a domain email Service.
func NewService(opts Options) *Service {
	dom := strings.ToLower(strings.TrimSpace(opts.EmailDomain))
	if dom == "" {
		dom = "example.com"
	}
	store := opts.Store
	if store == nil {
		store = NewMemoryStore()
	}
	transport := opts.Transport
	if transport == nil {
		transport = NewTelnyxClient("", "", opts.TelnyxDomainID)
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	ai := opts.AI
	if ai == nil {
		ai = NewAIHelper("", "")
	}
	syncInterval := opts.InboxSyncInterval
	if syncInterval <= 0 {
		syncInterval = 2 * time.Minute
	}
	return &Service{
		emailDomain:             dom,
		telnyxDomainID:          strings.TrimSpace(opts.TelnyxDomainID),
		cloudflareWebhookSecret: strings.TrimSpace(opts.CloudflareWebhookSecret),
		inboxSyncInterval:       syncInterval,
		store:                   store,
		authStore:               opts.AuthStore,
		transport:               transport,
		mediaStore:              opts.MediaStore,
		broker:                  opts.Broker,
		notifySvc:               opts.NotifySvc,
		ai:                      ai,
		logger:                  logger,
	}
}

// SetAuthStore wires an auth.Store so admin pre-assignment can resolve existing auth.users by email.
func (s *Service) SetAuthStore(authStore auth.Store) {
	s.authStore = authStore
}

func (s *Service) registerUserInMemoryStore(u *auth.User) {
	if u == nil {
		return
	}
	if ms, ok := s.store.(*MemoryStore); ok {
		ms.RegisterDirectoryUser(DirectoryUser{
			ID:          u.ID,
			Email:       u.Email,
			DisplayName: u.DisplayName,
			Role:        u.Role,
			Active:      u.Active,
		})
	}
}

// EmailDomain returns the configured primary mail domain.
func (s *Service) EmailDomain() string {
	return s.emailDomain
}

// DefaultCatchAllAddress returns the default catch-all address (catch-all@<domain>).
func (s *Service) DefaultCatchAllAddress() string {
	return "catch-all@" + s.emailDomain
}

// GetCatchAllSettings resolves the active catch-all routing configuration and effective destination address.
func (s *Service) GetCatchAllSettings(ctx context.Context) (*CatchAllSettings, error) {
	cfg, err := s.store.GetCatchAllSettings(ctx)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		cfg = &CatchAllSettings{Enabled: true}
	}
	if !cfg.Enabled {
		cfg.EffectiveAddress = ""
		return cfg, nil
	}
	if cfg.MailboxID != "" {
		if mb, err := s.store.GetMailbox(ctx, cfg.MailboxID); err == nil {
			cfg.Address = mb.Address
			cfg.EffectiveAddress = mb.Address
			return cfg, nil
		}
		cfg.MailboxID = ""
	}
	if strings.TrimSpace(cfg.Address) != "" {
		if mb, err := s.store.GetMailboxByAddress(ctx, cfg.Address); err == nil {
			cfg.MailboxID = mb.ID
			cfg.Address = mb.Address
		}
		cfg.EffectiveAddress = strings.ToLower(strings.TrimSpace(cfg.Address))
		return cfg, nil
	}
	if ca, err := s.store.GetCatchAllMailbox(ctx); err == nil {
		cfg.MailboxID = ca.ID
		cfg.Address = ca.Address
		cfg.EffectiveAddress = ca.Address
		return cfg, nil
	}
	cfg.EffectiveAddress = s.DefaultCatchAllAddress()
	return cfg, nil
}

// UpdateCatchAllSettings lets an admin toggle catch-all routing and choose either an existing mailbox
// (shared or personal) or a custom/default domain alias (default catch-all@<domain>).
func (s *Service) UpdateCatchAllSettings(ctx context.Context, user *auth.User, enabled bool, mailboxID, customAddress string) (*CatchAllSettings, error) {
	if user == nil || user.Role != "admin" {
		return nil, ErrForbidden
	}
	s.registerUserInMemoryStore(user)

	if !enabled {
		saved, err := s.store.SaveCatchAllSettings(ctx, &CatchAllSettings{
			Enabled:   false,
			MailboxID: "",
			Address:   "",
		})
		if err != nil {
			return nil, err
		}
		saved.EffectiveAddress = ""
		return saved, nil
	}

	mbID := strings.TrimSpace(mailboxID)
	rawAddr := strings.TrimSpace(customAddress)

	var target *Mailbox
	if mbID != "" {
		mb, err := s.store.GetMailbox(ctx, mbID)
		if err != nil {
			return nil, err
		}
		target = mb
	} else {
		if rawAddr == "" {
			rawAddr = s.DefaultCatchAllAddress()
		}
		chk := s.CheckAliasAvailability(ctx, rawAddr)
		if !chk.Valid {
			return nil, errors.New(chk.Reason)
		}
		if existing, err := s.store.GetMailboxByAddress(ctx, chk.Address); err == nil {
			target = existing
		} else {
			display := "Catch-All"
			if chk.Alias != "catch-all" {
				display = chk.Alias
			}
			created, err := s.store.CreateMailbox(ctx, &Mailbox{
				Address:          chk.Address,
				DisplayName:      display,
				IsShared:         true,
				SharedAccessMode: SharedAccessAllUsers,
				IsCatchAll:       true,
			})
			if err != nil {
				return nil, err
			}
			if inboxID, iErr := s.transport.CreateInbox(ctx, chk.Alias, s.telnyxDomainID); iErr == nil && inboxID != "" {
				created.TelnyxInboxID = inboxID
				if updated, uErr := s.store.UpdateMailbox(ctx, created); uErr == nil {
					created = updated
				}
			}
			target = created
		}
	}

	saved, err := s.store.SaveCatchAllSettings(ctx, &CatchAllSettings{
		Enabled:   true,
		MailboxID: target.ID,
		Address:   target.Address,
	})
	if err != nil {
		return nil, err
	}
	saved.EffectiveAddress = target.Address
	return saved, nil
}

func (s *Service) resolveCatchAllTarget(ctx context.Context) (*Mailbox, bool, error) {
	cfg, err := s.store.GetCatchAllSettings(ctx)
	if err != nil {
		return nil, false, err
	}
	if cfg != nil && !cfg.Enabled {
		return nil, false, nil
	}
	if cfg != nil && cfg.MailboxID != "" {
		if mb, err := s.store.GetMailbox(ctx, cfg.MailboxID); err == nil {
			return mb, true, nil
		}
	}
	if cfg != nil && strings.TrimSpace(cfg.Address) != "" {
		if mb, err := s.store.GetMailboxByAddress(ctx, cfg.Address); err == nil {
			return mb, true, nil
		}
	}
	if ca, err := s.store.GetCatchAllMailbox(ctx); err == nil {
		return ca, true, nil
	}
	targetAddr := s.DefaultCatchAllAddress()
	if cfg != nil && strings.TrimSpace(cfg.Address) != "" {
		chk := s.CheckAliasAvailability(ctx, cfg.Address)
		if chk.Valid && chk.Address != "" {
			targetAddr = chk.Address
		}
	}
	if existing, err := s.store.GetMailboxByAddress(ctx, targetAddr); err == nil {
		_, _ = s.store.SaveCatchAllSettings(ctx, &CatchAllSettings{
			Enabled:   true,
			MailboxID: existing.ID,
			Address:   existing.Address,
		})
		return existing, true, nil
	}
	local := strings.SplitN(targetAddr, "@", 2)[0]
	display := "Catch-All"
	if local != "catch-all" && local != "" {
		display = local
	}
	created, err := s.store.CreateMailbox(ctx, &Mailbox{
		Address:          targetAddr,
		DisplayName:      display,
		IsShared:         true,
		SharedAccessMode: SharedAccessAllUsers,
		IsCatchAll:       true,
	})
	if err != nil {
		return nil, false, err
	}
	if inboxID, iErr := s.transport.CreateInbox(ctx, local, s.telnyxDomainID); iErr == nil && inboxID != "" {
		created.TelnyxInboxID = inboxID
		if updated, uErr := s.store.UpdateMailbox(ctx, created); uErr == nil {
			created = updated
		}
	}
	_, _ = s.store.SaveCatchAllSettings(ctx, &CatchAllSettings{
		Enabled:   true,
		MailboxID: created.ID,
		Address:   created.Address,
	})
	return created, true, nil
}

// SyncUserMailboxes binds any admin pre-assigned mailboxes matching user.Email and lists all mailboxes
// the user is authorized to access. It NEVER auto-creates a personal mailbox; instead it reports
// needsOnboarding=true and a unique suggestedAlias when the user has no personal mailbox yet.
func (s *Service) SyncUserMailboxes(ctx context.Context, user *auth.User) ([]*Mailbox, bool, string, error) {
	if user == nil {
		return nil, false, "", ErrForbidden
	}
	s.registerUserInMemoryStore(user)
	_, _ = s.store.BindPreassignedMailboxes(ctx, user.ID, user.Email)
	list, err := s.store.ListUserMailboxes(ctx, user.ID)
	if err != nil {
		return nil, false, "", err
	}
	hasPersonal := false
	for _, m := range list {
		if !m.IsShared && m.OwnerUserID == user.ID {
			hasPersonal = true
			break
		}
	}
	suggested := ""
	if !hasPersonal {
		suggested = s.SuggestAlias(ctx, user)
	}
	return list, !hasPersonal, suggested, nil
}

// SuggestAlias picks an available default local-part suggestion for first-sign-in onboarding.
func (s *Service) SuggestAlias(ctx context.Context, user *auth.User) string {
	base := deriveLocalPart(user.DisplayName, user.Email)
	if _, err := s.store.GetMailboxByAddress(ctx, base+"@"+s.emailDomain); err != nil {
		return base
	}
	for i := 2; i <= 50; i++ {
		cand := fmt.Sprintf("%s%d", base, i)
		if _, err := s.store.GetMailboxByAddress(ctx, cand+"@"+s.emailDomain); err != nil {
			return cand
		}
	}
	return base + "-" + randomHex(2)
}

// AliasAvailability describes validation and uniqueness status for a candidate mailbox alias.
type AliasAvailability struct {
	Alias     string `json:"alias"`
	Address   string `json:"address"`
	Valid     bool   `json:"valid"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

// CheckAliasAvailability validates local-part syntax and checks live uniqueness against core.mailboxes.
func (s *Service) CheckAliasAvailability(ctx context.Context, raw string) AliasAvailability {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		return AliasAvailability{Valid: false, Available: false, Reason: "Enter an email alias"}
	}
	localRaw := trimmed
	if strings.Contains(trimmed, "@") {
		parts := strings.SplitN(trimmed, "@", 2)
		if parts[1] != s.emailDomain {
			return AliasAvailability{
				Alias:     parts[0],
				Valid:     false,
				Available: false,
				Reason:    fmt.Sprintf("Domain must be @%s", s.emailDomain),
			}
		}
		localRaw = parts[0]
	}
	clean := sanitizeLocalPart(localRaw)
	if clean == "" || clean != localRaw {
		return AliasAvailability{
			Alias:     clean,
			Valid:     false,
			Available: false,
			Reason:    "Use letters, numbers, dots, hyphens, or underscores (no spaces or leading/trailing punctuation)",
		}
	}
	if len(clean) > 64 {
		return AliasAvailability{
			Alias:     clean,
			Valid:     false,
			Available: false,
			Reason:    "Alias must be 64 characters or fewer",
		}
	}
	addr := clean + "@" + s.emailDomain
	if _, err := s.store.GetMailboxByAddress(ctx, addr); err == nil {
		return AliasAvailability{
			Alias:     clean,
			Address:   addr,
			Valid:     true,
			Available: false,
			Reason:    "This address is already taken",
		}
	}
	return AliasAvailability{
		Alias:     clean,
		Address:   addr,
		Valid:     true,
		Available: true,
	}
}

// ClaimPersonalMailbox creates a user's personal <alias>@<domain> mailbox during first-sign-in onboarding,
// provisioning the Telnyx inbox and marking it as their personal default sender.
func (s *Service) ClaimPersonalMailbox(ctx context.Context, user *auth.User, rawAlias, displayName string) (*Mailbox, error) {
	if user == nil {
		return nil, ErrForbidden
	}
	s.registerUserInMemoryStore(user)
	_, _ = s.store.BindPreassignedMailboxes(ctx, user.ID, user.Email)

	chk := s.CheckAliasAvailability(ctx, rawAlias)
	if !chk.Valid {
		return nil, errors.New(chk.Reason)
	}
	if !chk.Available {
		return nil, ErrConflict
	}

	existing, err := s.store.ListUserMailboxes(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	hasPersonalDefault := false
	for _, m := range existing {
		if !m.IsShared && m.OwnerUserID == user.ID && m.IsDefault {
			hasPersonalDefault = true
			break
		}
	}

	mb, err := s.store.CreateMailbox(ctx, &Mailbox{
		Address:          chk.Address,
		DisplayName:      firstNonEmpty(strings.TrimSpace(displayName), user.DisplayName, chk.Alias),
		OwnerUserID:      user.ID,
		IsShared:         false,
		SharedAccessMode: SharedAccessSelectedUsers,
		IsDefault:        !hasPersonalDefault,
	})
	if err != nil {
		return nil, err
	}
	if inboxID, iErr := s.transport.CreateInbox(ctx, chk.Alias, s.telnyxDomainID); iErr == nil && inboxID != "" {
		mb.TelnyxInboxID = inboxID
		if updated, uErr := s.store.UpdateMailbox(ctx, mb); uErr == nil {
			mb = updated
		}
	}
	mb.AccessRole = MailboxRoleOwner
	return mb, nil
}

// EnsureUserMailbox provisions a default personal mailbox if the user has none yet.
// Retained for programmatic/CLI callers and legacy tests; interactive HTTP sign-in uses SyncUserMailboxes + ClaimPersonalMailbox.
func (s *Service) EnsureUserMailbox(ctx context.Context, user *auth.User) ([]*Mailbox, error) {
	list, needsOnboarding, suggested, err := s.SyncUserMailboxes(ctx, user)
	if err != nil {
		return nil, err
	}
	if needsOnboarding {
		mb, cErr := s.ClaimPersonalMailbox(ctx, user, suggested, user.DisplayName)
		if cErr == nil {
			list = append([]*Mailbox{mb}, list...)
		}
	}
	return list, nil
}

func deriveLocalPart(displayName, googleEmail string) string {
	if parts := strings.Fields(strings.ToLower(strings.TrimSpace(displayName))); len(parts) > 0 {
		clean := sanitizeLocalPart(parts[0])
		if clean != "" {
			return clean
		}
	}
	if at := strings.Index(googleEmail, "@"); at > 0 {
		clean := sanitizeLocalPart(strings.ToLower(googleEmail[:at]))
		if clean != "" {
			return clean
		}
	}
	return "user"
}

func sanitizeLocalPart(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' || r == '+' {
			b.WriteRune(r)
		}
	}
	return strings.Trim(b.String(), ".-_+")
}

// CreateMailboxOptions configures creating a personal, pre-assigned, or shared mailbox.
type CreateMailboxOptions struct {
	Address          string          `json:"address"`
	DisplayName      string          `json:"display_name"`
	Signature        string          `json:"signature"`
	IsShared         bool            `json:"is_shared"`
	SharedAccessMode string          `json:"shared_access_mode"`
	IsCatchAll       bool            `json:"is_catch_all"`
	OwnerUserID      string          `json:"owner_user_id"`
	AssignedEmail    string          `json:"assigned_email"`
	Members          []MailboxMember `json:"members"`
}

// UpdateMailboxOptions configures updating metadata, ownership, pre-assignment, or shared permissions.
type UpdateMailboxOptions struct {
	DisplayName      *string          `json:"display_name"`
	Signature        *string          `json:"signature"`
	IsDefault        *bool            `json:"is_default"`
	IsCatchAll       *bool            `json:"is_catch_all"`
	IsShared         *bool            `json:"is_shared"`
	SharedAccessMode *string          `json:"shared_access_mode"`
	OwnerUserID      *string          `json:"owner_user_id"`
	AssignedEmail    *string          `json:"assigned_email"`
	Members          *[]MailboxMember `json:"members"`
}

// CreateMailbox adds a new personal or shared email address on the configured domain.
func (s *Service) CreateMailbox(ctx context.Context, user *auth.User, localOrAddr, displayName, signature string, isShared, isCatchAll bool) (*Mailbox, error) {
	mode := SharedAccessSelectedUsers
	if isShared {
		mode = SharedAccessAllUsers
	}
	return s.CreateMailboxWithOptions(ctx, user, CreateMailboxOptions{
		Address:          localOrAddr,
		DisplayName:      displayName,
		Signature:        signature,
		IsShared:         isShared,
		SharedAccessMode: mode,
		IsCatchAll:       isCatchAll,
	})
}

// CreateMailboxWithOptions creates a personal, admin-assigned, or shared mailbox with explicit access settings.
func (s *Service) CreateMailboxWithOptions(ctx context.Context, user *auth.User, opts CreateMailboxOptions) (*Mailbox, error) {
	if user == nil {
		return nil, ErrForbidden
	}
	s.registerUserInMemoryStore(user)
	if (opts.IsShared || opts.IsCatchAll || strings.TrimSpace(opts.OwnerUserID) != "" || strings.TrimSpace(opts.AssignedEmail) != "") && user.Role != "admin" {
		return nil, ErrForbidden
	}

	chk := s.CheckAliasAvailability(ctx, opts.Address)
	if !chk.Valid {
		return nil, errors.New(chk.Reason)
	}
	if !chk.Available {
		return nil, ErrConflict
	}

	ownerID := user.ID
	assignedEmail := ""
	isDefault := false
	accessMode := SharedAccessSelectedUsers

	if opts.IsShared {
		ownerID = ""
		accessMode = normalizeSharedAccessMode(opts.SharedAccessMode)
	} else {
		if strings.TrimSpace(opts.OwnerUserID) != "" {
			ownerID = strings.TrimSpace(opts.OwnerUserID)
		} else if strings.TrimSpace(opts.AssignedEmail) != "" {
			normEmail := strings.ToLower(strings.TrimSpace(opts.AssignedEmail))
			ownerID = ""
			assignedEmail = normEmail
			// If a user with this email is already registered, bind immediately!
			if u, err := s.lookupUserByEmail(ctx, normEmail); err == nil && u != nil {
				ownerID = u.ID
				assignedEmail = ""
			}
		}
		if ownerID != "" {
			existing, _ := s.store.ListUserMailboxes(ctx, ownerID)
			hasPersonalDefault := false
			for _, ex := range existing {
				if !ex.IsShared && ex.OwnerUserID == ownerID && ex.IsDefault {
					hasPersonalDefault = true
					break
				}
			}
			isDefault = !hasPersonalDefault
		}
	}

	mb, err := s.store.CreateMailbox(ctx, &Mailbox{
		Address:          chk.Address,
		DisplayName:      firstNonEmpty(strings.TrimSpace(opts.DisplayName), chk.Alias),
		OwnerUserID:      ownerID,
		AssignedEmail:    assignedEmail,
		IsShared:         opts.IsShared,
		SharedAccessMode: accessMode,
		IsCatchAll:       opts.IsCatchAll,
		IsDefault:        isDefault,
		Signature:        strings.TrimSpace(opts.Signature),
	})
	if err != nil {
		return nil, err
	}
	if opts.IsShared && len(opts.Members) > 0 {
		if err := s.store.SetMailboxMembers(ctx, mb.ID, opts.Members); err != nil {
			return nil, err
		}
		mb.Members, _ = s.store.ListMailboxMembers(ctx, mb.ID)
	}
	if inboxID, iErr := s.transport.CreateInbox(ctx, chk.Alias, s.telnyxDomainID); iErr == nil && inboxID != "" {
		mb.TelnyxInboxID = inboxID
		if updated, uErr := s.store.UpdateMailbox(ctx, mb); uErr == nil {
			mb = updated
		}
	}
	return mb, nil
}

// UpdateMailboxWithOptions updates mailbox metadata, admin ownership/pre-assignment, or shared permissions.
func (s *Service) UpdateMailboxWithOptions(ctx context.Context, user *auth.User, mailboxID string, opts UpdateMailboxOptions) (*Mailbox, error) {
	if user == nil {
		return nil, ErrForbidden
	}
	s.registerUserInMemoryStore(user)
	mb, err := s.store.GetMailbox(ctx, mailboxID)
	if err != nil {
		return nil, err
	}

	isAdmin := user.Role == "admin"
	role, _ := s.store.UserMailboxRole(ctx, user.ID, mb.ID)
	canManage := isAdmin || role == MailboxRoleOwner || role == MailboxRoleManage
	if !canManage {
		return nil, ErrForbidden
	}

	if opts.DisplayName != nil {
		mb.DisplayName = strings.TrimSpace(*opts.DisplayName)
	}
	if opts.Signature != nil {
		mb.Signature = *opts.Signature
	}
	if opts.IsDefault != nil && !mb.IsShared && (mb.OwnerUserID == user.ID || isAdmin) {
		mb.IsDefault = *opts.IsDefault
	}
	if isAdmin {
		if opts.IsCatchAll != nil {
			mb.IsCatchAll = *opts.IsCatchAll
		}
		if opts.IsShared != nil {
			mb.IsShared = *opts.IsShared
		}
		if opts.SharedAccessMode != nil {
			mb.SharedAccessMode = normalizeSharedAccessMode(*opts.SharedAccessMode)
		}
		if !mb.IsShared {
			if opts.OwnerUserID != nil {
				mb.OwnerUserID = strings.TrimSpace(*opts.OwnerUserID)
				if mb.OwnerUserID != "" {
					mb.AssignedEmail = ""
				}
			}
			if opts.AssignedEmail != nil {
				normEmail := strings.ToLower(strings.TrimSpace(*opts.AssignedEmail))
				if normEmail == "" {
					mb.AssignedEmail = ""
				} else if target, err := s.lookupUserByEmail(ctx, normEmail); err == nil && target != nil {
					mb.OwnerUserID = target.ID
					mb.AssignedEmail = ""
				} else {
					mb.OwnerUserID = ""
					mb.AssignedEmail = normEmail
					mb.IsDefault = false
				}
			}
		} else {
			mb.OwnerUserID = ""
			mb.AssignedEmail = ""
			mb.IsDefault = false
		}
	}

	updated, err := s.store.UpdateMailbox(ctx, mb)
	if err != nil {
		return nil, err
	}
	if opts.Members != nil && updated.IsShared {
		if err := s.store.SetMailboxMembers(ctx, updated.ID, *opts.Members); err != nil {
			return nil, err
		}
		updated.Members, _ = s.store.ListMailboxMembers(ctx, updated.ID)
	}
	return updated, nil
}

func (s *Service) lookupUserByEmail(ctx context.Context, email string) (*DirectoryUser, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return nil, ErrNotFound
	}
	if s.authStore != nil {
		if u, err := s.authStore.GetUserByEmail(ctx, email); err == nil && u != nil {
			s.registerUserInMemoryStore(u)
			return &DirectoryUser{
				ID:          u.ID,
				Email:       u.Email,
				DisplayName: u.DisplayName,
				Role:        u.Role,
				Active:      u.Active,
			}, nil
		}
	}
	users, err := s.store.ListDirectoryUsers(ctx)
	if err != nil {
		return nil, err
	}
	for i := range users {
		if strings.EqualFold(users[i].Email, email) {
			return &users[i], nil
		}
	}
	return nil, ErrNotFound
}

// ComposeOrSend saves a draft or queues an outbound email (supporting Undo-Send and Scheduled Send).
func (s *Service) ComposeOrSend(ctx context.Context, user *auth.User, req ComposeRequest) (*Message, *Thread, error) {
	mailboxes, _, _, err := s.SyncUserMailboxes(ctx, user)
	if err != nil {
		return nil, nil, err
	}

	var thread *Thread
	var refs []string
	inReplyTo := strings.TrimSpace(req.InReplyTo)
	if req.ThreadID != "" {
		detail, err := s.store.GetThread(ctx, req.ThreadID)
		if err != nil {
			return nil, nil, err
		}
		role, err := s.store.UserMailboxRole(ctx, user.ID, detail.Thread.MailboxID)
		if err != nil || !canSendWithRole(role) {
			return nil, nil, ErrForbidden
		}
		thread = detail.Thread
		if req.MailboxID == "" {
			req.MailboxID = detail.Thread.MailboxID
		}
		for _, m := range detail.Messages {
			if m.RFCMessageID != "" {
				refs = append(refs, m.RFCMessageID)
				if inReplyTo == "" {
					inReplyTo = m.RFCMessageID
				}
			}
		}
	}

	var mb *Mailbox
	if req.MailboxID != "" {
		role, err := s.store.UserMailboxRole(ctx, user.ID, req.MailboxID)
		if err != nil || !canSendWithRole(role) {
			return nil, nil, ErrForbidden
		}
		for _, candidate := range mailboxes {
			if candidate.ID == req.MailboxID {
				mb = candidate
				break
			}
		}
	} else {
		// Prefer user's default personal mailbox, then any sendable mailbox.
		for _, candidate := range mailboxes {
			if !candidate.IsShared && candidate.IsDefault && canSendWithRole(candidate.AccessRole) {
				mb = candidate
				break
			}
		}
		if mb == nil {
			for _, candidate := range mailboxes {
				if canSendWithRole(candidate.AccessRole) {
					mb = candidate
					break
				}
			}
		}
	}
	if mb == nil {
		return nil, nil, errors.New("no sendable mailbox found — create your personal mailbox first")
	}

	if !req.SaveAsDraft && len(req.To) == 0 {
		return nil, nil, errors.New("at least one recipient is required")
	}

	subject := strings.TrimSpace(req.Subject)
	if subject == "" {
		subject = "(no subject)"
	}
	textBody := req.TextBody
	htmlBody := strings.TrimSpace(req.HTMLBody)
	if htmlBody == "" && strings.TrimSpace(textBody) != "" {
		htmlBody = TextToBasicHTML(textBody)
	}
	sanitized, hasRemote := SanitizeEmailHTML(htmlBody, false)
	snippet := MakeSnippet(textBody, htmlBody, 140)

	if thread == nil {
		folder := "sent"
		if req.SaveAsDraft {
			folder = "drafts"
		}
		thread, err = s.store.CreateThread(ctx, &Thread{
			MailboxID:         mb.ID,
			Subject:           subject,
			NormalizedSubject: NormalizeSubject(subject),
			Snippet:           snippet,
			Folder:            folder,
			LastMessageAt:     time.Now().UTC(),
		})
		if err != nil {
			return nil, nil, err
		}
	}

	now := time.Now().UTC()
	rfcID := fmt.Sprintf("<%s@%s>", randomHex(12), s.emailDomain)
	var atts []Attachment
	for _, a := range req.Attachments {
		if a.Filename == "" {
			continue
		}
		atts = append(atts, Attachment{
			MediaAssetID: a.MediaAssetID,
			Filename:     a.Filename,
			ContentType:  firstNonEmpty(a.ContentType, "application/octet-stream"),
			ByteSize:     a.ByteSize,
			Disposition:  "attachment",
		})
	}

	msg := &Message{
		ID:              req.DraftID,
		ThreadID:        thread.ID,
		MailboxID:       mb.ID,
		Direction:       "outbound",
		RFCMessageID:    rfcID,
		InReplyTo:       inReplyTo,
		ReferencesIDs:   refs,
		FromAddress:     mb.Address,
		FromName:        firstNonEmpty(mb.DisplayName, user.DisplayName),
		To:              req.To,
		Cc:              req.Cc,
		Bcc:             req.Bcc,
		ReplyTo:         strings.TrimSpace(req.ReplyTo),
		Subject:         subject,
		TextBody:        textBody,
		HTMLBody:        htmlBody,
		SanitizedHTML:   sanitized,
		HasRemoteImages: hasRemote,
		Snippet:         snippet,
		IsRead:          true,
		IsDraft:         req.SaveAsDraft,
		Attachments:     atts,
	}

	switch {
	case req.SaveAsDraft:
		msg.DeliveryStatus = "draft"
	case req.ScheduledAt != nil && req.ScheduledAt.After(now.Add(15*time.Second)):
		msg.DeliveryStatus = "scheduled"
		msg.ScheduledAt = req.ScheduledAt
	case req.UndoDelaySecond > 0:
		delay := req.UndoDelaySecond
		if delay > 30 {
			delay = 30
		}
		until := now.Add(time.Duration(delay) * time.Second)
		msg.DeliveryStatus = "pending_undo"
		msg.UndoUntil = &until
	default:
		msg.DeliveryStatus = "queued"
	}

	var saved *Message
	if req.DraftID != "" {
		existing, err := s.store.GetMessage(ctx, req.DraftID)
		if err == nil && existing.IsDraft {
			msg.ID = existing.ID
			msg.RFCMessageID = firstNonEmpty(existing.RFCMessageID, rfcID)
			if err := s.store.UpdateMessage(ctx, msg); err != nil {
				return nil, nil, err
			}
			saved, _ = s.store.GetMessage(ctx, msg.ID)
		}
	}
	if saved == nil {
		msg.ID = ""
		saved, err = s.store.SaveMessage(ctx, msg)
		if err != nil {
			return nil, nil, err
		}
	}

	// If converting a draft thread into a sent message, move from drafts -> sent (unless it already belongs to inbox).
	if !req.SaveAsDraft && thread.Folder == "drafts" {
		thread.Folder = "sent"
		_ = s.store.UpdateThread(ctx, thread)
	}

	// Dispatch immediately if no undo delay & not scheduled.
	if saved.DeliveryStatus == "queued" {
		if err := s.dispatchOutbound(ctx, saved); err != nil {
			s.logger.Warn("outbound dispatch failed", "message_id", saved.ID, "err", err)
		}
		saved, _ = s.store.GetMessage(ctx, saved.ID)
	}

	// Update contacts for recipients.
	if !req.SaveAsDraft {
		for _, r := range append(append([]Address{}, req.To...), req.Cc...) {
			_ = s.store.UpsertContact(ctx, user.ID, r.Email, r.Name)
		}
	}

	updatedThread, _ := s.store.RecomputeThreadStats(ctx, thread.ID)
	s.publishMailboxEvent(ctx, mb.ID, "mail.updated", map[string]any{
		"thread_id":  thread.ID,
		"message_id": saved.ID,
		"status":     saved.DeliveryStatus,
	})
	return saved, updatedThread, nil
}

// UndoSend cancels a pending_undo outbound message and turns it back into an editable draft.
func (s *Service) UndoSend(ctx context.Context, user *auth.User, messageID string) (*Message, error) {
	msg, err := s.store.GetMessage(ctx, messageID)
	if err != nil {
		return nil, err
	}
	role, err := s.store.UserMailboxRole(ctx, user.ID, msg.MailboxID)
	if err != nil || !canSendWithRole(role) {
		return nil, ErrForbidden
	}
	if msg.DeliveryStatus != "pending_undo" && msg.DeliveryStatus != "scheduled" {
		return nil, errors.New("message has already been dispatched and cannot be undone")
	}
	msg.IsDraft = true
	msg.DeliveryStatus = "draft"
	msg.UndoUntil = nil
	msg.ScheduledAt = nil
	if err := s.store.UpdateMessage(ctx, msg); err != nil {
		return nil, err
	}
	s.publishMailboxEvent(ctx, msg.MailboxID, "mail.updated", map[string]any{
		"thread_id":  msg.ThreadID,
		"message_id": msg.ID,
		"status":     "draft",
	})
	return msg, nil
}

func (s *Service) dispatchOutbound(ctx context.Context, msg *Message) error {
	headers := map[string]string{}
	if msg.InReplyTo != "" {
		headers["In-Reply-To"] = msg.InReplyTo
	}
	if len(msg.ReferencesIDs) > 0 {
		headers["References"] = strings.Join(msg.ReferencesIDs, " ")
	}

	var sendAtts []SendAttachment
	for _, a := range msg.Attachments {
		if a.MediaAssetID == "" || s.mediaStore == nil {
			continue
		}
		_, rc, err := s.mediaStore.Open(ctx, a.MediaAssetID)
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(rc, 25<<20))
		_ = rc.Close()
		if err != nil {
			continue
		}
		sendAtts = append(sendAtts, SendAttachment{
			Filename:    a.Filename,
			ContentType: firstNonEmpty(a.ContentType, "application/octet-stream"),
			ContentB64:  base64.StdEncoding.EncodeToString(data),
			Disposition: firstNonEmpty(a.Disposition, "attachment"),
			ContentID:   a.ContentID,
		})
	}

	extID, err := s.transport.Send(ctx, OutboundMailRequest{
		IdempotencyKey: msg.ID,
		From:           Address{Email: msg.FromAddress, Name: msg.FromName},
		To:             msg.To,
		Cc:             msg.Cc,
		Bcc:            msg.Bcc,
		ReplyTo:        msg.ReplyTo,
		Subject:        msg.Subject,
		TextBody:       msg.TextBody,
		HTMLBody:       msg.HTMLBody,
		Headers:        headers,
		Attachments:    sendAtts,
	})
	now := time.Now().UTC()
	if err != nil {
		msg.DeliveryStatus = "failed"
		msg.DeliveryError = err.Error()
		_ = s.store.UpdateMessage(ctx, msg)
		s.publishMailboxEvent(ctx, msg.MailboxID, "mail.status", map[string]any{
			"thread_id":  msg.ThreadID,
			"message_id": msg.ID,
			"status":     "failed",
			"error":      err.Error(),
		})
		return err
	}
	msg.TelnyxMessageID = extID
	msg.DeliveryStatus = "sent"
	msg.DeliveryError = ""
	msg.SentAt = &now
	msg.UndoUntil = nil
	if err := s.store.UpdateMessage(ctx, msg); err != nil {
		return err
	}
	s.publishMailboxEvent(ctx, msg.MailboxID, "mail.status", map[string]any{
		"thread_id":  msg.ThreadID,
		"message_id": msg.ID,
		"status":     "sent",
	})
	return nil
}

// ProcessBackgroundTicks dispatches due pending_undo/scheduled outbound messages, wakes snoozed threads,
// and runs a throttled periodic Telnyx inbox fallback sync so missed inbound webhooks self-heal.
func (s *Service) ProcessBackgroundTicks(ctx context.Context) error {
	now := time.Now().UTC()
	due, err := s.store.ListDueOutboundMessages(ctx, now)
	if err == nil {
		for _, m := range due {
			if dErr := s.dispatchOutbound(ctx, m); dErr != nil {
				s.logger.Warn("background outbound dispatch failed", "message_id", m.ID, "err", dErr)
			}
		}
	}
	woken, err := s.store.WakeSnoozedThreads(ctx, now)
	if err == nil {
		for _, t := range woken {
			s.publishMailboxEvent(ctx, t.MailboxID, "mail.received", map[string]any{
				"thread_id": t.ID,
				"subject":   t.Subject,
				"snoozed":   true,
			})
			s.notifyMailboxUsers(ctx, t.MailboxID, "Snoozed email returned", t.Subject, "/?thread="+t.ID)
		}
	}

	shouldSync := false
	s.syncMu.Lock()
	if s.lastInboxSync.IsZero() || now.Sub(s.lastInboxSync) >= s.inboxSyncInterval {
		s.lastInboxSync = now
		shouldSync = true
	}
	s.syncMu.Unlock()
	if shouldSync {
		if _, sErr := s.SyncTelnyxInboxes(ctx); sErr != nil {
			s.logger.Warn("telnyx periodic inbox sync failed", "err", sErr)
		}
	}
	return nil
}

// SyncTelnyxInboxes polls GET /v2/email_inboxes/{telnyx_inbox_id}/messages for each configured mailbox
// and ingests any missed inbound messages (deduplicated by telnyx_message_id and rfc_message_id).
func (s *Service) SyncTelnyxInboxes(ctx context.Context) (int, error) {
	mailboxes, err := s.store.ListAllMailboxes(ctx)
	if err != nil {
		return 0, err
	}
	totalRecovered := 0
	for _, mb := range mailboxes {
		if strings.TrimSpace(mb.TelnyxInboxID) == "" {
			continue
		}
		items, err := s.transport.ListInboxMessages(ctx, mb.TelnyxInboxID, 25)
		if err != nil {
			s.logger.Warn("telnyx inbox sync failed for mailbox", "mailbox", mb.Address, "inbox_id", mb.TelnyxInboxID, "err", err)
			continue
		}
		recovered := 0
		for _, p := range items {
			if strings.EqualFold(strings.TrimSpace(p.Direction), "outbound") {
				continue
			}
			telnyxID := strings.TrimSpace(firstNonEmpty(p.ID, p.MessageID))
			if telnyxID != "" {
				if _, err := s.store.GetMessageByTelnyxID(ctx, telnyxID); err == nil {
					continue
				}
			}
			rfcID := strings.TrimSpace(firstNonEmpty(p.MessageIDHeader, p.Headers["Message-ID"], p.Headers["Message-Id"], p.MessageID, p.ID))
			if rfcID != "" {
				if _, err := s.store.GetMessageByRFCID(ctx, mb.ID, rfcID); err == nil {
					continue
				}
			}
			if len(p.To) == 0 {
				p.To = TelnyxAddressList{{Email: mb.Address, Name: mb.DisplayName}}
			}
			var env TelnyxWebhookEnvelope
			env.Data.EventType = "email.received"
			env.Data.Payload = p
			if err := s.ingestInboundTelnyx(ctx, &env); err != nil {
				s.logger.Warn("telnyx inbox sync ingest failed", "mailbox", mb.Address, "telnyx_id", telnyxID, "err", err)
				continue
			}
			recovered++
		}
		if recovered > 0 {
			totalRecovered += recovered
			s.logger.Info("telnyx inbox sync recovered missed inbound messages", "mailbox", mb.Address, "recovered", recovered)
		}
	}
	return totalRecovered, nil
}

// ProcessTelnyxWebhook handles inbound email.received and outbound email.* delivery lifecycle events.
func (s *Service) ProcessTelnyxWebhook(ctx context.Context, env *TelnyxWebhookEnvelope) error {
	evType := strings.ToLower(strings.TrimSpace(firstNonEmpty(env.Data.EventType, env.Data.CanonicalEventType)))
	if evType == "" {
		s.logger.Warn("telnyx webhook ignored: empty event_type", "event_id", env.Data.ID)
		return nil
	}
	if evType == "email.received" {
		return s.ingestInboundTelnyx(ctx, env)
	}
	if strings.HasPrefix(evType, "email.") {
		return s.applyDeliveryEvent(ctx, env)
	}
	s.logger.Warn("telnyx webhook unhandled event type", "event_type", evType, "event_id", env.Data.ID)
	return nil
}

func (s *Service) applyDeliveryEvent(ctx context.Context, env *TelnyxWebhookEnvelope) error {
	telnyxID := strings.TrimSpace(env.Data.Payload.ID)
	if telnyxID == "" {
		return nil
	}
	msg, err := s.store.GetMessageByTelnyxID(ctx, telnyxID)
	if err != nil {
		return nil // Unknown or external message; ignore gracefully.
	}
	evType := strings.ToLower(strings.TrimSpace(env.Data.EventType))
	status := strings.TrimPrefix(evType, "email.")
	switch status {
	case "queued", "sent", "delivered", "deferred", "bounced", "failed", "cancelled":
		msg.DeliveryStatus = status
	default:
		return nil
	}
	if env.Data.Payload.ErrorEvidence != nil {
		msg.DeliveryError = strings.TrimSpace(env.Data.Payload.ErrorEvidence.Code + ": " + env.Data.Payload.ErrorEvidence.Message)
	}
	if err := s.store.UpdateMessage(ctx, msg); err != nil {
		return err
	}
	s.publishMailboxEvent(ctx, msg.MailboxID, "mail.status", map[string]any{
		"thread_id":  msg.ThreadID,
		"message_id": msg.ID,
		"status":     msg.DeliveryStatus,
		"error":      msg.DeliveryError,
	})
	return nil
}

func (s *Service) ingestInboundTelnyx(ctx context.Context, env *TelnyxWebhookEnvelope) error {
	return s.ingestInbound(ctx, env)
}

func (s *Service) ingestInbound(ctx context.Context, env *TelnyxWebhookEnvelope, extraTargetAddrs ...string) error {
	p := env.Data.Payload
	fromEmail := strings.ToLower(strings.TrimSpace(p.From.Email))
	fromName := strings.TrimSpace(p.From.Name)

	toList := make([]Address, 0, len(p.To))
	for _, a := range p.To {
		if a.Email != "" {
			toList = append(toList, Address{Email: strings.ToLower(a.Email), Name: a.Name})
		}
	}
	ccList := make([]Address, 0, len(p.Cc))
	for _, a := range p.Cc {
		if a.Email != "" {
			ccList = append(ccList, Address{Email: strings.ToLower(a.Email), Name: a.Name})
		}
	}

	// Resolve target mailbox(es) from envelope recipients (extraTargetAddrs) and To/Cc; fall back to catch-all mailbox.
	var targetMailboxes []*Mailbox
	seenMB := make(map[string]bool)
	for _, rawAddr := range extraTargetAddrs {
		addr := strings.ToLower(strings.TrimSpace(rawAddr))
		if addr == "" {
			continue
		}
		if mb, err := s.store.GetMailboxByAddress(ctx, addr); err == nil && !seenMB[mb.ID] {
			seenMB[mb.ID] = true
			targetMailboxes = append(targetMailboxes, mb)
		}
	}
	for _, rcpt := range append(append([]Address{}, toList...), ccList...) {
		if mb, err := s.store.GetMailboxByAddress(ctx, rcpt.Email); err == nil && !seenMB[mb.ID] {
			seenMB[mb.ID] = true
			targetMailboxes = append(targetMailboxes, mb)
		}
	}
	if len(targetMailboxes) == 0 {
		ca, enabled, err := s.resolveCatchAllTarget(ctx)
		if err != nil {
			return err
		}
		if !enabled || ca == nil {
			s.logger.Info("inbound email skipped: unmatched recipient and catch-all disabled",
				"from", fromEmail,
				"envelope_targets", extraTargetAddrs,
				"subject", p.Subject,
			)
			return nil
		}
		targetMailboxes = append(targetMailboxes, ca)
	}

	textBody := strings.TrimSpace(p.TextBody)
	if textBody == "" {
		textBody = strings.TrimSpace(p.ReplyText)
	}
	htmlBody := strings.TrimSpace(p.HTMLBody)

	// Fetch offloaded body URLs if Telnyx offloaded large bodies to telnyxstorage.com (SSRF-guarded).
	if textBody == "" && p.TextBodyURL != "" {
		if data, _, err := s.transport.FetchSafeURL(ctx, p.TextBodyURL, 2<<20); err == nil {
			textBody = string(data)
		}
	}
	if htmlBody == "" && p.HTMLBodyURL != "" {
		if data, _, err := s.transport.FetchSafeURL(ctx, p.HTMLBodyURL, 4<<20); err == nil {
			htmlBody = string(data)
		}
	}

	rfcID := strings.TrimSpace(firstNonEmpty(p.MessageIDHeader, p.Headers["Message-ID"], p.Headers["Message-Id"], p.MessageID, p.ID))
	inReplyTo := strings.TrimSpace(firstNonEmpty(p.InReplyTo, p.Headers["In-Reply-To"]))
	refs := p.References
	if len(refs) == 0 && p.Headers["References"] != "" {
		refs = strings.Fields(p.Headers["References"])
	}
	subject := firstNonEmpty(p.Subject, "(no subject)")
	normSubj := NormalizeSubject(subject)
	sanitized, hasRemote := SanitizeEmailHTML(htmlBody, false)
	snippet := MakeSnippet(textBody, htmlBody, 140)
	now := time.Now().UTC()

	// Process inbound attachments into pkg/media when present.
	var storedAtts []Attachment
	for _, a := range p.Attachments {
		att := Attachment{
			Filename:    firstNonEmpty(a.Filename, "attachment"),
			ContentType: firstNonEmpty(a.ContentType, "application/octet-stream"),
			ByteSize:    a.SizeBytes,
			ContentID:   a.ContentID,
			Disposition: firstNonEmpty(a.Disposition, "attachment"),
			ExternalURL: a.URL,
		}
		if s.mediaStore != nil {
			var rawBytes []byte
			if a.Content != "" {
				rawBytes, _ = base64.StdEncoding.DecodeString(a.Content)
			} else if a.URL != "" && IsAllowedTelnyxBodyHost(a.URL) {
				rawBytes, _, _ = s.transport.FetchSafeURL(ctx, a.URL, 25<<20)
			}
			if len(rawBytes) > 0 {
				if asset, err := s.mediaStore.SaveContext(ctx, "inbound", bytes.NewReader(rawBytes)); err == nil {
					att.MediaAssetID = asset.ID
					att.ByteSize = asset.ByteSize
				}
			}
		}
		storedAtts = append(storedAtts, att)
	}

	rules, _ := s.store.ListAllEnabledFilterRules(ctx)

	for _, mb := range targetMailboxes {
		// Deduplicate webhook retries by RFC Message-ID or Telnyx message ID.
		if rfcID != "" {
			if _, err := s.store.GetMessageByRFCID(ctx, mb.ID, rfcID); err == nil {
				continue
			}
		}

		thread, err := s.store.FindThreadForInbound(ctx, mb.ID, inReplyTo, refs, normSubj)
		if err != nil {
			thread, err = s.store.CreateThread(ctx, &Thread{
				MailboxID:         mb.ID,
				Subject:           subject,
				NormalizedSubject: normSubj,
				Snippet:           snippet,
				Folder:            "inbox",
				LastMessageAt:     now,
			})
			if err != nil {
				return err
			}
		} else {
			// New inbound reply pops archived/sent/snoozed threads back to Inbox!
			if thread.Folder != "spam" && thread.Folder != "trash" {
				thread.Folder = "inbox"
				thread.SnoozedUntil = nil
				_ = s.store.UpdateThread(ctx, thread)
			}
		}

		msg := &Message{
			ThreadID:        thread.ID,
			MailboxID:       mb.ID,
			Direction:       "inbound",
			RFCMessageID:    rfcID,
			InReplyTo:       inReplyTo,
			ReferencesIDs:   refs,
			TelnyxMessageID: firstNonEmpty(p.ID, p.MessageID),
			FromAddress:     fromEmail,
			FromName:        fromName,
			To:              toList,
			Cc:              ccList,
			ReplyTo:         strings.TrimSpace(p.ReplyTo),
			Subject:         subject,
			TextBody:        textBody,
			HTMLBody:        htmlBody,
			SanitizedHTML:   sanitized,
			HasRemoteImages: hasRemote,
			Snippet:         snippet,
			IsRead:          false,
			DeliveryStatus:  "received",
			ReceivedAt:      &now,
			Attachments:     storedAtts,
		}
		saved, err := s.store.SaveMessage(ctx, msg)
		if err != nil {
			return err
		}

		// Apply matching user filter rules.
		s.applyFilterRules(ctx, mb, thread, saved, rules)

		// Update thread stats & contacts.
		updatedThread, _ := s.store.RecomputeThreadStats(ctx, thread.ID)
		if mb.OwnerUserID != "" {
			_ = s.store.UpsertContact(ctx, mb.OwnerUserID, fromEmail, fromName)
		}

		s.publishMailboxEvent(ctx, mb.ID, "mail.received", map[string]any{
			"thread_id":  thread.ID,
			"message_id": saved.ID,
			"mailbox_id": mb.ID,
			"from":       firstNonEmpty(fromName, fromEmail),
			"subject":    subject,
		})
		if updatedThread != nil && updatedThread.Folder == "inbox" && !saved.IsRead {
			s.notifyMailboxUsers(ctx, mb.ID, firstNonEmpty(fromName, fromEmail), subject+" — "+snippet, "/?thread="+thread.ID)
		}
	}
	return nil
}

func (s *Service) applyFilterRules(ctx context.Context, mb *Mailbox, t *Thread, m *Message, rules []*FilterRule) {
	toJoined := ""
	for _, a := range m.To {
		toJoined += " " + strings.ToLower(a.Email)
	}
	for _, r := range rules {
		if mb.OwnerUserID != "" && r.OwnerUserID != mb.OwnerUserID {
			continue
		}
		if r.MatchFrom != "" && !strings.Contains(strings.ToLower(m.FromAddress+" "+m.FromName), strings.ToLower(r.MatchFrom)) {
			continue
		}
		if r.MatchTo != "" && !strings.Contains(toJoined, strings.ToLower(r.MatchTo)) {
			continue
		}
		if r.MatchSubject != "" && !strings.Contains(strings.ToLower(m.Subject), strings.ToLower(r.MatchSubject)) {
			continue
		}
		if r.MatchText != "" && !strings.Contains(strings.ToLower(m.TextBody), strings.ToLower(r.MatchText)) {
			continue
		}
		// Matched!
		if r.ActionLabelID != "" {
			_ = s.store.SetThreadLabel(ctx, t.ID, r.ActionLabelID, true)
		}
		changedThread := false
		if r.ActionStar {
			t.IsStarred = true
			changedThread = true
		}
		if r.ActionArchive {
			t.Folder = "archive"
			changedThread = true
		}
		if r.ActionFolder != "" {
			t.Folder = r.ActionFolder
			changedThread = true
		}
		if changedThread {
			_ = s.store.UpdateThread(ctx, t)
		}
		if r.ActionMarkRead {
			m.IsRead = true
			_ = s.store.UpdateMessage(ctx, m)
		}
	}
}

func (s *Service) publishMailboxEvent(ctx context.Context, mailboxID, evtType string, data map[string]any) {
	if s.broker == nil {
		return
	}
	userIDs, err := s.store.ListMailboxUserIDs(ctx, mailboxID)
	if err != nil || len(userIDs) == 0 {
		return
	}
	for _, uid := range userIDs {
		s.broker.Publish(uid, sse.Event{Type: evtType, Data: data})
	}
}

func (s *Service) notifyMailboxUsers(ctx context.Context, mailboxID, title, body, linkURL string) {
	if s.notifySvc == nil {
		return
	}
	userIDs, err := s.store.ListMailboxUserIDs(ctx, mailboxID)
	if err != nil {
		return
	}
	for _, uid := range userIDs {
		s.notifySvc.Send(ctx, notify.Notification{
			UserID:  uid,
			Title:   title,
			Body:    body,
			LinkURL: linkURL,
			Level:   "info",
		})
	}
}
