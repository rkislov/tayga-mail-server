package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	gosmtp "github.com/emersion/go-smtp"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/fetchmail"
	"github.com/tayga/tms/internal/ha"
	"github.com/tayga/tms/internal/httpapi"
	imapserver "github.com/tayga/tms/internal/imap"
	"github.com/tayga/tms/internal/mailcluster"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/managesieve"
	"github.com/tayga/tms/internal/migrate"
	"github.com/tayga/tms/internal/notify"
	"github.com/tayga/tms/internal/pop3"
	"github.com/tayga/tms/internal/settings"
	"github.com/tayga/tms/internal/sieve"
	"github.com/tayga/tms/internal/smtp"
	"github.com/tayga/tms/internal/spam"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/tlsutil"
	"github.com/tayga/tms/internal/topology"
	"github.com/tayga/tms/internal/webpush"
)

type mailRuntimeKey struct{}
type mailRuntime struct {
	deployment  *topology.Provider
	stop        context.CancelFunc
	cleanup     []func()
	authHandler http.Handler
	initialized chan struct{}
	ctx         context.Context
	cfg         *config.Config
	node        cluster.Node
	directory   *cluster.Directory
	store       storage.Driver
	fs          *mailcluster.Backend
	smtp        *smtp.Server
	collector   *fetchmail.Service
	importer    *migrate.Service
	handler     http.Handler
	api         *httpapi.Server
	fileOnce    sync.Once
	fileHandler http.Handler
	fileError   error
	journal     *notify.Journal
}

type mailControl struct {
	Route      cluster.Route        `json:"route"`
	Delivery   smtp.ClusterDelivery `json:"delivery,omitempty"`
	UserID     string               `json:"user_id,omitempty"`
	Recipients []string             `json:"recipients,omitempty"`
	Data       []byte               `json:"data,omitempty"`
}
type mailControlResult struct {
	Error string `json:"error,omitempty"`
	Code  int    `json:"code,omitempty"`
}

