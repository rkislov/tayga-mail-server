package httpapi

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/backup/center"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/dav"
	"github.com/tayga/tms/internal/fetchmail"
	"github.com/tayga/tms/internal/flowsync"
	"github.com/tayga/tms/internal/frontend"
	"github.com/tayga/tms/internal/ha"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/mattermost"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/metrics"
	"github.com/tayga/tms/internal/migrate"
	"github.com/tayga/tms/internal/notify"
	"github.com/tayga/tms/internal/reliability"
	"github.com/tayga/tms/internal/settings"
	"github.com/tayga/tms/internal/siem"
	"github.com/tayga/tms/internal/sipserver"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/tlsutil"
	"github.com/tayga/tms/internal/topology"
	"github.com/tayga/tms/internal/webpush"
)

// Server exposes health, metrics, auth API, and the embedded Web UI.
type Server struct {
	backupCenter            *center.Center
	reliabilitySnapshot     func() *reliability.Snapshot
	clientCertificateIssuer *clientCertificateIssuer
	deployment              *topology.Provider
	backgroundOnce          sync.Once
	backgroundOwner         *storage.BackgroundOwner
	backgroundGate          ha.WriterGate
	backgroundMailstore     func(context.Context, string) (*mailstore.Store, error)
	spaceRecoverySuppressed map[string]bool
	spaceRecoveryBlocked    sync.Map
	spaceCheckpointErrors   map[string]string
	spaceCheckpointReaders  map[string]int
	spaceRecoveryViews      sync.Map
	spaceRecoveryOnce       sync.Once
	spaceRecoveryError      error
	spaceDownloadTickets    map[string]spaceDownloadTicket
	fileSearchMu            sync.Mutex
	fileSearchCache         map[string]fileSearchCacheEntry
	fileRequestUploads      map[string]int
	fileActivities          map[string]*fileActivityState
	mattermostOnce          sync.Once
	mattermostSingletonOnce sync.Once
	mattermostAPI           *mattermost.API
	mailMutationLocks       [128]sync.Mutex
	fileMu                  sync.Mutex
	fileWorkerOnce          sync.Once
	storageCheck            func() error
	uploadLocks             [64]sync.Mutex
	fileDAVLocks            map[string]*fileLockSystem
	officeSessions          map[string]officeSession
	fileComparisons         map[string]fileCompareSession
	calendarSubscriptionsMu sync.Mutex
	calendarFlows           calendarOAuthFlows
	calendarHTTPClient      func() *http.Client
	flowDiagnostics         flowsync.Diagnostics
	flowSubmit              flowsync.SubmitFunc
	log                     *slog.Logger
	cfg                     *config.Config
	hub                     *settings.Hub
	store                   storage.Driver
	authn                   *auth.Layer
	ms                      *mailstore.Store
	tls                     *tlsutil.Manager
	migrate                 *migrate.Service
	collector               *fetchmail.Service
	notify                  *notify.Hub
	notificationJournal     *notify.Journal
	webpush                 *webpush.Service
	siem                    *siem.Exporter
	sip                     *sipserver.Server
	meetings                *meetings.Service
	servers                 []*http.Server
	stopped                 chan struct{}
}

func New(cfg *config.Config, log *slog.Logger, store storage.Driver, authn *auth.Layer, ms *mailstore.Store, tlsMgr *tlsutil.Manager, hub *settings.Hub) *Server {
	if log == nil {
		log = slog.Default()
	}
	var db *sql.DB
	if store != nil {
		db = store.DB()
	}
	return &Server{deployment: topology.New(cfg, db, ""), cfg: cfg, log: log, store: store, authn: authn, ms: ms, tls: tlsMgr, hub: hub}
}

// SetSIEM attaches a CEF syslog exporter (optional).
func (s *Server) SetSIEM(e *siem.Exporter) {
	if s != nil {
		s.siem = e
	}
}

// cfgLive returns DB-merged config when the settings hub is present.
func (s *Server) cfgLive() *config.Config {
	if s.hub != nil {
		if c := s.hub.Config(); c != nil {
			return c
		}
	}
	return s.cfg
}

func (s *Server) FlowSyncHistoryReady() bool { return s.flowDiagnostics.HistoryReady() }

// StartFlowSyncHistory is also used by the mail backend in a cluster.
func (s *Server) StartFlowSyncHistory() func() {
	if s.store == nil {
		return func() {}
	}
	return s.flowDiagnostics.StartHistory(s.store, s.log)
}

