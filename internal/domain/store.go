package domain

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrForbidden = errors.New("forbidden")
	ErrConflict  = errors.New("already exists")
)

// Store abstracts persistence for mailboxes, threads, messages, labels, rules, and contacts.
type Store interface {
	// Mailboxes
	ListUserMailboxes(ctx context.Context, userID string) ([]*Mailbox, error)
	ListAllMailboxes(ctx context.Context) ([]*Mailbox, error)
	GetMailbox(ctx context.Context, id string) (*Mailbox, error)
	GetMailboxByAddress(ctx context.Context, address string) (*Mailbox, error)
	GetCatchAllMailbox(ctx context.Context) (*Mailbox, error)
	CreateMailbox(ctx context.Context, m *Mailbox) (*Mailbox, error)
	UpdateMailbox(ctx context.Context, m *Mailbox) (*Mailbox, error)
	DeleteMailbox(ctx context.Context, id string) error
	BindPreassignedMailboxes(ctx context.Context, userID, email string) (int, error)
	UserHasMailboxAccess(ctx context.Context, userID, mailboxID string) (bool, error)
	UserMailboxRole(ctx context.Context, userID, mailboxID string) (string, error)
	ListMailboxMembers(ctx context.Context, mailboxID string) ([]MailboxMember, error)
	SetMailboxMembers(ctx context.Context, mailboxID string, members []MailboxMember) error
	ListDirectoryUsers(ctx context.Context) ([]DirectoryUser, error)
	ListMailboxUserIDs(ctx context.Context, mailboxID string) ([]string, error)
	GetCatchAllSettings(ctx context.Context) (*CatchAllSettings, error)
	SaveCatchAllSettings(ctx context.Context, cfg *CatchAllSettings) (*CatchAllSettings, error)

	// Labels
	ListLabels(ctx context.Context, userID string) ([]*Label, error)
	CreateLabel(ctx context.Context, l *Label) (*Label, error)
	DeleteLabel(ctx context.Context, userID, labelID string) error

	// Threads & Messages
	ListThreads(ctx context.Context, f ThreadListFilter) ([]*Thread, error)
	GetFolderCounts(ctx context.Context, userID, mailboxID string) (*FolderCounts, error)
	GetThread(ctx context.Context, threadID string) (*ThreadDetail, error)
	FindThreadForInbound(ctx context.Context, mailboxID, inReplyTo string, refs []string, normSubject string) (*Thread, error)
	CreateThread(ctx context.Context, t *Thread) (*Thread, error)
	UpdateThread(ctx context.Context, t *Thread) error
	DeleteThread(ctx context.Context, threadID string) error
	SetThreadLabel(ctx context.Context, threadID, labelID string, add bool) error
	MarkThreadRead(ctx context.Context, threadID string, isRead bool) error

	GetMessage(ctx context.Context, messageID string) (*Message, error)
	GetMessageByRFCID(ctx context.Context, mailboxID, rfcMessageID string) (*Message, error)
	GetMessageByTelnyxID(ctx context.Context, telnyxMessageID string) (*Message, error)
	SaveMessage(ctx context.Context, m *Message) (*Message, error)
	UpdateMessage(ctx context.Context, m *Message) error
	DeleteMessage(ctx context.Context, messageID string) error
	ListDueOutboundMessages(ctx context.Context, now time.Time) ([]*Message, error)
	WakeSnoozedThreads(ctx context.Context, now time.Time) ([]*Thread, error)
	RecomputeThreadStats(ctx context.Context, threadID string) (*Thread, error)

	// Filter rules & Contacts
	ListFilterRules(ctx context.Context, userID string) ([]*FilterRule, error)
	ListAllEnabledFilterRules(ctx context.Context) ([]*FilterRule, error)
	CreateFilterRule(ctx context.Context, r *FilterRule) (*FilterRule, error)
	DeleteFilterRule(ctx context.Context, userID, ruleID string) error

	UpsertContact(ctx context.Context, ownerUserID, email, displayName string) error
	SearchContacts(ctx context.Context, ownerUserID, query string, limit int) ([]*Contact, error)
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func normalizeSharedAccessMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case SharedAccessAllUsers:
		return SharedAccessAllUsers
	default:
		return SharedAccessSelectedUsers
	}
}

func normalizeMemberRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case MailboxRoleRead:
		return MailboxRoleRead
	case MailboxRoleManage, "owner":
		return MailboxRoleManage
	default:
		return MailboxRoleSend
	}
}

func canSendWithRole(role string) bool {
	return role == MailboxRoleOwner || role == MailboxRoleManage || role == MailboxRoleSend
}

