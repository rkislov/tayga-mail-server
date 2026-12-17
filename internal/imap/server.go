package imapserver

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/backend"
	"github.com/emersion/go-sasl"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/ha"
	imapserv "github.com/tayga/tms/internal/imapwire"
	"github.com/tayga/tms/internal/mailsearch"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/netlife"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/tlsutil"
)

const Delimiter = "/"

// Server wraps go-imap listeners.
type Server struct {
	life      netlife.Group
	cfg       *config.Config
	log       *slog.Logger
	store     storage.Driver
	authn     *auth.Layer
	mailstore *mailstore.Store
	hub       *Hub
	tls       *tlsutil.Manager
	writers   ha.WriterGate
	servers   []*imapserv.Server
	listeners []net.Listener
}

func New(cfg *config.Config, log *slog.Logger, store storage.Driver, authn *auth.Layer, ms *mailstore.Store, hub *Hub, tlsMgr *tlsutil.Manager, writers ha.WriterGate) *Server {
	if hub == nil {
		hub = NewHub(store)
	}
	return &Server{
		cfg: cfg, log: log, store: store, authn: authn, mailstore: ms, hub: hub, tls: tlsMgr,
		writers: writers,
	}
}

// Hub returns the update hub used for IDLE/EXISTS notifications.
func (s *Server) Hub() *Hub { return s.hub }

func (s *Server) Start(ctx context.Context) (result error) {
	if err := s.life.Start(ctx); err != nil {
		return err
	}
	ctx = s.life.Context()
	defer func() {
		if result != nil {
			_ = s.life.Close()
		}
	}()

	tlsCfg := s.tlsConfig()

	be := &Backend{
		ctx: ctx,
		log: s.log, store: s.store, authn: s.authn, ms: s.mailstore, hub: s.hub,
		writers: s.writers,
	}

	type spec struct {
		addr     string
		name     string
		implicit bool
	}
	var specs []spec
	if s.cfg.IMAP.Listen != "" {
		specs = append(specs, spec{addr: s.cfg.IMAP.Listen, name: "imap"})
	}
	if s.cfg.IMAP.IMAPS != "" {
		specs = append(specs, spec{addr: s.cfg.IMAP.IMAPS, name: "imaps", implicit: true})
	}

	for _, sp := range specs {
		srv := imapserv.New(be)
		srv.Enable(charsetSearchExtension{})
		srv.Addr = sp.addr
		srv.AllowInsecureAuth = tlsCfg == nil || s.cfg.Cluster.RuntimeMailWorker
		if tlsCfg != nil {
			srv.TLSConfig = tlsCfg
		}
		s.enableOAuth(srv, be)
		srv.Enable(&sessionConnections{backend: be})

		var ln net.Listener
		var err error
		if sp.implicit {
			if tlsCfg == nil {
				s.log.Warn("imaps configured but TLS certs missing; skipping", "addr", sp.addr)
				continue
			}
			ln, err = cluster.ListenNative(sp.addr, tlsCfg, false, s.cfg.Cluster.Role == "backend")
		} else {
			ln, err = cluster.ListenNative(sp.addr, tlsCfg, false, s.cfg.Cluster.Role == "backend")
		}
		if err == nil {
			ln, err = s.life.Track(ln)
		}
		if err != nil {
			_ = s.Shutdown(context.Background())
			return err
		}
		ln = &updateListener{Listener: ln, hub: s.hub}
		// Keep *tls.Conn outermost: go-imap detects implicit TLS by concrete type.
		// Tracking the raw transport also aborts handshakes without close_notify.
		if sp.implicit {
			ln = tls.NewListener(ln, tlsCfg)
		}
		s.listeners = append(s.listeners, ln)
		s.servers = append(s.servers, srv)
		s.log.Info("imap listening", "name", sp.name, "addr", sp.addr)
		go func(name string, srv *imapserv.Server, ln net.Listener) {
			if err := srv.Serve(ln); err != nil {
				s.log.Debug("imap serve stopped", "name", name, "err", err)
			}
		}(sp.name, srv, ln)
	}

	go func() {
		<-ctx.Done()
		_ = s.Shutdown(context.Background())
	}()
	return nil
}