// WaitForShutdown lets the application keep SQL open until HTTP requests and
// the last diagnostic batch have drained.
func (s *Server) WaitForShutdown(ctx context.Context) {
	if s.stopped != nil {
		select {
		case <-s.stopped:
		case <-ctx.Done():
			s.log.Warn("HTTP shutdown deadline reached")
		}
	}
}

// Handler builds the HTTP mux (health, auth, DAV, FlowSync, admin UI).
func (s *Server) Handler() http.Handler {
	if err := s.initializeWorkspaceFiles(context.Background()); err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "Space recovery requires attention", 503) })
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/vks/", s.handleVKS)
	mux.HandleFunc(calendarGuestPath, s.handleCalendarVideoGuest)
	mux.HandleFunc("/.well-known/vks/keys/", s.handleVKS)
	mux.HandleFunc("/api/v1/admin/vks", s.handleVKSSettings)
	mux.HandleFunc("/api/v1/admin/vks/nodes", s.handleSFUNodes)
	mux.HandleFunc(gatewayAdminPath, s.handleGatewayAdmin)
	mux.HandleFunc(gatewaySyncPath, s.handleGatewaySync)
	if s.cfgLive().Mattermost.Enabled {
		s.mattermostHandler()
		mux.Handle("/api/v4/", s.mattermostAPI)
		mux.Handle("/mattermost/", mattermost.WebApp(s.cfgLive().Mattermost.WebAppDir, s.mattermostAPI))
		mux.HandleFunc("/mattermost", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/mattermost/", http.StatusTemporaryRedirect)
		})
		mux.HandleFunc("/plugins/", s.mattermostAPI.ServePluginHTTP)
		mux.HandleFunc("/mm/", s.mattermostAPI.ServeScopedPluginHTTP)
		mux.HandleFunc("/hooks/", s.mattermostAPI.ServeIncomingHook)
	} else {
		mux.HandleFunc("/api/v4/", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusNotFound, map[string]any{"id": "tms.mattermost.disabled", "message": "Mattermost compatibility is disabled", "status_code": http.StatusNotFound})
		})
	}

	mux.HandleFunc("/api/v1/calendar/subscriptions", s.handleCalendarSubscriptions)
	mux.HandleFunc("/api/v1/calendar/subscriptions/", s.handleCalendarWrite)
	mux.HandleFunc(calendarOAuthPath, s.handleCalendarOAuth)
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/readyz", s.handleReadyz)
	mux.HandleFunc("/.well-known/mta-sts.txt", s.handleMTASTSPolicy)
	mux.Handle("/metrics", metrics.Handler(s.store, s.deployment))

	s.mountAuthenticationRoutes(mux)
	s.mountAndroidRoutes(mux)
	mux.HandleFunc("/api/v1/sip/calls", s.handleSIPCalls)
	mux.HandleFunc("/api/v1/sip/service-codes", s.handleSIPServiceCodes)
	mux.HandleFunc("/api/v1/admin/sip/calls", s.handleSIPCallLog)
	mux.HandleFunc("/api/v1/sip/web", s.handleSIPWeb)
	mux.HandleFunc("/api/v1/sip/provisioning", s.handleUserPhoneProvisioning)
	mux.HandleFunc("/api/v1/sip/provisioning/", s.handleUserPhoneProvisioning)
	mux.HandleFunc("/api/v1/sip/directory", s.handleSIPDirectory)
	mux.HandleFunc("/api/v1/sip/phonebook", s.handleSIPPhonebook)
	mux.HandleFunc("/api/v1/sip/queues", s.handleSIPQueues)
	mux.HandleFunc("/api/v1/sip/queues/overview", s.handleSIPQueueOverview)
	mux.HandleFunc("/api/v1/sip/queues/stats", s.handleSIPQueueStats)
	mux.HandleFunc("/api/v1/sip/queues/wrapups", s.handleSIPWrapupOverview)
	mux.HandleFunc("/api/v1/sip/queues/callbacks", s.handleSIPQueueCallbacks)
	mux.HandleFunc("/api/v1/sip/queues/callbacks/action", s.handleSIPCallbackAction)
	mux.HandleFunc("/api/v1/sip/wrapups", s.handleSIPWrapups)
	mux.HandleFunc("/api/v1/sip/voicemail", s.handleSIPVoicemail)
	mux.HandleFunc("/api/v1/sip/voicemail/", s.handleSIPVoicemail)
	if s.sip != nil {
		mux.HandleFunc("/provisioningService", s.sip.ServeOpenStageProvisioning)
		mux.HandleFunc("/DeploymentService/LoginService", s.sip.ServeOpenStageProvisioning)
	}
	mux.HandleFunc("/api/v1/me", s.handleMe)
	mux.HandleFunc("GET /outlook/chat/", s.outlookChatAssets)
	mux.HandleFunc("/api/v1/me/outlook-chat", s.handleOutlookChat)
	mux.HandleFunc("/api/v1/me/avatar", s.handleAvatar)
	mux.HandleFunc("/api/v1/me/branding", s.handleBranding)
	mux.HandleFunc("/api/v1/admin/branding/", s.handleAdminBranding)
	mux.HandleFunc("/api/v1/me/password", s.handleChangePassword)
	mux.HandleFunc("/api/v1/mail/signature", s.handleSignature)
	mux.HandleFunc("/api/v1/travel", s.handleTravel)
	mux.HandleFunc("/api/v1/travel/", s.handleTravel)
	mux.HandleFunc("/api/v1/mail/image-preferences", s.handleMailImages)
	mux.HandleFunc("/api/v1/mail/", s.handleMail)
	mux.HandleFunc("/api/v1/mail", s.handleMail)
	mux.HandleFunc("/api/v1/calendar/", s.handleCalendar)
	mux.HandleFunc("/api/v1/calendar", s.handleCalendar)
	mux.HandleFunc("/api/v1/notes/", s.handleNotes)
	mux.HandleFunc("/api/v1/notes", s.handleNotes)
	mux.HandleFunc("/api/v1/tasks", s.handleTasks)
	mux.HandleFunc("/api/v1/tasks/", s.handleTasks)
	mux.HandleFunc("/api/v1/contacts/", s.handleContacts)
	mux.HandleFunc("/api/v1/contacts", s.handleContacts)
	mux.HandleFunc("/api/v1/directory", s.handleDirectory)
	mux.HandleFunc("/api/v1/admin/directory", s.handleAdminDirectory)
	mux.HandleFunc("/api/v1/admin/directory/", s.handleAdminDirectory)
	s.mountFileRoutes(mux)
	mux.HandleFunc("/api/v1/sieve/scripts", s.handleSieveScripts)
	mux.HandleFunc("/api/v1/sieve/scripts/", s.handleSieveScripts)
	mux.HandleFunc("/api/v1/admin/welcome/", s.handleAdminWelcome)
	mux.HandleFunc("/api/v1/admin/service-classes", s.handleAdminCoS)
	mux.HandleFunc("/api/v1/admin/service-classes/", s.handleAdminCoS)
	mux.HandleFunc("/api/v1/admin/devices", s.handleAdminDevices)
	mux.HandleFunc("/api/v1/admin/devices/", s.handleAdminDevices)
	mux.HandleFunc("/api/v1/admin/sessions", s.handleAdminSessions)
	mux.HandleFunc("/api/v1/admin/sessions/", s.handleAdminSessions)
	mux.HandleFunc("/api/v1/admin/users", s.handleAdminUsers)
	mux.HandleFunc("/api/v1/admin/users/", s.handleAdminUsers)
	mux.HandleFunc("/api/v1/admin/resources", s.handleAdminResources)
	mux.HandleFunc("/api/v1/admin/resources/", s.handleAdminResources)
	mux.HandleFunc("/api/v1/admin/tenant", s.handleAdminTenant)
	mux.HandleFunc("/api/v1/admin/tenants", s.handleAdminTenants)
	mux.HandleFunc("/api/v1/admin/tenants/", s.handleAdminTenants)
	mux.HandleFunc("/api/v1/admin/domains", s.handleAdminDomains)
	mux.HandleFunc("/api/v1/admin/domains/", s.handleAdminDomains)
	mux.HandleFunc("/api/v1/admin/tls", s.handleAdminTLS)
	mux.HandleFunc("/api/v1/admin/certs", s.handleAdminCerts)
	mux.HandleFunc("/api/v1/admin/certs/", s.handleAdminCerts)
	mux.HandleFunc("/api/v1/admin/status", s.handleAdminStatus)
	mux.HandleFunc("/api/v1/admin/metrics/history", s.handleAdminMetricHistory)
	mux.HandleFunc("/api/v1/admin/outbound", s.handleAdminOutbound)
	mux.HandleFunc("/api/v1/admin/outbound/", s.handleAdminOutbound)
	mux.HandleFunc("/api/v1/admin/protection/stats", s.handleProtectionStats)
	mux.HandleFunc("/api/v1/admin/quarantine", s.handleAdminQuarantine)
	mux.HandleFunc("/api/v1/admin/quarantine/", s.handleAdminQuarantine)
	for _, endpoint := range []string{"", "/schedule", "/run", "/verify"} {
		mux.HandleFunc("/api/v1/admin/backups"+endpoint, s.handleBackupCenter)
	}
	mux.HandleFunc("/api/v1/admin/backup", s.handleAdminBackup)
	mux.HandleFunc("/api/v1/admin/backup/restore", s.handleAdminBackupRestore)
	mux.HandleFunc("/api/v1/admin/dkim/generate", s.handleAdminDKIM)
	mux.HandleFunc("/api/v1/admin/dkim", s.handleDomainDKIM)
	mux.HandleFunc("/api/v1/admin/mattermost/federation", s.handleMattermostFederation)
	mux.HandleFunc("/api/v1/admin/mattermost/federation/", s.handleMattermostFederation)
	mux.HandleFunc("/api/v1/admin/mattermost", s.handleMattermostSettings)
	mux.HandleFunc("/api/v1/admin/mattermost/", s.handleMattermostSettings)
	mux.HandleFunc("/api/v1/admin/settings", s.handleAdminSettings)
	mux.HandleFunc("/api/v1/admin/settings/", s.handleAdminSettings)
	mux.HandleFunc("/api/v1/mail-sources", s.handleMailSources)
	mux.HandleFunc("/api/v1/mail-sources/", s.handleMailSources)
	mux.HandleFunc("/api/v1/migration", s.handleMigration)
	mux.HandleFunc("/api/v1/migration/", s.handleMigration)
	mux.HandleFunc("/api/v1/admin/migration", s.handleAdminMigration)
	mux.HandleFunc("/api/v1/admin/mail-log", s.handleAdminMailLog)
	mux.HandleFunc("/api/v1/push", s.handleWebPush)
	mux.HandleFunc(pushStatusPath, s.handleWebPush)
	mux.HandleFunc("/api/v1/notifications", s.handleNotifications)
	mux.HandleFunc("/api/v1/notifications/", s.handleNotifications)

	dav.Mount(mux, s.store, s.authn)
	s.flowDiagnostics.Mount(mux, s.cfg, s.log, s.store, s.authn, s.ms, s.flowSubmit)

	web := frontend.Handler()
	mux.Handle("GET /meeting", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Robots-Tag", "noindex")
		public := r.Clone(r.Context())
		public.URL.Path = "/"
		web.ServeHTTP(w, public)
	}))
	mux.Handle("/", web)
	if s.tls != nil {
		return s.workspaceIdentity(s.tls.HTTPChallengeHandler(s.withVKSProxy(s.spaceRecoveryReadIsolation(auth.AndroidWorkspace(s.store, mux)))))
	}
	return s.workspaceIdentity(s.withVKSProxy(s.spaceRecoveryReadIsolation(auth.AndroidWorkspace(s.store, mux))))
}