func newMailRuntime(ctx context.Context, cfg *config.Config, node cluster.Node, directory *cluster.Directory, store storage.Driver, layer *auth.Layer, clientTLS *tls.Config) (*mailRuntime, error) {
	ctx, stop := context.WithCancel(ctx)
	m := &mailRuntime{ctx: ctx, stop: stop, cfg: cfg, node: node, directory: directory, store: store, initialized: make(chan struct{})}
	ready := false
	defer func() {
		if !ready {
			m.Shutdown()
		}
	}()
	learningHub := settings.NewHub(store, cfg)
	// All background mail workers decrypt external-account credentials.
	// A shared key must exist before any backend starts.
	if strings.TrimSpace(cfg.Server.SecretsKey) == "" {
		if _, err := os.Stat(filepath.Join(filepath.Dir(cfg.Mailstore.Root), "secrets.key")); err != nil {
			return nil, fmt.Errorf("mail sharding requires an existing shared secrets.key or server.secrets_key: %w", err)
		}
	}
	if sqlStore, ok := store.(*storage.Store); ok {
		if cfg.HTTP.PublicURL != "" {
			key, err := migrate.ResolveKey(cfg.Server.SecretsKey, filepath.Dir(cfg.Mailstore.Root))
			if err != nil {
				return nil, err
			}
			if err = sqlStore.SetCalendarAttachmentLinks(cfg.HTTP.PublicURL, key); err != nil {
				return nil, err
			}
		}
		sqlStore.SetSpamLearningPolicy(func() (bool, string) { c := learningHub.Config().Spam; return spam.LearningEnabled(c), c.Folder })
	}
	ms := mailstore.New(cfg.Mailstore.Root)
	if cfg.Mailstore.ObjectStore.Enabled {
		blob, err := openObjectStore(cfg)
		if err != nil {
			return nil, err
		}
		ms.SetObjectStore(blob, slog.Default())
	}
	peers := map[string]bool{}
	for _, name := range cfg.Cluster.MailPeers {
		peers[name] = true
	}
	m.fs = &mailcluster.Backend{Context: ctx, Node: node, Directory: directory, Store: store, Mailstore: ms, Peers: peers, Client: mailcluster.NewClient(clientTLS), Before: func() error { return checkClusterVolume(cfg) }, MaxBytes: max(128<<20, 2*cfg.SMTP.MaxSize+(1<<20))}
	ms.SetRouter(m.fs)
	localCfg := *cfg
	localCfg.Cluster.RuntimeMailWorker = true
	targets := mailProtocols(cfg.Cluster.BasePort)
	localCfg.SMTP.MX = targets["smtp"]
	localCfg.SMTP.Submission = targets["submission"]
	localCfg.SMTP.SMTPS = targets["smtps"]
	localCfg.IMAP.Listen = targets["imap"]
	localCfg.IMAP.IMAPS = targets["imaps"]
	localCfg.POP3.Listen = targets["pop3"]
	localCfg.POP3.POP3S = targets["pop3s"]
	localCfg.ManageSieve.Listen = targets["sieve"]
	tlsManager, err := tlsutil.NewReadOnlyManager(ctx, &localCfg)
	if err != nil {
		return nil, err
	}
	idle := imapserver.NewHub(store)
	bus := imapserver.NewPGBus(idle, store.DB(), cfg.Storage.Postgres.DSN, slog.Default())
	idle.SetCluster(bus)
	if err = bus.Start(ctx); err != nil {
		return nil, err
	}
	notifications := notify.NewHub()
	m.journal = &notify.Journal{Store: store, Hub: notifications}
	if err := m.journal.Start(ctx, cfg.Storage.Postgres.DSN); err != nil {
		return nil, err
	}
	notifications.SetSink(func(user string, ev notify.Event) error {
		deadline, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return m.journal.Publish(deadline, user, ev)
	})
	mailNotifications := notify.NewHub()
	mailNotifications.SetSink(mailNotificationSink(ctx, m.journal.Publish))
	engine := sieve.New(store, ms, slog.Default())
	engine.Notifier = notify.Fanout{Idle: idle, Hub: mailNotifications, ResolveUserID: func(email string) string {
		u, err := store.GetUserByEmail(ctx, email)
		if err != nil {
			return ""
		}
		return u.ID
	}}
	m.smtp = smtp.New(&localCfg, slog.Default(), store, layer, ms, engine, tlsManager, ha.AlwaysLeader{}, nil)
	m.smtp.SetDeliveryRouter(m.deliver)
	m.smtp.SetRateLimitCheck(directory.TakeRate)
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				deadline, cancel := context.WithTimeout(ctx, 3*time.Second)
				err := directory.CleanRates(deadline)
				cancel()
				if err != nil && ctx.Err() == nil {
					slog.Warn("cluster rate counter cleanup failed", "error", err)
				}
			}
		}
	}()
	m.cleanup = append(m.cleanup, func() { _ = m.smtp.Shutdown(context.Background()) })
	if err = m.smtp.Start(ctx); err != nil {
		return nil, err
	}
	writers := cluster.WriterGate{Directory: directory, Node: node, Resolve: func(ctx context.Context, id string) (cluster.Route, error) {
		return directory.Resolve(ctx, mailcluster.Account(id))
	}}
	if sqlStore, ok := store.(*storage.Store); ok {
		learning := &spam.LearningWorker{Store: sqlStore, Mailstore: ms, Config: func() config.SpamConfig { return learningHub.Config().Spam }, Refresh: learningHub.Load, Log: slog.Default(), Writers: writers, Jobs: func(ctx context.Context) ([]storage.SpamLearningJob, error) {
			return sqlStore.DueSpamLearningForNode(ctx, node.ID, node.Incarnation)
		}}
		go learning.Run(ctx)
	}
	m.collector, err = fetchmail.New(&localCfg, slog.Default(), store, ms)
	if err != nil {
		return nil, fmt.Errorf("mail collector: %w", err)
	}
	if m.collector != nil {
		if err = m.collector.SetClusterOwner(node, writers); err != nil {
			return nil, err
		}
		m.collector.Notifier = engine.Notifier
		m.collector.Start(ctx)
	}
	m.importer, err = migrate.New(&localCfg, slog.Default(), store, ms)
	if err != nil {
		return nil, err
	}
	if m.importer != nil {
		if err = m.importer.SetClusterImports(node, writers); err != nil {
			return nil, err
		}
		m.importer.Start(ctx)
	}
	imap := imapserver.New(&localCfg, slog.Default(), store, layer, ms, idle, tlsManager, writers)
	m.cleanup = append(m.cleanup, func() { _ = imap.Shutdown(context.Background()) })
	if err = imap.Start(ctx); err != nil {
		return nil, err
	}
	pop := pop3.New(&localCfg, slog.Default(), store, layer, ms, tlsManager, writers)
	m.cleanup = append(m.cleanup, func() { _ = pop.Shutdown(context.Background()) })
	if err = pop.Start(ctx); err != nil {
		return nil, err
	}
	scripts := managesieve.New(&localCfg, slog.Default(), store, layer, tlsManager)
	m.cleanup = append(m.cleanup, func() { _ = scripts.Shutdown(context.Background()) })
	if err = scripts.Start(ctx); err != nil {
		return nil, err
	}
	api := httpapi.New(cfg, slog.Default(), store, layer, ms, tlsManager, learningHub)
	authSIEM, err := newSIEMExporter(cfg, slog.Default())
	if err != nil {
		return nil, err
	}
	api.SetSIEM(authSIEM)
	if authSIEM != nil {
		go func() { <-ctx.Done(); authSIEM.Close() }()
	}
	api.SetStorageCheck(func() error { return checkClusterVolume(cfg) })
	api.SetFlowSyncSubmit(m.smtp.SubmitAuthenticated)
	api.SetMailCollector(m.collector)
	api.SetMigrate(m.importer)
	if sqlStore, ok := store.(*storage.Store); ok {
		pushService, err := webpush.New(ctx, sqlStore, cfg.Server.Hostname)
		if err != nil {
			return nil, err
		}
		pushService.Start(ctx)
		api.SetWebPush(pushService)
		reminders := &notify.ReminderLoop{Hub: notifications, Store: store, Log: slog.Default(), Writers: writers, AdditionalUsers: pushService.UserIDs}
		reminders.Start(ctx)
		(&notify.TaskLoop{Store: store, Hub: notifications, Log: slog.Default()}).Start(ctx)
	}
	api.SetNotify(notifications)
	api.SetNotificationJournal(m.journal)
	api.SetBackgroundOwner(storage.BackgroundOwner{NodeID: node.ID, Incarnation: node.Incarnation, Timeout: cfg.Cluster.Timeout}, writers, m.fs.ForOwner)
	api.StartBackgroundWorkers(ctx)
	m.cleanup = append(m.cleanup, api.StartFlowSyncHistory())
	m.handler = api.MailHandler()
	m.api = api
	m.authHandler = api.AuthenticationHandler()
	ready = true
	return m, nil
}