// Close transports without touching concurrently changing protocol session
// state. The command goroutine performs its own Logout after I/O is interrupted.
func (s *Server) Shutdown(context.Context) error { return s.life.Close() }

func (s *Server) tlsConfig() *tls.Config {
	if s.tls != nil {
		return s.tls.TLSConfig()
	}
	cfg, _ := tlsutil.Load(s.cfg)
	return cfg
}

// Backend implements backend.Backend and backend.BackendUpdater.
type Backend struct {
	ctx         context.Context
	connections sync.Map
	log         *slog.Logger
	store       storage.Driver
	authn       *auth.Layer
	ms          *mailstore.Store
	hub         *Hub
	writers     ha.WriterGate
}

func (b *Backend) requireWriter(userID string) error {
	if b.writers == nil {
		return nil
	}
	return b.writers.AllowWrite(b.context(), userID)
}

func (b *Backend) Updates() <-chan backend.Update {
	return b.hub.Updates()
}

func (s *Server) enableOAuth(srv *imapserv.Server, be *Backend) {
	if be.authn.HasKerberos() {
		finish := func(conn imapserv.Conn) func(*storage.User) error {
			return func(u *storage.User) error {
				user, err := be.userFromStorage(u)
				if err != nil {
					return err
				}
				address := conn.Info().RemoteAddr.String()
				user.(*User).sessionID = be.authn.TrackSession(u, "IMAP", address, "GSSAPI", address, true, conn.Close)
				conn.Context().State = imap.AuthenticatedState
				conn.Context().User = user
				return nil
			}
		}
		if s.cfg != nil && s.cfg.Cluster.RuntimeMailWorker {
			srv.EnableAuth(auth.IMAPClusterMechanism, func(conn imapserv.Conn) sasl.Server {
				return be.authn.IMAPHandoffServer(be.context(), finish(conn))
			})
		} else {
			srv.EnableAuth("GSSAPI", func(conn imapserv.Conn) sasl.Server {
				return be.authn.NewGSSAPI("imap", conn.Info().TLS != nil, finish(conn))
			})
		}
	}
	srv.EnableAuth(sasl.OAuthBearer, func(conn imapserv.Conn) sasl.Server {
		return sasl.NewOAuthBearerServer(func(opts sasl.OAuthBearerOptions) *sasl.OAuthBearerError {
			u, err := be.authn.AuthenticateToken(be.context(), opts.Username, opts.Token)
			if err != nil {
				return &sasl.OAuthBearerError{Status: "invalid_token", Schemes: "bearer"}
			}
			user, err := be.userFromStorage(u)
			if err != nil {
				return &sasl.OAuthBearerError{Status: "invalid_token", Schemes: "bearer"}
			}
			address := conn.Info().RemoteAddr.String()
			user.(*User).sessionID = be.authn.TrackSession(u, "IMAP", address, "OAuth", address, true, conn.Close)
			ctx := conn.Context()
			ctx.State = imap.AuthenticatedState
			ctx.User = user
			return nil
		})
	})
	srv.EnableAuth(auth.XOAuth2, func(conn imapserv.Conn) sasl.Server {
		return auth.NewXOAuth2Server(func(username, token string) error {
			u, err := be.authn.AuthenticateToken(be.context(), username, token)
			if err != nil {
				return err
			}
			user, err := be.userFromStorage(u)
			if err != nil {
				return err
			}
			address := conn.Info().RemoteAddr.String()
			user.(*User).sessionID = be.authn.TrackSession(u, "IMAP", address, "OAuth", address, true, conn.Close)
			ctx := conn.Context()
			ctx.State = imap.AuthenticatedState
			ctx.User = user
			return nil
		})
	})
}