func (s *Server) workspaceIdentity(next http.Handler) http.Handler {
	if s.cfg.Cluster.RuntimeIncarnation == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Tayga-Workspace-Incarnation", s.cfg.Cluster.RuntimeIncarnation)
		next.ServeHTTP(w, r)
	})
}

func (s *Server) Start(ctx context.Context) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, stopRuntime := context.WithCancel(ctx)
	var listeners []net.Listener
	defer func() {
		if result != nil {
			stopRuntime()
			for _, ln := range listeners {
				_ = ln.Close()
			}
			for _, srv := range s.servers {
				_ = srv.Close()
			}
		}
	}()

	if s.cfgLive().Mattermost.Enabled && s.cfg.Storage.Driver == "postgres" {
		if err := s.mattermostHandler().StartCluster(ctx, s.cfg.Storage.Postgres.DSN); err != nil {
			return err
		}
	}
	if s.cfgLive().Mattermost.Enabled {
		api := s.mattermostHandler()
		s.deployment.SetProbe("mattermost", func() string {
			if api.ClusterReady() {
				return "active"
			}
			return "error"
		})
	}
	if err := s.initializeWorkspaceFiles(ctx); err != nil {
		return err
	}
	var tlsCfg *tls.Config
	if s.tls != nil {
		tlsCfg = s.tls.HTTPConfig()
	} else {
		var err error
		tlsCfg, err = tlsutil.LoadHTTP(s.cfg)
		if err != nil {
			return err
		}
	}
	tlsCfg, err := configureClientCertificateTLS(tlsCfg, s.cfg.ClientCertificateAuth)
	if err != nil {
		return err
	}
	if s.cfg.ClientCertificateAuth.Enabled && s.cfg.ClientCertificateAuth.IssuerCertFile != "" {
		s.clientCertificateIssuer, err = loadClientCertificateIssuer(s.cfg.ClientCertificateAuth, tlsCfg.ClientCAs)
		if err != nil {
			return err
		}
	}
	handler := s.Handler()
	if s.mattermostAPI != nil {
		s.mattermostAPI.RepairAttachmentImageDimensions(ctx)
		s.mattermostAPI.StartPush(ctx)
		s.mattermostAPI.StartFederation(ctx)
		s.mattermostAPI.StartCalendarChatReminders(ctx)
		s.mattermostAPI.StartAgentBackground(ctx)
	}
	if !s.cfg.Cluster.RuntimeWorkspace {
		go s.runCalendarSubscriptions(ctx)
	}
	if !s.cfg.Cluster.RuntimeWorkspace {
		s.StartBackgroundWorkers(ctx)
	}
	if !s.cfg.Cluster.RuntimeWorkspace {
		go s.runUploadCleanup(ctx)
	}

	// Cancellation can arrive while startup is still appending listeners. The
	// closed channel publishes the complete immutable server list to shutdown.
	var stopHTTP3 func(context.Context)
	startupDone := make(chan struct{})
	defer close(startupDone)
	stopHistory := s.StartFlowSyncHistory()
	s.stopped = make(chan struct{})
	go func() {
		defer close(s.stopped)
		defer stopHistory()
		<-ctx.Done()
		if s.mattermostAPI != nil {
			s.mattermostAPI.Close()
		}
		<-startupDone
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if stopHTTP3 != nil {
			stopHTTP3(shutdownCtx)
		}
		for _, ln := range listeners {
			_ = ln.Close()
		}
		for _, srv := range s.servers {
			_ = srv.Shutdown(shutdownCtx)
			_ = srv.Close()
		}
	}()

	httpsAddr := s.cfg.HTTP.TLSListen
	httpAddr := s.cfg.HTTP.Listen

	if httpsAddr != "" {
		if tlsCfg == nil {
			s.log.Warn("http.tls_listen set but TLS certs missing; skipping HTTPS", "addr", httpsAddr)
		} else {
			srv := &http.Server{
				Addr:              httpsAddr,
				Handler:           handler,
				TLSConfig:         tlsCfg,
				ReadHeaderTimeout: 5 * time.Second,
				BaseContext:       func(net.Listener) context.Context { return ctx },
			}
			s.servers = append(s.servers, srv)
			ln, err := net.Listen("tcp", httpsAddr)
			if err != nil {
				return err
			}
			listeners = append(listeners, ln)
			if s.cfg.HTTP.HTTP3 {
				stopHTTP3 = tlsutil.EnableHTTP3(srv, ln.Addr(), s.log)
			}
			s.log.Info("https listening", "addr", httpsAddr)
			go func() {
				if err := srv.ServeTLS(ln, "", ""); err != nil && err != http.ErrServerClosed {
					s.log.Error("https serve stopped", "err", err)
				}
			}()
		}
	}

	if httpAddr != "" {
		var h http.Handler = handler
		if s.cfg.HTTP.RedirectHTTPToTLS && httpsAddr != "" && tlsCfg != nil {
			h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				target := s.cfg.HTTP.PublicURL
				if target == "" {
					host := r.Host
					if h, _, err := net.SplitHostPort(host); err == nil {
						host = h
					}
					target = "https://" + host
					if _, port, err := net.SplitHostPort(httpsAddr); err == nil && port != "443" {
						target += ":" + port
					}
				}
				http.Redirect(w, r, strings.TrimRight(target, "/")+r.URL.RequestURI(), http.StatusMovedPermanently)
			})
		}
		srv := &http.Server{
			Addr:              httpAddr,
			Handler:           h,
			ReadHeaderTimeout: 5 * time.Second,
			BaseContext:       func(net.Listener) context.Context { return ctx },
		}
		s.servers = append(s.servers, srv)
		ln, err := net.Listen("tcp", httpAddr)
		if err != nil {
			return err
		}
		listeners = append(listeners, ln)
		s.log.Info("http listening", "addr", httpAddr)
		go func() {
			if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
				s.log.Error("http serve stopped", "err", err)
			}
		}()
	}

	return ctx.Err()
}