// MemoryStore implements Store in memory for local dev and race-tested unit tests.
type MemoryStore struct {
	mu               sync.RWMutex
	mailboxes        map[string]*Mailbox
	members          map[string]map[string]MailboxMember // mailboxID -> userID -> member
	directoryUsers   map[string]DirectoryUser            // userID -> user
	catchAllSettings *CatchAllSettings
	labels           map[string]*Label
	threads          map[string]*Thread
	threadLabels     map[string]map[string]bool
	messages         map[string]*Message
	rules            map[string]*FilterRule
	contacts         map[string]*Contact
}

// NewMemoryStore creates an empty in-memory Store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		mailboxes:      make(map[string]*Mailbox),
		members:        make(map[string]map[string]MailboxMember),
		directoryUsers: make(map[string]DirectoryUser),
		labels:         make(map[string]*Label),
		threads:        make(map[string]*Thread),
		threadLabels:   make(map[string]map[string]bool),
		messages:       make(map[string]*Message),
		rules:          make(map[string]*FilterRule),
		contacts:       make(map[string]*Contact),
	}
}

// RegisterDirectoryUser records an active user in MemoryStore for admin pickers and all_users events.
func (s *MemoryStore) RegisterDirectoryUser(u DirectoryUser) {
	if u.ID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u.Email = strings.ToLower(strings.TrimSpace(u.Email))
	s.directoryUsers[u.ID] = u
}

func (s *MemoryStore) mailboxRoleLocked(userID string, m *Mailbox) string {
	if m == nil || userID == "" {
		return ""
	}
	if !m.IsShared {
		if m.OwnerUserID == userID {
			return MailboxRoleOwner
		}
		return ""
	}
	if mm, ok := s.members[m.ID][userID]; ok {
		return normalizeMemberRole(mm.Role)
	}
	if normalizeSharedAccessMode(m.SharedAccessMode) == SharedAccessAllUsers {
		return MailboxRoleSend
	}
	return ""
}

func (s *MemoryStore) cloneMembersLocked(mailboxID string) []MailboxMember {
	byUser := s.members[mailboxID]
	if len(byUser) == 0 {
		return nil
	}
	out := make([]MailboxMember, 0, len(byUser))
	for _, mm := range byUser {
		cp := mm
		if u, ok := s.directoryUsers[mm.UserID]; ok {
			cp.Email = u.Email
			cp.DisplayName = u.DisplayName
		}
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Email != out[j].Email {
			return out[i].Email < out[j].Email
		}
		return out[i].UserID < out[j].UserID
	})
	return out
}

func (s *MemoryStore) ListUserMailboxes(_ context.Context, userID string) ([]*Mailbox, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*Mailbox
	for _, m := range s.mailboxes {
		role := s.mailboxRoleLocked(userID, m)
		if role == "" {
			continue
		}
		cp := *m
		cp.SharedAccessMode = normalizeSharedAccessMode(cp.SharedAccessMode)
		cp.AccessRole = role
		for _, t := range s.threads {
			if t.MailboxID == m.ID && t.Folder == "inbox" && t.SnoozedUntil == nil && t.UnreadCount > 0 {
				cp.UnreadCount++
			}
		}
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsShared != out[j].IsShared {
			return !out[i].IsShared
		}
		if out[i].IsDefault != out[j].IsDefault {
			return out[i].IsDefault
		}
		return out[i].Address < out[j].Address
	})
	return out, nil
}

func (s *MemoryStore) ListAllMailboxes(_ context.Context) ([]*Mailbox, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*Mailbox, 0, len(s.mailboxes))
	for _, m := range s.mailboxes {
		cp := *m
		cp.SharedAccessMode = normalizeSharedAccessMode(cp.SharedAccessMode)
		if cp.OwnerUserID != "" {
			if u, ok := s.directoryUsers[cp.OwnerUserID]; ok {
				cp.OwnerEmail = u.Email
				cp.OwnerName = u.DisplayName
			}
		}
		if cp.IsShared {
			cp.Members = s.cloneMembersLocked(cp.ID)
		}
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsShared != out[j].IsShared {
			return out[i].IsShared
		}
		return out[i].Address < out[j].Address
	})
	return out, nil
}