func (b *Backend) Login(info *imap.ConnInfo, username, password string) (backend.User, error) {
	u, err := b.authn.Authenticate(b.context(), username, password)
	if err != nil {
		return nil, backend.ErrInvalidCredentials
	}
	user, err := b.userFromStorage(u)
	if err != nil {
		return nil, err
	}
	if info != nil && info.RemoteAddr != nil {
		address := info.RemoteAddr.String()
		if value, ok := b.connections.Load(address); ok {
			connection := value.(imapserv.Conn)
			user.(*User).sessionID = b.authn.TrackSession(u, "IMAP", address, "", address, true, connection.Close)
		}
	}
	return user, nil
}

func (b *Backend) userFromStorage(u *storage.User) (backend.User, error) {
	if err := b.requireWriter(u.ID); err != nil {
		return nil, err
	}
	if _, err := b.ms.EnsureUser(u.Email); err != nil {
		return nil, err
	}
	root := b.ms.UserRoot(u.Email)
	if _, err := b.store.EnsureMailbox(b.context(), u.ID, "INBOX", root); err != nil {
		return nil, err
	}
	return &User{backend: b, user: u}, nil
}

type User struct {
	sessionID string
	backend   *Backend
	user      *storage.User
}

func (u *User) Username() string { return u.user.Email }

func (u *User) ListMailboxes(subscribed bool) ([]backend.Mailbox, error) {
	_ = subscribed
	ctx := u.backend.context()
	mbs, err := u.backend.store.ListMailboxes(ctx, u.user.ID)
	if err != nil {
		return nil, err
	}
	out := make([]backend.Mailbox, 0, len(mbs))
	for _, mb := range mbs {
		out = append(out, &Mailbox{user: u, mb: mb})
	}
	return out, nil
}

func (u *User) GetMailbox(name string) (backend.Mailbox, error) {
	mb, err := u.backend.store.GetMailbox(u.backend.context(), u.user.ID, name)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, backend.ErrNoSuchMailbox
		}
		return nil, err
	}
	return &Mailbox{user: u, mb: mb}, nil
}

func (u *User) CreateMailbox(name string) error {
	if err := u.backend.requireWriter(u.user.ID); err != nil {
		return err
	}
	name = strings.TrimSuffix(name, Delimiter)
	if name == "" {
		return backend.ErrMailboxAlreadyExists
	}
	ctx := u.backend.context()
	if _, err := u.backend.store.GetMailbox(ctx, u.user.ID, name); err == nil {
		return backend.ErrMailboxAlreadyExists
	}
	path, err := u.backend.ms.EnsureFolder(u.user.Email, name)
	if err != nil {
		return err
	}
	_, err = u.backend.store.CreateMailbox(ctx, u.user.ID, name, path)
	return err
}

func (u *User) DeleteMailbox(name string) error {
	if err := u.backend.requireWriter(u.user.ID); err != nil {
		return err
	}
	if storage.SystemMailboxRole(name) != "" {
		return errors.New("cannot delete system mailbox")
	}
	ctx := u.backend.context()
	mb, err := u.backend.store.GetMailbox(ctx, u.user.ID, name)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return backend.ErrNoSuchMailbox
		}
		return err
	}
	msgs, err := u.backend.store.ListMessages(ctx, mb.ID)
	if err != nil {
		return err
	}
	for _, m := range msgs {
		_ = u.backend.ms.Delete(m.FilePath)
	}
	if err := u.backend.store.DeleteMailbox(ctx, u.user.ID, name); err != nil {
		return err
	}
	return u.backend.ms.RemoveFolder(u.user.Email, name)
}