func (s *Server) mattermostHandler() *mattermost.API {
	s.mattermostOnce.Do(func() {
		cfg := s.cfgLive()
		s.mattermostAPI = mattermost.New(s.store, s.authn, s.log, cfg.HTTP.PublicURL)
		s.mattermostAPI.SetAttachmentOffice(s)
		s.mattermostAPI.SetPluginHostDefault(cfg.Mattermost.PluginsEnabled)
		if err := s.mattermostAPI.SetAttachmentDirectory(cfg.MattermostAttachmentsPath()); err != nil {
			s.log.Error("Mattermost attachment storage unavailable", "error", err)
		}

		s.mattermostAPI.SetScopeAuthorizer(s.canManageMattermostScope)
		s.mattermostAPI.SetAgentMailTools(s.agentMailTool)
		if cfg.Mattermost.Federation.Enabled {
			key, e := s.federationCipher()
			if e == nil {
				e = s.mattermostAPI.EnableFederation(key, cfg.Mattermost.Federation.AllowCIDRs)
			}
			if e != nil {
				s.log.Error("federation initialization failed")
			}
		}

		s.mattermostAPI.EnableSIPCalls(func() bool { return s.sip != nil && s.cfgLive().SIP.WebRTC != nil })
		s.mattermostAPI.SetChannelCallStarter(s.startMattermostChannelCall, s.mattermostChannelCallsAllowed)

		if cfg.Cluster.Role == "" {
			s.configureMattermostPlugins(cfg)
		}

	})
	return s.mattermostAPI
}

