// Package chat implements the protocol-independent, persistent TMS messenger.
package chat

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/storage"
)

var (
	ErrForbidden = errors.New("chat access denied")
	ErrInvalid   = errors.New("invalid chat request")
	channelName  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,63}$`)
)

// ID maps internal identifiers to stable 26-character client identifiers.
func ID(value string) string {
	h := sha256.Sum256([]byte(value))
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(h[:16]))
}
func newID() string { return ID(uuid.NewString()) }

type Channel struct {
	LastPostAt, TotalMsgCount, RootMsgCount          int64
	ID, TenantID, Name, DisplayName, Kind, CreatorID string
	CreatedAt                                        int64
}
type Post struct {
	Attachments                                       []Attachment
	Props                                             map[string]any
	Type                                              string
	ReplyCount                                        int64
	ID, ChannelID, UserID, RootID, Message, PendingID string
	CreatedAt                                         int64
}
type Member struct {
	UserID                  string
	LastViewedAt, ReadCount int64
}
type Event struct {
	encodings                           *eventPostEncodings // local immutable payloads; never part of bus JSON
	Post                                Post
	Type                                string
	Data                                map[string]any
	UserID, ChannelID, TeamID, DomainID string
	OmitUsers                           map[string]bool
}

type Service struct {
	nodeID                       string
	installationID               string
	clusterStarted, clusterReady bool
	attachmentDir                string
	store                        storage.Driver
	db                           *sql.DB
	postgres                     bool
	mu                           sync.Mutex
	subscribers                  map[chan Event]struct{}
	postEncoders                 []postEncoder
	socketReadMu                 sync.Mutex
	socketRead                   *sql.Stmt
	socketBatchMu                sync.Mutex
	socketPending                *socketAuthorizationBatch
	sessionTouchPending          *socketAuthorizationBatch
	socketBatchSlots             chan struct{}
	socketBatchRead              *sql.Stmt
}

func New(store storage.Driver) *Service {
	s := &Service{nodeID: uuid.NewString(), store: store, db: store.DB(), subscribers: make(map[chan Event]struct{})}
	if d, ok := store.(interface{ DialectName() string }); ok {
		s.postgres = d.DialectName() == "postgres"
	}
	return s
}
func (s *Service) q(query string) string {
	if !s.postgres {
		return query
	}
	n := 0
	return rebind(query, &n)
}
func rebind(q string, n *int) string {
	var b strings.Builder
	for _, r := range q {
		if r == '?' {
			(*n)++
			fmt.Fprintf(&b, "$%d", *n)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (s *Service) User(ctx context.Context, tenantID, id string) (*storage.User, error) {
	users, err := s.store.ListUsersByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, u := range users {
		if (u.Enabled || u.AuthSource == "federated") && ID(u.ID) == id && (DomainScope(ctx) == "" || u.DomainID == DomainScope(ctx)) {
			return u, nil
		}
	}
	return nil, storage.ErrNotFound
}
func scanChannel(row interface{ Scan(...any) error }) (Channel, error) {
	var c Channel
	err := row.Scan(&c.ID, &c.TenantID, &c.Name, &c.DisplayName, &c.Kind, &c.CreatorID, &c.CreatedAt, &c.LastPostAt, &c.TotalMsgCount, &c.RootMsgCount)
	if errors.Is(err, sql.ErrNoRows) {
		err = storage.ErrNotFound
	}
	return c, err
}

const channelColumns = "c.id,c.tenant_id,c.name,c.display_name,c.kind,c.creator_id,c.created_at,(SELECT COALESCE(MAX(p.created_at),0) FROM chat_posts p WHERE p.channel_id=c.id),(SELECT COUNT(*) FROM chat_posts p WHERE p.channel_id=c.id),(SELECT COUNT(*) FROM chat_posts p WHERE p.channel_id=c.id AND p.root_id='')"

func (s *Service) Channel(ctx context.Context, u *storage.User, id string) (Channel, error) {
	return scanChannel(s.db.QueryRowContext(ctx, s.q(`SELECT `+channelColumns+` FROM chat_channels c JOIN chat_members m ON m.channel_id=c.id WHERE c.id=? AND c.tenant_id=? AND m.user_id=?`+channelDomainPredicate), id, u.TenantID, u.ID, DomainScope(ctx), DomainScope(ctx)))
}

// requireChannel enforces the same fresh tenant/domain/membership gate as
// Channel without computing counters that callers would discard.
func (s *Service) requireChannel(ctx context.Context, u *storage.User, id string) error {
	var allowed int
	err := s.db.QueryRowContext(ctx, s.q(`SELECT 1 FROM chat_channels c JOIN chat_members m ON m.channel_id=c.id WHERE c.id=? AND c.tenant_id=? AND m.user_id=?`+channelDomainPredicate), id, u.TenantID, u.ID, DomainScope(ctx), DomainScope(ctx)).Scan(&allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return storage.ErrNotFound
	}
	return err
}

func (s *Service) Channels(ctx context.Context, u *storage.User) ([]Channel, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT `+channelColumns+` FROM chat_channels c JOIN chat_members m ON m.channel_id=c.id WHERE c.tenant_id=? AND m.user_id=?`+channelDomainPredicate+` ORDER BY c.created_at,c.id`), u.TenantID, u.ID, DomainScope(ctx), DomainScope(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Channel{}
	for rows.Next() {
		c, e := scanChannel(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// EnsureDefault joins the tenant's common channel, atomically and idempotently.
func (s *Service) EnsureDefault(ctx context.Context, u *storage.User) error {
	if domain := DomainScope(ctx); domain != "" {
		if domain != u.DomainID {
			return ErrForbidden
		}
		var ownerDomain string
		err := s.db.QueryRowContext(ctx, s.q(`SELECT owner.domain_id FROM chat_channels c JOIN users owner ON owner.id=c.creator_id WHERE c.id=?`), ID("town-square:"+u.TenantID)).Scan(&ownerDomain)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && ownerDomain != domain {
			return nil
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	id := ID("town-square:" + u.TenantID)
	_, err = tx.ExecContext(ctx, s.q(`INSERT INTO chat_channels(id,tenant_id,name,display_name,kind,creator_id,created_at) VALUES(?,?,?,'Town Square','O',?,?) ON CONFLICT DO NOTHING`), id, u.TenantID, "town-square", u.ID, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	err = s.addMembership(ctx, tx, id, u.ID)
	if err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Service) CreateChannel(ctx context.Context, u *storage.User, name, display, kind string) (Channel, error) {
	display = strings.TrimSpace(display)
	if !channelName.MatchString(name) || display == "" || utf8.RuneCountInString(display) > 64 || (kind != "O" && kind != "P") {
		return Channel{}, ErrInvalid
	}
	// Only EnsureDefault may create this reserved channel.
	if name == "town-square" {
		return Channel{}, ErrInvalid
	}
	return s.create(ctx, u, newID(), name, display, kind, []string{u.ID})
}
func (s *Service) create(ctx context.Context, u *storage.User, id, name, display, kind string, members []string) (Channel, error) {
	if domain := DomainScope(ctx); domain != "" && domain != u.DomainID {
		return Channel{}, ErrForbidden
	}
	c := Channel{ID: id, TenantID: u.TenantID, Name: name, DisplayName: display, Kind: kind, CreatorID: u.ID, CreatedAt: time.Now().UnixMilli()}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return c, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, s.q(`INSERT INTO chat_channels(id,tenant_id,name,display_name,kind,creator_id,created_at) VALUES(?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`), c.ID, c.TenantID, c.Name, c.DisplayName, c.Kind, c.CreatorID, c.CreatedAt)
	if err != nil {
		return c, err
	}
	// Resolve a concurrent creation, and reject name collisions without joining it.
	existing, err := scanChannel(tx.QueryRowContext(ctx, s.q(`SELECT `+channelColumns+` FROM chat_channels c WHERE c.tenant_id=? AND c.name=?`), u.TenantID, name))
	if err != nil {
		return c, err
	}
	if existing.ID != id {
		return c, ErrInvalid
	}
	c = existing
	for _, member := range members {
		err = s.addMembership(ctx, tx, c.ID, member)
		if err != nil {
			return c, err
		}
	}
	return c, tx.Commit()
}

// DirectServiceAllowed checks the recipient's class for a person-to-person
// conversation. Bot and federation routes have separate eligibility rules.
// Callers must also check directory visibility and tenant/domain scope.
func (s *Service) DirectServiceAllowed(ctx context.Context, actor, recipient *storage.User) bool {
	if actor.AuthSource == "bot" || actor.AuthSource == "federated" || recipient.AuthSource == "bot" || recipient.AuthSource == "federated" {
		return true
	}
	return storage.ServiceAllowed(ctx, s.store, recipient, "mattermost")
}

func (s *Service) Direct(ctx context.Context, u *storage.User, otherID string) (Channel, error) {
	other, err := s.User(ctx, u.TenantID, otherID)
	if err != nil {
		return Channel{}, err
	}
	if other.AuthSource == "federated" {
		return Channel{}, ErrForbidden
	}
	// The recipient's service class may have changed since directory lookup.
	if !s.DirectServiceAllowed(ctx, u, other) {
		return Channel{}, storage.ErrNotFound
	}
	ids := []string{ID(u.ID), ID(other.ID)}
	sort.Strings(ids)
	name := strings.Join(ids, "__")
	return s.create(ctx, u, ID("direct:"+u.TenantID+":"+name), name, "", "D", []string{u.ID, other.ID})
}
func (s *Service) AddMember(ctx context.Context, u *storage.User, channelID, userID string) error {
	c, err := s.Channel(ctx, u, channelID)
	if err != nil {
		return err
	}
	target, err := s.User(ctx, u.TenantID, userID)
	if err != nil {
		return err
	}
	if target.AuthSource == "federated" {
		return ErrForbidden
	}
	if err = s.federationMemberAllowed(ctx, channelID, target); err != nil {
		return err
	}
	if c.Kind == "D" || (c.Kind == "P" && c.CreatorID != u.ID) {
		return ErrForbidden
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.addMembership(ctx, tx, channelID, target.ID); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Service) Members(ctx context.Context, u *storage.User, channelID string) ([]Member, error) {
	if err := s.requireChannel(ctx, u, channelID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT m.user_id,m.last_viewed_at,(SELECT COUNT(*) FROM chat_posts p WHERE p.channel_id=m.channel_id AND p.created_at<=m.last_viewed_at) FROM chat_members m WHERE m.channel_id=? AND (?='' OR EXISTS(SELECT 1 FROM users scope_user WHERE scope_user.id=m.user_id AND scope_user.domain_id=?)) ORDER BY m.user_id`), channelID, DomainScope(ctx), DomainScope(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Member{}
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.UserID, &m.LastViewedAt, &m.ReadCount); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
func (s *Service) View(ctx context.Context, u *storage.User, channelID string) error {
	if err := s.requireChannel(ctx, u, channelID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, s.q(`UPDATE chat_members SET last_viewed_at=? WHERE channel_id=? AND user_id=?`), time.Now().UnixMilli(), channelID, u.ID)
	return err
}
func scanPost(row interface{ Scan(...any) error }) (Post, error) {
	var p Post
	var props, attachments string
	err := row.Scan(&p.ID, &p.ChannelID, &p.UserID, &p.RootID, &p.Message, &p.CreatedAt, &p.PendingID, &p.ReplyCount, &props, &p.Type, &attachments)
	if errors.Is(err, sql.ErrNoRows) {
		return p, storage.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal([]byte(props), &p.Props)
	}
	if err == nil {
		err = json.Unmarshal([]byte(attachments), &p.Attachments)
	}
	return p, err
}

const postColumns = "id,channel_id,user_id,root_id,message,created_at,pending_id,(SELECT COUNT(*) FROM chat_posts replies WHERE replies.root_id=chat_posts.id AND replies.root_id<>''),props,post_type,attachments"

func (s *Service) Post(ctx context.Context, u *storage.User, id string) (Post, error) {
	p, err := scanPost(s.db.QueryRowContext(ctx, s.q(`SELECT `+postColumns+` FROM chat_posts WHERE id=?`), id))
	if err != nil {
		return p, err
	}
	err = s.requireChannel(ctx, u, p.ChannelID)
	return p, err
}
func (s *Service) Posts(ctx context.Context, u *storage.User, channelID string, limit, offset int, since int64) ([]Post, error) {
	if err := s.requireChannel(ctx, u, channelID); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 200 || offset < 0 {
		return nil, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT `+postColumns+` FROM chat_posts WHERE channel_id=?`+rootHistoryFilter(ctx)+` AND created_at>? ORDER BY created_at DESC,id DESC LIMIT ? OFFSET ?`), channelID, since, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Post{}
	for rows.Next() {
		p, err := scanPost(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
func (s *Service) Send(ctx context.Context, u *storage.User, channelID, rootID, message, pendingID string) (Post, error) {
	return s.SendRich(ctx, u, channelID, rootID, message, pendingID, nil, "")
}
func (s *Service) SendRich(ctx context.Context, u *storage.User, channelID, rootID, message, pendingID string, props map[string]any, postType string) (Post, error) {
	return s.send(ctx, u, channelID, rootID, message, pendingID, props, postType, nil, nil)
}

func (s *Service) SendWithFiles(ctx context.Context, u *storage.User, channelID, rootID, message, pendingID string, props map[string]any, fileIDs []string) (Post, error) {
	return s.send(ctx, u, channelID, rootID, message, pendingID, props, "", fileIDs, nil)
}

func (s *Service) send(ctx context.Context, u *storage.User, channelID, rootID, message, pendingID string, props map[string]any, postType string, fileIDs []string, reference *fileReference) (Post, error) {
	if err := s.requireChannel(ctx, u, channelID); err != nil {
		return Post{}, err
	}
	if u.AuthSource != "federated" {
		var readonly int
		err := s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM chat_federation_links l JOIN chat_federation_peers p ON p.id=l.peer_id WHERE l.channel_id=? AND l.local_readonly=1 AND l.enabled=1 AND p.enabled=1`), channelID).Scan(&readonly)
		if err != nil {
			return Post{}, err
		}
		if readonly > 0 {
			return Post{}, ErrForbidden
		}
	}
	if (strings.TrimSpace(message) == "" && len(props) == 0 && len(fileIDs) == 0 && reference == nil) || len(message) > 65535 || len(pendingID) > 128 || len(postType) > 64 || len(fileIDs) > MaxFilesPerPost {
		return Post{}, ErrInvalid
	}
	if rootID != "" {
		root, err := s.Post(ctx, u, rootID)
		if err != nil {
			return Post{}, err
		}
		if root.ChannelID != channelID || root.RootID != "" {
			return Post{}, ErrInvalid
		}
	}
	if props == nil {
		props = map[string]any{}
	}
	rawProps, err := json.Marshal(props)
	if err != nil || len(rawProps) > 65535 {
		return Post{}, ErrInvalid
	}
	var cloned map[string]any
	if err = json.Unmarshal(rawProps, &cloned); err != nil {
		return Post{}, ErrInvalid
	}
	p := Post{Props: cloned, Type: postType, ID: newID(), ChannelID: channelID, UserID: u.ID, RootID: rootID, Message: message, PendingID: pendingID, CreatedAt: time.Now().UnixMilli()}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Post{}, err
	}
	defer tx.Rollback()
	// Preserve causality for fast replies in one channel, including an agent's
	// immediate answer. Millisecond ties previously sorted by random post IDs.
	var latest int64
	if err = tx.QueryRowContext(ctx, s.q(`SELECT COALESCE(MAX(created_at),0) FROM chat_posts WHERE channel_id=?`), channelID).Scan(&latest); err != nil {
		return Post{}, err
	}
	if p.CreatedAt <= latest {
		p.CreatedAt = latest + 1
	}
	result, err := tx.ExecContext(ctx, s.q(`INSERT INTO chat_posts(id,channel_id,user_id,root_id,message,created_at,pending_id,props,post_type) VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`), p.ID, p.ChannelID, p.UserID, p.RootID, p.Message, p.CreatedAt, p.PendingID, string(rawProps), postType)
	if err != nil {
		return Post{}, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return Post{}, err
	}
	if n == 0 {
		old, err := scanPost(tx.QueryRowContext(ctx, s.q(`SELECT `+postColumns+` FROM chat_posts WHERE user_id=? AND pending_id=?`), u.ID, pendingID))
		if err != nil {
			return Post{}, err
		}
		oldProps, _ := json.Marshal(old.Props)
		sameFiles := sameAttachmentIDs(old.Attachments, fileIDs)
		if reference != nil {
			sameFiles = s.matchesFileReference(ctx, tx, old, reference)
		}
		if old.ChannelID != channelID || old.RootID != rootID || old.Message != message || old.Type != postType || string(oldProps) != string(rawProps) || !sameFiles {
			return Post{}, ErrInvalid
		}
		return old, nil
	}

	if reference != nil {
		file, err := s.insertFileReference(ctx, tx, p, reference)
		if err != nil {
			return Post{}, err
		}
		p.Attachments = []Attachment{file}
	} else if len(fileIDs) != 0 {
		p.Attachments, err = s.attachFiles(ctx, tx, u, p, fileIDs)
		if err != nil {
			return Post{}, err
		}
	}
	if len(p.Attachments) != 0 {
		attachments, err := json.Marshal(p.Attachments)
		if err != nil {
			return Post{}, err
		}
		if _, err := tx.ExecContext(ctx, s.q("UPDATE chat_posts SET attachments=? WHERE id=?"), string(attachments), p.ID); err != nil {
			return Post{}, err
		}
	}
	if p.RootID != "" {
		if err = s.followThreadAfterReply(ctx, tx, p); err != nil {
			return Post{}, err
		}
	}
	// Durable outbox entries commit atomically with the post. The worker checks
	// current membership, session validity, domain policy and notification settings.
	_, err = tx.ExecContext(ctx, s.q(`INSERT INTO chat_push_jobs(post_id,session_id,next_at) SELECT ?,d.session_id,? FROM chat_push_devices d JOIN chat_members m ON m.user_id=d.user_id AND m.channel_id=? JOIN users u ON u.id=d.user_id WHERE d.disabled=0 AND d.expires_at>? AND d.tenant_id=? AND d.user_id<>? AND u.enabled=TRUE ON CONFLICT DO NOTHING`), p.ID, p.CreatedAt+5000, p.ChannelID, p.CreatedAt, u.TenantID, u.ID)
	if err != nil {
		return Post{}, err
	}
	if s.postgres {
		installation, err := s.clusterInstallation(ctx)
		if err != nil {
			return Post{}, err
		}
		if _, err = tx.ExecContext(ctx, `SELECT pg_notify($1,$2)`, chatNotifyChannel, installation+"\t"+s.nodeID+"\t"+p.ID); err != nil {
			return Post{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return Post{}, err
	}

	// Publish one immutable snapshot; every subscriber shares its encodings.
	s.broadcast(p)
	return p, nil
}

// Subscribe exposes committed events. The protocol adapter must check channel
// membership before delivery. Slow consumers are closed and must resync history.
func (s *Service) Subscribe() (<-chan Event, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch := make(chan Event, 64)
	if s.clusterStarted && !s.clusterReady {
		close(ch)
		return ch, func() {}
	}
	s.subscribers[ch] = struct{}{}
	return ch, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, ok := s.subscribers[ch]; ok {
			delete(s.subscribers, ch)
			close(ch)
		}
	}
}

func (s *Service) Thread(ctx context.Context, u *storage.User, postID string) ([]Post, error) {
	p, err := s.Post(ctx, u, postID)
	if err != nil {
		return nil, err
	}
	root := p.ID
	if p.RootID != "" {
		root = p.RootID
	}
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT `+postColumns+` FROM chat_posts WHERE id=? OR root_id=? ORDER BY created_at,id LIMIT 200`), root, root)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Post{}
	for rows.Next() {
		p, err := scanPost(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Service) Unread(ctx context.Context, u *storage.User) (int64, error) {
	var count int64
	err := s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM chat_posts p JOIN chat_channels c ON c.id=p.channel_id JOIN chat_members m ON m.channel_id=p.channel_id WHERE c.tenant_id=? AND m.user_id=? AND p.created_at>m.last_viewed_at AND p.user_id<>?`), u.TenantID, u.ID, u.ID).Scan(&count)
	return count, err
}

// ServerID is the persistent installation identity used by native clients.
// INSERT ... DO NOTHING keeps concurrent adapters from replacing one another's ID.
func (s *Service) ServerID(ctx context.Context) (string, error) {
	const key = "mattermost.diagnostic_id"
	value, ok, err := s.store.GetSetting(ctx, key)
	if err != nil {
		return "", err
	}
	if ok && value != "" {
		return value, nil
	}
	_, err = s.db.ExecContext(ctx, s.q(`INSERT INTO settings(key,value,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO NOTHING`), key, newID(), time.Now().UTC())
	if err != nil {
		return "", err
	}
	value, ok, err = s.store.GetSetting(ctx, key)
	if err != nil {
		return "", err
	}
	if !ok || value == "" {
		return "", errors.New("chat installation identity is empty")
	}
	return value, nil
}

// PublishEvent delivers an immutable event; transports enforce its audience.
func (s *Service) PublishEvent(event Event) error {
	s.mu.Lock()
	clustered := s.clusterStarted
	s.mu.Unlock()
	if s.postgres && clustered {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.publishClusterEvent(ctx, event); err != nil {
			s.clusterState(false)
			return err
		}
	}
	return s.publishLocal(event)
}
func (s *Service) publishLocal(event Event) error {
	raw, err := json.Marshal(event)
	if err != nil {
		return err
	}
	var clone Event
	if err = json.Unmarshal(raw, &clone); err != nil {
		return err
	}
	clone.encodings = &eventPostEncodings{post: clone.Post}
	// Prepare deterministic wire data before waking subscribers. A slow first
	// encoder must not block thousands of consumers behind sync.Once.
	if clone.Type == "" {
		s.mu.Lock()
		encoders := s.postEncoders
		s.mu.Unlock()
		for _, encoder := range encoders {
			_, _ = clone.EncodePost(encoder.format, encoder.encode)
		}
	}
	s.mu.Lock()
	dropped := 0
	for ch := range s.subscribers {
		select {
		case ch <- clone:
		default:
			close(ch)
			delete(s.subscribers, ch)
			dropped++
		}
	}
	s.mu.Unlock()
	if dropped > 0 {
		var stats sql.DBStats
		if s.db != nil {
			stats = s.db.Stats()
		}
		slog.Warn("chat event streams closed", "reason", "slow_consumer", "count", dropped,
			"db_open", stats.OpenConnections, "db_in_use", stats.InUse, "db_wait_count", stats.WaitCount, "db_wait_ms", stats.WaitDuration.Milliseconds())
	}
	return nil
}

func (s *Service) federationMemberAllowed(ctx context.Context, channelID string, user *storage.User) error {
	var count int
	err := s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM chat_federation_links l JOIN chat_federation_peers p ON p.id=l.peer_id WHERE l.channel_id=? AND l.enabled=1 AND p.enabled=1 AND (p.tenant_id<>? OR p.domain_id<>?)`), channelID, user.TenantID, user.DomainID).Scan(&count)
	if err != nil {
		return err
	}
	if count != 0 {
		return ErrForbidden
	}
	return nil
}

func (s *Service) broadcast(p Post) { _ = s.publishLocal(Event{Post: p}) }