func (u *User) RenameMailbox(existingName, newName string) error {
	if storage.SystemMailboxRole(existingName) != "" || storage.SystemMailboxRole(newName) != "" {
		return errors.New("cannot rename system mailbox")
	}
	if err := u.backend.requireWriter(u.user.ID); err != nil {
		return err
	}
	newName = strings.TrimSuffix(newName, Delimiter)
	ctx := u.backend.context()
	if _, err := u.backend.store.GetMailbox(ctx, u.user.ID, existingName); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return backend.ErrNoSuchMailbox
		}
		return err
	}
	if _, err := u.backend.store.GetMailbox(ctx, u.user.ID, newName); err == nil {
		return backend.ErrMailboxAlreadyExists
	}
	if err := u.backend.ms.RenameFolder(u.user.Email, existingName, newName); err != nil {
		// INBOX special-case not fully implemented; surface error
		return err
	}
	path, err := u.backend.ms.EnsureFolder(u.user.Email, newName)
	if err != nil {
		return err
	}
	return u.backend.store.RenameMailbox(ctx, u.user.ID, existingName, newName, path)
}

func (u *User) Logout() error { u.backend.authn.ForgetSession(u.sessionID); return nil }

type Mailbox struct {
	user         *User
	mb           *storage.Mailbox
	lastMessages uint32
	lastUIDNext  uint32
}

func (m *Mailbox) Name() string { return m.mb.Name }

func (m *Mailbox) Info() (*imap.MailboxInfo, error) {
	return &imap.MailboxInfo{Delimiter: Delimiter, Name: m.mb.Name}, nil
}

func (m *Mailbox) reload() error {
	mb, err := m.user.backend.store.GetMailbox(m.user.backend.context(), m.user.user.ID, m.mb.Name)
	if err != nil {
		return err
	}
	m.mb = mb
	return nil
}

func (m *Mailbox) messages() ([]*storage.Message, error) {
	return m.user.backend.store.ListMessages(m.user.backend.context(), m.mb.ID)
}

func (m *Mailbox) Status(items []imap.StatusItem) (*imap.MailboxStatus, error) {
	if err := m.reload(); err != nil {
		return nil, err
	}
	msgs, err := m.messages()
	if err != nil {
		return nil, err
	}
	status := imap.NewMailboxStatus(m.mb.Name, items)
	status.Flags = []string{imap.SeenFlag, imap.AnsweredFlag, imap.FlaggedFlag, imap.DeletedFlag, imap.DraftFlag}
	status.PermanentFlags = []string{"\\*"}
	status.UnseenSeqNum = unseenSeq(msgs)

	flagSet := map[string]struct{}{}
	var unseen, recent uint32
	for _, msg := range msgs {
		for _, f := range storage.ParseFlags(msg.Flags) {
			flagSet[f] = struct{}{}
		}
		if !storage.HasFlag(msg.Flags, imap.SeenFlag) {
			unseen++
		}
		if storage.MessageIsRecent(msg) {
			recent++
		}
	}
	var flags []string
	for f := range flagSet {
		flags = append(flags, f)
	}
	if len(flags) > 0 {
		status.Flags = flags
	}

	for _, name := range items {
		switch name {
		case imap.StatusMessages:
			status.Messages = uint32(len(msgs))
		case imap.StatusUidNext:
			status.UidNext = uint32(m.mb.UIDNext)
		case imap.StatusUidValidity:
			status.UidValidity = uint32(m.mb.UIDValidity)
		case imap.StatusRecent:
			status.Recent = recent
		case imap.StatusUnseen:
			status.Unseen = unseen
		}
	}
	return status, nil
}

func unseenSeq(msgs []*storage.Message) uint32 {
	for i, msg := range msgs {
		if !storage.HasFlag(msg.Flags, imap.SeenFlag) {
			return uint32(i + 1)
		}
	}
	return 0
}

func (m *Mailbox) SetSubscribed(bool) error { return nil }
func (m *Mailbox) Check() error             { return nil }

// Poll implements backend.MailboxPoller for NOOP-driven refresh during IDLE gaps.
func (m *Mailbox) Poll() error {
	status, err := m.Status([]imap.StatusItem{imap.StatusMessages, imap.StatusRecent, imap.StatusUidNext})
	if err != nil {
		return err
	}
	if status.Messages == m.lastMessages && status.UidNext == m.lastUIDNext {
		return nil
	}
	m.lastMessages = status.Messages
	m.lastUIDNext = status.UidNext
	m.notifyStatus(status)
	return nil
}