func (s *Server) handleOIDCRoutes(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/auth/oidc/")
	if strings.HasSuffix(path, "/start") || strings.HasSuffix(path, "/start/") {
		s.handleOIDCStart(w, r)
		return
	}
	if strings.HasSuffix(path, "/callback") || strings.HasSuffix(path, "/callback/") || path == "callback" {
		s.handleOIDCCallback(w, r)
		return
	}
	// Domain-scoped callback: /api/v1/auth/oidc/{domain}/callback
	if strings.Contains(path, "/callback") {
		s.handleOIDCCallback(w, r)
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not_ready", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) SetFlowSyncSubmit(submit flowsync.SubmitFunc) { s.flowSubmit = submit }

func (s *Server) SetDeploymentProvider(p *topology.Provider) { s.deployment = p }

// ClusterMattermost returns the fully configured compatibility API.
func (s *Server) ClusterMattermost() *mattermost.API { return s.mattermostHandler() }

func (s *Server) configureMattermostPlugins(cfg *config.Config) {
	if cfg.Mattermost.PluginsEnabled {
		directory := cfg.Mattermost.PluginDirectory
		if directory == "" {
			directory = filepath.Join(cfg.Mailstore.Root, "mattermost-plugins")
		}
		if err := s.mattermostAPI.EnablePlugins(directory, cfg.HTTP.Admins); err != nil {
			s.log.Error("Mattermost plugin host startup failed", "error", err)
		}
	}
}

// StartClusterMattermostSingleton runs process-local integrations only on the
// fenced Files owner. Mailbox backends retain independent REST/WebSocket APIs.
func (s *Server) StartClusterMattermostSingleton(ctx context.Context) {
	s.mattermostSingletonOnce.Do(func() {
		if !s.cfgLive().Mattermost.Enabled {
			return
		}
		api := s.mattermostHandler()
		s.configureMattermostPlugins(s.cfgLive())
		api.RepairAttachmentImageDimensions(ctx)
		api.StartPush(ctx)
		api.StartFederation(ctx)
		api.StartCalendarChatReminders(ctx)
		api.StartAgentBackground(ctx)
	})
}