func mailProtocols(base int) map[string]string { return internalProtocols(base + 10) }

func (m *mailRuntime) serveFiles(w http.ResponseWriter, r *http.Request) {
	// The outer mTLS/epoch guard verified service:files ownership. Initial
	// restore recovery and every file writer use this one Server/lock domain.
	if err := m.prepareFiles(); err != nil {
		http.Error(w, "file recovery requires attention", 503)
		return
	}
	m.fileHandler.ServeHTTP(w, r)
}

func (m *mailRuntime) prepareFiles() error {
	if err := checkClusterVolume(m.cfg); err != nil {
		return err
	}
	m.fileOnce.Do(func() { m.fileHandler, m.fileError = m.api.FileServiceHandler(m.ctx) })
	if m.deployment != nil {
		state := "active"
		if m.fileError != nil {
			state = "error"
		}
		m.deployment.Set("files", state)
	}
	return m.fileError
}

// Start maintenance without waiting for a browser. Briefly allow the second
// backend to register so singleton service groups can be placed independently.
func (m *mailRuntime) warmFiles() {
	started := time.Now()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		deadline, cancel := context.WithTimeout(m.ctx, 5*time.Second)
		nodes, err := m.directory.Nodes(deadline)
		ready := 0
		for _, node := range nodes {
			if node.State == "ready" {
				ready++
			}
		}
		if err == nil && (ready >= 2 || time.Since(started) >= m.cfg.Cluster.Timeout) {
			var route cluster.Route
			route, err = m.directory.Resolve(deadline, filesKey)
			if err == nil && route.NodeID == m.node.ID && route.Incarnation == m.node.Incarnation && m.directory.Check(deadline, route) == nil {
				_ = m.prepareFiles()
			}
		}
		cancel()
		select {
		case <-m.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *mailRuntime) bind(ms *mailstore.Store) {
	copy := *m.fs
	copy.Mailstore = ms
	ms.SetRouter(&copy)
}

func (m *mailRuntime) post(ctx context.Context, route cluster.Route, method string, packet mailControl) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	packet.Route = route
	body, err := json.Marshal(packet)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, "POST", route.URL+mailcluster.Prefix+method, bytes.NewReader(body))
	if err != nil {
		return err
	}
	response, err := m.fs.Client.Do(request)
	if err != nil {
		return fmt.Errorf("mail backend unavailable; operation outcome may be unknown: %w", err)
	}
	defer response.Body.Close()
	var result mailControlResult
	if err = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&result); err != nil {
		return errors.New("invalid mail backend response")
	}
	if response.StatusCode != 200 || result.Error != "" {
		if result.Code >= 400 && result.Code <= 599 {
			return &gosmtp.SMTPError{Code: result.Code, Message: "Remote delivery policy rejected the message"}
		}
		return fmt.Errorf("mail backend rejected operation (%d)", response.StatusCode)
	}
	return nil
}

func (m *mailRuntime) deliver(ctx context.Context, u *storage.User, in smtp.ClusterDelivery) (bool, error) {
	route, err := m.directory.Resolve(ctx, mailcluster.Account(u.ID))
	if err != nil {
		return true, err
	}
	if route.NodeID == m.node.ID && route.Incarnation == m.node.Incarnation {
		return false, m.directory.Check(ctx, route)
	}
	return true, m.post(ctx, route, "deliver", mailControl{Delivery: in})
}