func (s *MemoryStore) GetMailbox(_ context.Context, id string) (*Mailbox, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.mailboxes[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := *m
	cp.SharedAccessMode = normalizeSharedAccessMode(cp.SharedAccessMode)
	if cp.IsShared {
		cp.Members = s.cloneMembersLocked(cp.ID)
	}
	return &cp, nil
}

func (s *MemoryStore) GetMailboxByAddress(_ context.Context, address string) (*Mailbox, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	addr := strings.ToLower(strings.TrimSpace(address))
	for _, m := range s.mailboxes {
		if strings.ToLower(m.Address) == addr {
			cp := *m
			cp.SharedAccessMode = normalizeSharedAccessMode(cp.SharedAccessMode)
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (s *MemoryStore) GetCatchAllMailbox(_ context.Context) (*Mailbox, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, m := range s.mailboxes {
		if m.IsCatchAll {
			cp := *m
			cp.SharedAccessMode = normalizeSharedAccessMode(cp.SharedAccessMode)
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (s *MemoryStore) CreateMailbox(_ context.Context, m *Mailbox) (*Mailbox, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	addr := strings.ToLower(strings.TrimSpace(m.Address))
	for _, ex := range s.mailboxes {
		if strings.ToLower(ex.Address) == addr {
			return nil, ErrConflict
		}
	}
	cp := *m
	if cp.ID == "" {
		cp.ID = newUUID()
	}
	cp.Address = addr
	cp.AssignedEmail = strings.ToLower(strings.TrimSpace(cp.AssignedEmail))
	cp.SharedAccessMode = normalizeSharedAccessMode(cp.SharedAccessMode)
	if cp.IsShared {
		cp.OwnerUserID = ""
		cp.AssignedEmail = ""
		cp.IsDefault = false
	}
	now := time.Now().UTC()
	cp.CreatedAt = now
	cp.UpdatedAt = now
	if cp.IsCatchAll {
		for _, ex := range s.mailboxes {
			ex.IsCatchAll = false
		}
		s.catchAllSettings = &CatchAllSettings{
			Enabled:   true,
			MailboxID: cp.ID,
			Address:   cp.Address,
			UpdatedAt: now,
		}
	}
	if cp.IsDefault && cp.OwnerUserID != "" {
		for _, ex := range s.mailboxes {
			if !ex.IsShared && ex.OwnerUserID == cp.OwnerUserID {
				ex.IsDefault = false
			}
		}
	}
	s.mailboxes[cp.ID] = &cp
	out := cp
	return &out, nil
}

func (s *MemoryStore) UpdateMailbox(_ context.Context, m *Mailbox) (*Mailbox, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.mailboxes[m.ID]
	if !ok {
		return nil, ErrNotFound
	}
	if m.IsCatchAll {
		for _, other := range s.mailboxes {
			other.IsCatchAll = false
		}
		s.catchAllSettings = &CatchAllSettings{
			Enabled:   true,
			MailboxID: m.ID,
			Address:   ex.Address,
			UpdatedAt: time.Now().UTC(),
		}
	}
	ownerID := m.OwnerUserID
	assignedEmail := strings.ToLower(strings.TrimSpace(m.AssignedEmail))
	isDefault := m.IsDefault
	if m.IsShared {
		ownerID = ""
		assignedEmail = ""
		isDefault = false
	}
	if isDefault && ownerID != "" {
		for _, other := range s.mailboxes {
			if !other.IsShared && other.OwnerUserID == ownerID {
				other.IsDefault = false
			}
		}
	}
	ex.DisplayName = m.DisplayName
	ex.Signature = m.Signature
	ex.OwnerUserID = ownerID
	ex.AssignedEmail = assignedEmail
	ex.IsShared = m.IsShared
	ex.SharedAccessMode = normalizeSharedAccessMode(m.SharedAccessMode)
	ex.IsCatchAll = m.IsCatchAll
	ex.IsDefault = isDefault
	if m.TelnyxInboxID != "" {
		ex.TelnyxInboxID = m.TelnyxInboxID
	}
	ex.UpdatedAt = time.Now().UTC()
	out := *ex
	if out.IsShared {
		out.Members = s.cloneMembersLocked(out.ID)
	}
	return &out, nil
}

func (s *MemoryStore) DeleteMailbox(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.mailboxes[id]; !ok {
		return ErrNotFound
	}
	delete(s.mailboxes, id)
	delete(s.members, id)
	if s.catchAllSettings != nil && s.catchAllSettings.MailboxID == id {
		s.catchAllSettings.MailboxID = ""
	}
	return nil
}

func (s *MemoryStore) GetCatchAllSettings(_ context.Context) (*CatchAllSettings, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.catchAllSettings != nil {
		cp := *s.catchAllSettings
		return &cp, nil
	}
	// Default: enabled; inherit any pre-existing is_catch_all mailbox if present.
	for _, m := range s.mailboxes {
		if m.IsCatchAll {
			return &CatchAllSettings{
				Enabled:   true,
				MailboxID: m.ID,
				Address:   m.Address,
				UpdatedAt: m.UpdatedAt,
			}, nil
		}
	}
	return &CatchAllSettings{Enabled: true}, nil
}

func (s *MemoryStore) SaveCatchAllSettings(_ context.Context, cfg *CatchAllSettings) (*CatchAllSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	next := &CatchAllSettings{
		Enabled:   cfg.Enabled,
		MailboxID: strings.TrimSpace(cfg.MailboxID),
		Address:   strings.ToLower(strings.TrimSpace(cfg.Address)),
		UpdatedAt: now,
	}
	if !next.Enabled {
		next.MailboxID = ""
	}
	for _, m := range s.mailboxes {
		m.IsCatchAll = next.Enabled && next.MailboxID != "" && m.ID == next.MailboxID
	}
	s.catchAllSettings = next
	cp := *next
	return &cp, nil
}

func (s *MemoryStore) BindPreassignedMailboxes(_ context.Context, userID, email string) (int, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if userID == "" || email == "" {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	hasDefault := false
	for _, m := range s.mailboxes {
		if !m.IsShared && m.OwnerUserID == userID && m.IsDefault {
			hasDefault = true
			break
		}
	}
	bound := 0
	for _, m := range s.mailboxes {
		if !m.IsShared && m.OwnerUserID == "" && strings.EqualFold(m.AssignedEmail, email) {
			m.OwnerUserID = userID
			m.AssignedEmail = ""
			if !hasDefault {
				m.IsDefault = true
				hasDefault = true
			}
			m.UpdatedAt = time.Now().UTC()
			bound++
		}
	}
	return bound, nil
}

func (s *MemoryStore) UserHasMailboxAccess(_ context.Context, userID, mailboxID string) (bool, error) {
	role, err := s.UserMailboxRole(context.Background(), userID, mailboxID)
	return role != "", err
}

func (s *MemoryStore) UserMailboxRole(_ context.Context, userID, mailboxID string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.mailboxes[mailboxID]
	if !ok {
		return "", nil
	}
	return s.mailboxRoleLocked(userID, m), nil
}

func (s *MemoryStore) ListMailboxMembers(_ context.Context, mailboxID string) ([]MailboxMember, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cloneMembersLocked(mailboxID), nil
}

func (s *MemoryStore) SetMailboxMembers(_ context.Context, mailboxID string, members []MailboxMember) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.mailboxes[mailboxID]; !ok {
		return ErrNotFound
	}
	next := make(map[string]MailboxMember, len(members))
	now := time.Now().UTC()
	for _, mm := range members {
		uid := strings.TrimSpace(mm.UserID)
		if uid == "" {
			continue
		}
		next[uid] = MailboxMember{
			MailboxID: mailboxID,
			UserID:    uid,
			Role:      normalizeMemberRole(mm.Role),
			CreatedAt: now,
		}
	}
	s.members[mailboxID] = next
	return nil
}

func (s *MemoryStore) ListDirectoryUsers(_ context.Context) ([]DirectoryUser, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]DirectoryUser, 0, len(s.directoryUsers))
	for _, u := range s.directoryUsers {
		if u.Active {
			out = append(out, u)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if strings.ToLower(out[i].DisplayName) != strings.ToLower(out[j].DisplayName) {
			return strings.ToLower(out[i].DisplayName) < strings.ToLower(out[j].DisplayName)
		}
		return out[i].Email < out[j].Email
	})
	return out, nil
}

func (s *MemoryStore) ListMailboxUserIDs(_ context.Context, mailboxID string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.mailboxes[mailboxID]
	if !ok {
		return nil, nil
	}
	if !m.IsShared {
		if m.OwnerUserID != "" {
			return []string{m.OwnerUserID}, nil
		}
		return nil, nil
	}
	seen := make(map[string]bool)
	if normalizeSharedAccessMode(m.SharedAccessMode) == SharedAccessAllUsers {
		for _, u := range s.directoryUsers {
			if u.Active {
				seen[u.ID] = true
			}
		}
	}
	for uid := range s.members[m.ID] {
		seen[uid] = true
	}
	out := make([]string, 0, len(seen))
	for uid := range seen {
		out = append(out, uid)
	}
	sort.Strings(out)
	return out, nil
}

func (s *MemoryStore) ListLabels(_ context.Context, userID string) ([]*Label, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*Label
	for _, l := range s.labels {
		if l.OwnerUserID != userID {
			continue
		}
		cp := *l
		for tid, lbls := range s.threadLabels {
			if lbls[l.ID] {
				if t, ok := s.threads[tid]; ok && t.Folder != "trash" && t.Folder != "spam" {
					cp.ThreadCount++
					if t.UnreadCount > 0 {
						cp.UnreadCount++
					}
				}
			}
		}
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

func (s *MemoryStore) CreateLabel(_ context.Context, l *Label) (*Label, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ex := range s.labels {
		if ex.OwnerUserID == l.OwnerUserID && strings.EqualFold(ex.Name, l.Name) {
			return nil, ErrConflict
		}
	}
	cp := *l
	if cp.ID == "" {
		cp.ID = newUUID()
	}
	if cp.Color == "" {
		cp.Color = "#1d4ed8"
	}
	cp.CreatedAt = time.Now().UTC()
	s.labels[cp.ID] = &cp
	out := cp
	return &out, nil
}

func (s *MemoryStore) DeleteLabel(_ context.Context, userID, labelID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.labels[labelID]
	if !ok || l.OwnerUserID != userID {
		return ErrNotFound
	}
	delete(s.labels, labelID)
	for _, lbls := range s.threadLabels {
		delete(lbls, labelID)
	}
	return nil
}

func (s *MemoryStore) allowedMailboxesLocked(userID, mailboxID string) map[string]*Mailbox {
	allowed := make(map[string]*Mailbox)
	for _, m := range s.mailboxes {
		if s.mailboxRoleLocked(userID, m) != "" {
			if mailboxID == "" || m.ID == mailboxID {
				allowed[m.ID] = m
			}
		}
	}
	return allowed
}

func (s *MemoryStore) ListThreads(_ context.Context, f ThreadListFilter) ([]*Thread, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	allowed := s.allowedMailboxesLocked(f.UserID, f.MailboxID)
	ps := ParseSearchQuery(f.Query)
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}

	var out []*Thread
	for _, t := range s.threads {
		mb, ok := allowed[t.MailboxID]
		if !ok {
			continue
		}
		if f.LabelID != "" {
			if !s.threadLabels[t.ID][f.LabelID] || t.Folder == "trash" || t.Folder == "spam" {
				continue
			}
		} else if f.Query == "" {
			if !matchesFolder(t, f.Folder) {
				continue
			}
		} else {
			if f.Folder != "" && f.Folder != "all" && !matchesFolder(t, f.Folder) {
				continue
			}
			if (f.Folder == "" || f.Folder == "all") && (t.Folder == "trash" || t.Folder == "spam") {
				continue
			}
		}
		if (f.UnreadOnly || ps.IsUnread) && t.UnreadCount == 0 {
			continue
		}
		if ps.IsStarred && !t.IsStarred {
			continue
		}
		if (f.HasAttachments || ps.HasAttachments) && !t.HasAttachments {
			continue
		}
		if ps.Label != "" {
			matched := false
			for lid := range s.threadLabels[t.ID] {
				if l, ok := s.labels[lid]; ok && strings.EqualFold(l.Name, ps.Label) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		if ps.From != "" || ps.To != "" || ps.Subject != "" || ps.FreeText != "" {
			if !s.threadMatchesSearchLocked(t, ps) {
				continue
			}
		}
		cp := s.cloneThreadLocked(t, mb.Address)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastMessageAt.After(out[j].LastMessageAt) })
	if f.Offset > 0 {
		if f.Offset >= len(out) {
			return []*Thread{}, nil
		}
		out = out[f.Offset:]
	}
	if len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func matchesFolder(t *Thread, folder string) bool {
	switch strings.ToLower(folder) {
	case "", "inbox":
		return t.Folder == "inbox" && t.SnoozedUntil == nil
	case "starred":
		return t.IsStarred && t.Folder != "trash" && t.Folder != "spam"
	case "snoozed":
		return t.SnoozedUntil != nil && t.Folder != "trash" && t.Folder != "spam"
	case "sent":
		return t.Folder == "sent"
	case "drafts":
		return t.Folder == "drafts"
	case "archive":
		return t.Folder == "archive"
	case "spam":
		return t.Folder == "spam"
	case "trash":
		return t.Folder == "trash"
	case "all":
		return t.Folder != "trash" && t.Folder != "spam"
	default:
		return t.Folder == folder
	}
}

func (s *MemoryStore) threadMatchesSearchLocked(t *Thread, ps ParsedSearch) bool {
	if ps.Subject != "" && !strings.Contains(strings.ToLower(t.Subject), ps.Subject) {
		return false
	}
	var msgs []*Message
	for _, m := range s.messages {
		if m.ThreadID == t.ID {
			msgs = append(msgs, m)
		}
	}
	if ps.From != "" {
		ok := false
		for _, m := range msgs {
			if strings.Contains(strings.ToLower(m.FromAddress+" "+m.FromName), ps.From) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if ps.To != "" {
		ok := false
		for _, m := range msgs {
			for _, a := range m.To {
				if strings.Contains(strings.ToLower(a.Email+" "+a.Name), ps.To) {
					ok = true
					break
				}
			}
		}
		if !ok {
			return false
		}
	}
	if ps.FreeText != "" {
		needle := strings.ToLower(ps.FreeText)
		if strings.Contains(strings.ToLower(t.Subject+" "+t.Snippet), needle) {
			return true
		}
		for _, m := range msgs {
			hay := strings.ToLower(m.Subject + " " + m.FromAddress + " " + m.FromName + " " + m.TextBody)
			if strings.Contains(hay, needle) {
				return true
			}
		}
		return false
	}
	return true
}

func (s *MemoryStore) cloneThreadLocked(t *Thread, mbAddr string) *Thread {
	cp := *t
	cp.MailboxAddress = mbAddr
	cp.Participants = append([]Address(nil), t.Participants...)
	cp.LabelIDs = make([]string, 0, len(s.threadLabels[t.ID]))
	for lid := range s.threadLabels[t.ID] {
		cp.LabelIDs = append(cp.LabelIDs, lid)
	}
	sort.Strings(cp.LabelIDs)
	return &cp
}

func (s *MemoryStore) GetFolderCounts(_ context.Context, userID, mailboxID string) (*FolderCounts, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	allowed := s.allowedMailboxesLocked(userID, mailboxID)
	allAllowed := s.allowedMailboxesLocked(userID, "")
	fc := &FolderCounts{
		LabelUnreads:  make(map[string]int),
		MailboxUnread: make(map[string]int),
	}
	for _, t := range s.threads {
		if _, ok := allAllowed[t.MailboxID]; ok {
			if t.Folder == "inbox" && t.SnoozedUntil == nil && t.UnreadCount > 0 {
				fc.MailboxUnread[t.MailboxID]++
			}
		}
		if _, ok := allowed[t.MailboxID]; !ok {
			continue
		}
		if t.Folder != "trash" && t.Folder != "spam" {
			fc.All++
			if t.IsStarred {
				fc.Starred++
			}
			if t.SnoozedUntil != nil {
				fc.Snoozed++
			}
			if t.UnreadCount > 0 {
				for lid := range s.threadLabels[t.ID] {
					fc.LabelUnreads[lid]++
				}
			}
		}
		switch t.Folder {
		case "inbox":
			if t.SnoozedUntil == nil {
				fc.Inbox++
				if t.UnreadCount > 0 {
					fc.InboxUnread++
				}
			}
		case "sent":
			fc.Sent++
		case "drafts":
			fc.Drafts++
		case "spam":
			fc.Spam++
		case "trash":
			fc.Trash++
		}
	}
	return fc, nil
}

func (s *MemoryStore) GetThread(_ context.Context, threadID string) (*ThreadDetail, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.threads[threadID]
	if !ok {
		return nil, ErrNotFound
	}
	mbAddr := ""
	if mb, ok := s.mailboxes[t.MailboxID]; ok {
		mbAddr = mb.Address
	}
	var msgs []*Message
	for _, m := range s.messages {
		if m.ThreadID == threadID {
			cp := *m
			cp.To = append([]Address(nil), m.To...)
			cp.Cc = append([]Address(nil), m.Cc...)
			cp.Bcc = append([]Address(nil), m.Bcc...)
			cp.Attachments = append([]Attachment(nil), m.Attachments...)
			msgs = append(msgs, &cp)
		}
	}
	sort.Slice(msgs, func(i, j int) bool { return msgs[i].CreatedAt.Before(msgs[j].CreatedAt) })
	return &ThreadDetail{
		Thread:   s.cloneThreadLocked(t, mbAddr),
		Messages: msgs,
	}, nil
}

func (s *MemoryStore) FindThreadForInbound(_ context.Context, mailboxID, inReplyTo string, refs []string, normSubject string) (*Thread, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	needles := make(map[string]bool)
	if inReplyTo != "" {
		needles[strings.TrimSpace(inReplyTo)] = true
	}
	for _, r := range refs {
		if strings.TrimSpace(r) != "" {
			needles[strings.TrimSpace(r)] = true
		}
	}
	if len(needles) > 0 {
		for _, m := range s.messages {
			if m.MailboxID == mailboxID && needles[m.RFCMessageID] {
				if t, ok := s.threads[m.ThreadID]; ok {
					return s.cloneThreadLocked(t, ""), nil
				}
			}
		}
	}
	if normSubject != "" && normSubject != "(no subject)" {
		cutoff := time.Now().UTC().Add(-14 * 24 * time.Hour)
		var best *Thread
		for _, t := range s.threads {
			if t.MailboxID == mailboxID && t.NormalizedSubject == normSubject && t.LastMessageAt.After(cutoff) && t.Folder != "trash" {
				if best == nil || t.LastMessageAt.After(best.LastMessageAt) {
					best = t
				}
			}
		}
		if best != nil {
			return s.cloneThreadLocked(best, ""), nil
		}
	}
	return nil, ErrNotFound
}

func (s *MemoryStore) CreateThread(_ context.Context, t *Thread) (*Thread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *t
	if cp.ID == "" {
		cp.ID = newUUID()
	}
	now := time.Now().UTC()
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = now
	}
	if cp.LastMessageAt.IsZero() {
		cp.LastMessageAt = now
	}
	cp.UpdatedAt = now
	s.threads[cp.ID] = &cp
	return s.cloneThreadLocked(&cp, ""), nil
}

func (s *MemoryStore) UpdateThread(_ context.Context, t *Thread) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.threads[t.ID]; !ok {
		return ErrNotFound
	}
	cp := *t
	cp.UpdatedAt = time.Now().UTC()
	s.threads[cp.ID] = &cp
	return nil
}

func (s *MemoryStore) DeleteThread(_ context.Context, threadID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.threads, threadID)
	delete(s.threadLabels, threadID)
	for id, m := range s.messages {
		if m.ThreadID == threadID {
			delete(s.messages, id)
		}
	}
	return nil
}

func (s *MemoryStore) SetThreadLabel(_ context.Context, threadID, labelID string, add bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.threads[threadID]; !ok {
		return ErrNotFound
	}
	if s.threadLabels[threadID] == nil {
		s.threadLabels[threadID] = make(map[string]bool)
	}
	if add {
		s.threadLabels[threadID][labelID] = true
	} else {
		delete(s.threadLabels[threadID], labelID)
	}
	return nil
}

func (s *MemoryStore) MarkThreadRead(_ context.Context, threadID string, isRead bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.threads[threadID]
	if !ok {
		return ErrNotFound
	}
	unread := 0
	for _, m := range s.messages {
		if m.ThreadID == threadID {
			m.IsRead = isRead
			if !m.IsRead {
				unread++
			}
		}
	}
	t.UnreadCount = unread
	t.UpdatedAt = time.Now().UTC()
	return nil
}

func (s *MemoryStore) GetMessage(_ context.Context, messageID string) (*Message, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.messages[messageID]
	if !ok {
		return nil, ErrNotFound
	}
	cp := *m
	cp.To = append([]Address(nil), m.To...)
	cp.Cc = append([]Address(nil), m.Cc...)
	cp.Bcc = append([]Address(nil), m.Bcc...)
	cp.Attachments = append([]Attachment(nil), m.Attachments...)
	return &cp, nil
}

func (s *MemoryStore) GetMessageByRFCID(_ context.Context, mailboxID, rfcMessageID string) (*Message, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if rfcMessageID == "" {
		return nil, ErrNotFound
	}
	for _, m := range s.messages {
		if m.MailboxID == mailboxID && m.RFCMessageID == rfcMessageID {
			cp := *m
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (s *MemoryStore) GetMessageByTelnyxID(_ context.Context, telnyxMessageID string) (*Message, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if telnyxMessageID == "" {
		return nil, ErrNotFound
	}
	for _, m := range s.messages {
		if m.TelnyxMessageID == telnyxMessageID {
			cp := *m
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (s *MemoryStore) SaveMessage(_ context.Context, m *Message) (*Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *m
	if cp.ID == "" {
		cp.ID = newUUID()
	}
	now := time.Now().UTC()
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = now
	}
	cp.UpdatedAt = now
	for i := range cp.Attachments {
		if cp.Attachments[i].ID == "" {
			cp.Attachments[i].ID = newUUID()
		}
		cp.Attachments[i].MessageID = cp.ID
		if cp.Attachments[i].CreatedAt.IsZero() {
			cp.Attachments[i].CreatedAt = now
		}
	}
	s.messages[cp.ID] = &cp
	out := cp
	return &out, nil
}

func (s *MemoryStore) UpdateMessage(_ context.Context, m *Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.messages[m.ID]; !ok {
		return ErrNotFound
	}
	cp := *m
	cp.UpdatedAt = time.Now().UTC()
	s.messages[cp.ID] = &cp
	return nil
}

func (s *MemoryStore) DeleteMessage(_ context.Context, messageID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.messages, messageID)
	return nil
}

func (s *MemoryStore) ListDueOutboundMessages(_ context.Context, now time.Time) ([]*Message, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*Message
	for _, m := range s.messages {
		if m.DeliveryStatus == "pending_undo" && m.UndoUntil != nil && !m.UndoUntil.After(now) {
			cp := *m
			out = append(out, &cp)
		} else if m.DeliveryStatus == "scheduled" && m.ScheduledAt != nil && !m.ScheduledAt.After(now) && m.TelnyxMessageID == "" {
			cp := *m
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (s *MemoryStore) WakeSnoozedThreads(_ context.Context, now time.Time) ([]*Thread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var woken []*Thread
	for _, t := range s.threads {
		if t.SnoozedUntil != nil && !t.SnoozedUntil.After(now) {
			t.SnoozedUntil = nil
			t.Folder = "inbox"
			if t.UnreadCount == 0 {
				t.UnreadCount = 1
			}
			t.LastMessageAt = now
			t.UpdatedAt = now
			woken = append(woken, s.cloneThreadLocked(t, ""))
		}
	}
	return woken, nil
}

func (s *MemoryStore) RecomputeThreadStats(_ context.Context, threadID string) (*Thread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.threads[threadID]
	if !ok {
		return nil, ErrNotFound
	}
	var msgs []*Message
	for _, m := range s.messages {
		if m.ThreadID == threadID {
			msgs = append(msgs, m)
		}
	}
	sort.Slice(msgs, func(i, j int) bool { return msgs[i].CreatedAt.Before(msgs[j].CreatedAt) })
	t.MessageCount = len(msgs)
	t.UnreadCount = 0
	t.HasAttachments = false
	seen := make(map[string]bool)
	var parts []Address
	for _, m := range msgs {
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
	if len(msgs) > 0 {
		last := msgs[len(msgs)-1]
		t.Snippet = last.Snippet
		t.LastMessageAt = last.CreatedAt
		if last.Subject != "" {
			t.Subject = last.Subject
			t.NormalizedSubject = NormalizeSubject(last.Subject)
		}
	}
	t.UpdatedAt = time.Now().UTC()
	return s.cloneThreadLocked(t, ""), nil
}

func (s *MemoryStore) ListFilterRules(_ context.Context, userID string) ([]*FilterRule, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*FilterRule
	for _, r := range s.rules {
		if r.OwnerUserID == userID {
			cp := *r
			out = append(out, &cp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (s *MemoryStore) ListAllEnabledFilterRules(_ context.Context) ([]*FilterRule, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*FilterRule
	for _, r := range s.rules {
		if r.Enabled {
			cp := *r
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (s *MemoryStore) CreateFilterRule(_ context.Context, r *FilterRule) (*FilterRule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *r
	if cp.ID == "" {
		cp.ID = newUUID()
	}
	cp.CreatedAt = time.Now().UTC()
	s.rules[cp.ID] = &cp
	out := cp
	return &out, nil
}

func (s *MemoryStore) DeleteFilterRule(_ context.Context, userID, ruleID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rules[ruleID]
	if !ok || r.OwnerUserID != userID {
		return ErrNotFound
	}
	delete(s.rules, ruleID)
	return nil
}

func (s *MemoryStore) UpsertContact(_ context.Context, ownerUserID, email, displayName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	email = strings.ToLower(strings.TrimSpace(email))
	if ownerUserID == "" || email == "" {
		return nil
	}
	key := ownerUserID + "|" + email
	if ex, ok := s.contacts[key]; ok {
		ex.ContactCount++
		ex.LastContactedAt = time.Now().UTC()
		if displayName != "" {
			ex.DisplayName = displayName
		}
		return nil
	}
	s.contacts[key] = &Contact{
		ID:              newUUID(),
		OwnerUserID:     ownerUserID,
		Email:           email,
		DisplayName:     displayName,
		ContactCount:    1,
		LastContactedAt: time.Now().UTC(),
	}
	return nil
}

func (s *MemoryStore) SearchContacts(_ context.Context, ownerUserID, query string, limit int) ([]*Contact, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if limit <= 0 || limit > 50 {
		limit = 15
	}
	needle := strings.ToLower(strings.TrimSpace(query))
	var out []*Contact
	for _, c := range s.contacts {
		if c.OwnerUserID != ownerUserID {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(c.Email+" "+c.DisplayName), needle) {
			continue
		}
		cp := *c
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ContactCount != out[j].ContactCount {
			return out[i].ContactCount > out[j].ContactCount
		}
		return out[i].LastContactedAt.After(out[j].LastContactedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