func (m *Mailbox) notify() {
	status, err := m.Status([]imap.StatusItem{imap.StatusMessages, imap.StatusRecent, imap.StatusUidNext})
	if err != nil {
		return
	}
	m.lastMessages = status.Messages
	m.lastUIDNext = status.UidNext
	m.notifyStatus(status)
}

func (m *Mailbox) notifyStatus(status *imap.MailboxStatus) {
	hub := m.user.backend.hub
	if hub == nil {
		return
	}
	hub.publish(&backend.MailboxUpdate{
		Update:        backend.NewUpdate(m.user.user.Email, m.mb.Name),
		MailboxStatus: status,
	})
}

func (m *Mailbox) ListMessages(uid bool, seqset *imap.SeqSet, items []imap.FetchItem, ch chan<- *imap.Message) error {
	defer close(ch)
	msgs, err := m.messages()
	if err != nil {
		return err
	}
	for i, msg := range msgs {
		seqNum := uint32(i + 1)
		id := seqNum
		if uid {
			id = uint32(msg.UID)
		}
		if !seqset.Contains(id) {
			continue
		}
		fetched, err := fetchMessage(m.user.backend.ms, msg, seqNum, items)
		if err != nil {
			m.user.backend.log.Warn("imap fetch failed", "uid", msg.UID, "err", err)
			continue
		}
		ch <- fetched
	}
	return nil
}

func (m *Mailbox) SearchMessages(uid bool, criteria *imap.SearchCriteria) ([]uint32, error) {
	msgs, err := m.messages()
	if err != nil {
		return nil, err
	}
	var ids []uint32
	for i, msg := range msgs {
		seqNum := uint32(i + 1)
		ok, err := matchMessage(m.user.backend.ms, msg, seqNum, criteria)
		if err != nil || !ok {
			continue
		}
		if uid {
			ids = append(ids, uint32(msg.UID))
		} else {
			ids = append(ids, seqNum)
		}
	}
	return ids, nil
}