func (m *mailRuntime) submit(ctx context.Context, u *storage.User, recipients []string, data []byte) error {
	if u == nil {
		return errors.New("sender required")
	}
	route, err := m.directory.Resolve(ctx, mailcluster.Account(u.ID))
	if err != nil {
		return err
	}
	if route.NodeID == m.node.ID && route.Incarnation == m.node.Incarnation {
		if err = m.directory.Check(ctx, route); err != nil {
			return err
		}
		return m.smtp.SubmitAuthenticated(ctx, u, recipients, data)
	}
	return m.post(ctx, route, "submit", mailControl{UserID: u.ID, Recipients: recipients, Data: data})
}

func (m *mailRuntime) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == mailcluster.Prefix+"fs" {
		m.fs.ServeHTTP(w, r)
		return
	}
	write := func(status int, result mailControlResult) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(result)
	}
	if !m.fs.PeerAllowed(r) {
		write(403, mailControlResult{Error: "backend certificate required"})
		return
	}
	if r.Method != "POST" {
		write(405, mailControlResult{Error: "POST required"})
		return
	}
	var packet mailControl
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, max(128<<20, 2*m.cfg.SMTP.MaxSize+(1<<20))))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&packet) != nil {
		write(400, mailControlResult{Error: "invalid packet"})
		return
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		write(400, mailControlResult{Error: "invalid packet"})
		return
	}
	if packet.Route.NodeID != m.node.ID || packet.Route.Incarnation != m.node.Incarnation || m.directory.Check(r.Context(), packet.Route) != nil {
		write(503, mailControlResult{Error: "stale owner"})
		return
	}
	if err := checkClusterVolume(m.cfg); err != nil {
		write(503, mailControlResult{Error: "shared volume unavailable"})
		return
	}
	var err error
	switch strings.TrimPrefix(r.URL.Path, mailcluster.Prefix) {
	case "deliver":
		var target *storage.User
		target, err = m.store.ResolveRecipient(r.Context(), packet.Delivery.Recipient)
		if err == nil && packet.Route.Account != mailcluster.Account(target.ID) {
			err = cluster.ErrNotOwner
		}
		if err == nil {
			err = m.smtp.DeliverCluster(r.Context(), packet.Delivery)
		}
	case "submit":
		var user *storage.User
		user, err = m.store.GetUserByID(r.Context(), packet.UserID)
		if err == nil && (!user.Enabled || packet.Route.Account != mailcluster.Account(user.ID)) {
			err = cluster.ErrNotOwner
		}
		if err == nil {
			err = m.smtp.SubmitAuthenticated(r.Context(), user, packet.Recipients, packet.Data)
		}

	default:
		write(404, mailControlResult{Error: "unknown operation"})
		return
	}
	if err != nil {
		write(503, mailControlResult{Error: "mail operation failed", Code: smtpErrorCode(err)})
		return
	}
	write(200, mailControlResult{})
}

func smtpErrorCode(err error) int {
	var wire *gosmtp.SMTPError
	if errors.As(err, &wire) {
		return wire.Code
	}
	return 0
}

// loopback HTTP is not used by the frontend; native streams are protected by
// PROXY-aware listeners inside the authenticated cluster tunnel.
func mailHTTPPath(path string) bool {
	// Attachment staging and message composition access Files and its local
	// locks. Keep them with the exclusive file service; SMTP submission and Maildir I/O still
	// delegate to the appropriate mailbox owners.
	if path == "/api/v1/mail/send" || path == "/api/v1/mail/attachments" || (strings.HasPrefix(path, "/api/v1/mail/messages/") && strings.Contains(path, "/attachments/") && strings.HasSuffix(path, "/prepare")) {
		return false
	}
	return httpapi.IsCollaborationPath(path) || path == "/api/v1/migration" || strings.HasPrefix(path, "/api/v1/migration/") || path == "/api/v1/mail-sources" || strings.HasPrefix(path, "/api/v1/mail-sources/") || path == "/api/v1/mail" || strings.HasPrefix(path, "/api/v1/mail/") || strings.HasPrefix(strings.ToLower(path), "/ews/") || strings.HasPrefix(path, "/Microsoft-Server-ActiveSync")
}

// Stop transport acceptance and context-aware work before the owner closes SQL.
// A kernel call blocked on NFS still requires infrastructure fencing.
func (m *mailRuntime) Shutdown() {
	if m == nil {
		return
	}
	if m.stop != nil {
		m.stop()
	}
	for i := len(m.cleanup) - 1; i >= 0; i-- {
		m.cleanup[i]()
	}
}