func (m *Mailbox) CreateMessage(flags []string, date time.Time, body imap.Literal) error {
	if err := m.user.backend.requireWriter(m.user.user.ID); err != nil {
		return err
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if date.IsZero() {
		date = time.Now().UTC()
	}
	ctx := m.user.backend.context()
	if err := storage.EnsureQuota(ctx, m.user.backend.store, m.user.user, int64(len(data))); err != nil {
		return err
	}
	rel, size, err := m.user.backend.ms.Deliver(m.user.user.Email, m.mb.Name, data)
	if err != nil {
		return err
	}
	flagStr := storage.NormalizeFlags(flags)
	msg := &storage.Message{
		MailboxID:    m.mb.ID,
		Size:         size,
		Flags:        flagStr,
		InternalDate: date,
		FilePath:     rel,
		Archived:     strings.EqualFold(m.mb.Name, "Archive"),
	}
	mailsearch.ApplyHeaders(msg, data)
	inserted, err := m.user.backend.store.InsertMessage(ctx, msg)
	_ = m.reload()
	if err == nil {
		_ = mailsearch.Index(ctx, m.user.backend.store, inserted.ID, data)
		m.notify()
	}
	return err
}

func (m *Mailbox) UpdateMessagesFlags(uid bool, seqset *imap.SeqSet, op imap.FlagsOp, flags []string) error {
	if err := m.user.backend.requireWriter(m.user.user.ID); err != nil {
		return err
	}
	msgs, err := m.messages()
	if err != nil {
		return err
	}
	ctx := m.user.backend.context()
	for i, msg := range msgs {
		id := uint32(i + 1)
		if uid {
			id = uint32(msg.UID)
		}
		if !seqset.Contains(id) {
			continue
		}
		cur := storage.ParseFlags(msg.Flags)
		newFlags := updateFlags(cur, op, flags)
		flagStr := storage.NormalizeFlags(newFlags)
		if err := m.user.backend.store.UpdateMessageFlags(ctx, msg.ID, flagStr); err != nil {
			return err
		}
		// Flags are authoritative in the database, as for web/EWS/FlowSync.
		// Renaming here races readers holding the old path and archive commits.
		// Keep the immutable content location when only flags change.
	}
	m.notify()
	return nil
}

func updateFlags(current []string, op imap.FlagsOp, flags []string) []string {
	switch op {
	case imap.SetFlags:
		return append([]string(nil), flags...)
	case imap.AddFlags:
		set := map[string]string{}
		for _, f := range current {
			set[strings.ToLower(f)] = f
		}
		for _, f := range flags {
			set[strings.ToLower(f)] = f
		}
		out := make([]string, 0, len(set))
		for _, f := range set {
			out = append(out, f)
		}
		return out
	case imap.RemoveFlags:
		remove := map[string]struct{}{}
		for _, f := range flags {
			remove[strings.ToLower(f)] = struct{}{}
		}
		var out []string
		for _, f := range current {
			if _, ok := remove[strings.ToLower(f)]; !ok {
				out = append(out, f)
			}
		}
		return out
	default:
		return current
	}
}

func (m *Mailbox) CopyMessages(uid bool, seqset *imap.SeqSet, dest string) error {
	if err := m.user.backend.requireWriter(m.user.user.ID); err != nil {
		return err
	}
	destMB, err := m.user.GetMailbox(dest)
	if err != nil {
		return err
	}
	dst := destMB.(*Mailbox)
	msgs, err := m.messages()
	if err != nil {
		return err
	}
	ctx := m.user.backend.context()
	for i, msg := range msgs {
		id := uint32(i + 1)
		if uid {
			id = uint32(msg.UID)
		}
		if !seqset.Contains(id) {
			continue
		}
		data, err := m.user.backend.ms.Read(msg.FilePath)
		if err != nil {
			return err
		}
		if err := storage.EnsureQuota(ctx, m.user.backend.store, m.user.user, int64(len(data))); err != nil {
			return err
		}
		rel, size, err := m.user.backend.ms.Deliver(m.user.user.Email, dst.mb.Name, data)
		if err != nil {
			return err
		}
		nm := &storage.Message{
			MailboxID:    dst.mb.ID,
			Size:         size,
			Flags:        msg.Flags,
			InternalDate: msg.InternalDate,
			FilePath:     rel,
			MessageID:    msg.MessageID,
			Archived:     strings.EqualFold(dst.mb.Name, "Archive"),
		}
		mailsearch.ApplyHeaders(nm, data)
		inserted, err := m.user.backend.store.InsertCopiedMessage(ctx, nm, m.mb.ID)
		if err != nil {
			return err
		}
		_ = mailsearch.Index(ctx, m.user.backend.store, inserted.ID, data)
	}
	dst.notify()
	return nil
}

func (m *Mailbox) Expunge() error {
	if err := m.user.backend.requireWriter(m.user.user.ID); err != nil {
		return err
	}
	ctx := m.user.backend.context()
	deleted, err := m.user.backend.store.ExpungeMailbox(ctx, m.mb.ID)
	if err != nil {
		return err
	}
	for _, msg := range deleted {
		_ = m.user.backend.ms.Delete(msg.FilePath)
	}
	m.notify()
	return nil
}

type sessionConnections struct{ backend *Backend }

func (e *sessionConnections) Capabilities(imapserv.Conn) []string    { return nil }
func (e *sessionConnections) Command(string) imapserv.HandlerFactory { return nil }
func (e *sessionConnections) NewConn(c imapserv.Conn) imapserv.Conn {
	address := c.Info().RemoteAddr.String()
	e.backend.connections.Store(address, c)
	return &trackedConnection{Conn: c, backend: e.backend, address: address}
}

type trackedConnection struct {
	imapserv.Conn
	backend *Backend
	address string
}

func (c *trackedConnection) Close() error {
	c.backend.connections.Delete(c.address)
	return c.Conn.Close()
}

func (b *Backend) context() context.Context {
	if b.ctx != nil {
		return b.ctx
	}
	return context.Background()
}
