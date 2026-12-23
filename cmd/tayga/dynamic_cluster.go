package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/config"
	embeddedUI "github.com/tayga/tms/internal/frontend"
	"github.com/tayga/tms/internal/httpapi"
	"github.com/tayga/tms/internal/mailcluster"
	"github.com/tayga/tms/internal/mailgateway"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/mattermost"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/metrics"
	"github.com/tayga/tms/internal/settings"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/tlsutil"
	"github.com/tayga/tms/internal/topology"
)

type deploymentRuntimeKey struct{}

const workspaceKey = "service:workspace"
const filesKey = "service:files"
const mattermostPublicKey = "service:mattermost-public"

// Workspace retains control services and global jobs. With sharding enabled,
// Files has its own exclusive group for process-local DAV locks and Office
// sessions. Mattermost shares committed events between backend owners.
func clusterAccount(layer *auth.Layer, r *http.Request) (string, error) {
	if !strings.HasPrefix(strings.TrimPrefix(r.URL.Path, "/mattermost"), "/api/v4/") {
		return workspaceKey, nil
	}
	token := auth.ParseBearerToken(r.Header.Get("Authorization"))
	if token == "" {
		if c, e := r.Cookie("MMAUTHTOKEN"); e == nil {
			token = c.Value
		}
	}
	if token == "" {
		return mattermostPublicKey, nil
	}
	u, err := layer.AuthenticateToken(r.Context(), "", token)
	if err != nil {
		return mattermostPublicKey, nil
	}
	return "mattermost:" + u.ID, nil
}

func dynamicAccount(cfg *config.Config, layer *auth.Layer, r *http.Request) (string, error) {
	if isMattermostSingletonPath(r.URL.Path) {
		if cfg.Cluster.MailSharding {
			return filesKey, nil
		}
		return workspaceKey, nil
	}
	if cfg.Cluster.MailSharding && cluster.AuthIngressRequest(r) {
		return cluster.AuthIngressAccount, nil
	}
	if cfg.Cluster.MailSharding && httpapi.IsFileServicePath(r.URL.Path) {
		return filesKey, nil
	}
	if cfg.Cluster.MailSharding && strings.HasPrefix(r.URL.Path, cluster.TunnelPrefix) {
		key := r.Header.Get("X-Tayga-Cluster-Account")
		if key == cluster.MailIngressAccount && cluster.MailIngressRequest(r) {
			return key, nil
		}
		if strings.HasPrefix(key, "mail:") {
			if _, err := uuid.Parse(strings.TrimPrefix(key, "mail:")); err != nil {
				return "", err
			}
			return key, nil
		}
		return workspaceKey, nil
	}
	if !cfg.Cluster.MailSharding || !mailHTTPPath(r.URL.Path) {
		return clusterAccount(layer, r)
	}
	var user *storage.User
	var err error
	if token := auth.ParseBearerToken(r.Header.Get("Authorization")); token != "" {
		user, err = layer.AuthenticateToken(r.Context(), "", token)
	} else if strings.HasPrefix(r.URL.Path, "/api/v1/notifications") && r.URL.Query().Get("access_token") != "" {
		user, err = layer.AuthenticateToken(r.Context(), "", r.URL.Query().Get("access_token"))
	} else if name, password, ok := r.BasicAuth(); ok {
		user, err = layer.Authenticate(r.Context(), name, password)
	}
	if err != nil || user == nil {
		if httpapi.IsCollaborationPath(r.URL.Path) {
			return "", auth.ErrInvalidCredentials
		}
		return workspaceKey, nil
	}
	// Shared mailbox requests run on the resource owner, retaining the actor's
	// original token; the application still enforces the requested ACL right.
	owner := user.ID
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/mail"), "/"), "/")
	if len(parts) > 1 && (parts[0] == "mailboxes" || parts[0] == "messages") {
		id := parts[1]
		if parts[0] == "messages" {
			if msg, e := layer.Store.GetMessageByID(r.Context(), id); e == nil {
				id = msg.MailboxID
			}
		}
		if box, e := layer.Store.GetMailboxByID(r.Context(), id); e == nil {
			if rights, e := layer.Store.MailboxRightsForUser(r.Context(), box.ID, user.ID); e == nil && strings.Contains(rights, "r") {
				owner = box.UserID
			}
		}
	}
	return mailcluster.Account(owner), nil
}

func runDynamicCluster(parent context.Context, bootstrap *config.Config) error {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	// No Maildir creation, settings migrations, collectors or seed on a frontend.
	store, err := storage.OpenExisting(ctx, bootstrap.Storage)
	if err != nil {
		return err
	}
	defer func() { cancel(nil); store.Close() }()
	db := store.DB()
	// Keep the Store pool policy; overriding its idle limit causes connection
	// churn between bursts of REST and WebSocket authorization.
	hub := settings.NewHub(store, bootstrap)
	if err = hub.Load(ctx); err != nil {
		return err
	}
	cfg := hub.Config()
	serverTLS, clientTLS, err := cluster.LoadTLS(cfg.Cluster.CertFile, cfg.Cluster.KeyFile, cfg.Cluster.CAFile)
	if err != nil {
		return err
	}
	directory := &cluster.Directory{DB: db, Timeout: cfg.Cluster.Timeout}
	// Provisioning must have installed the directory; serving never performs DDL.
	if _, err = directory.Nodes(ctx); err != nil {
		return fmt.Errorf("cluster directory unavailable (run cluster init): %w", err)
	}
	if cfg.Cluster.MeetingRouting {
		if _, err = directory.DB.ExecContext(ctx, `SELECT s.revision,r.release_after,n.observed_at,c.request_hash FROM dynamic_cluster_meeting_state s,dynamic_cluster_sfu_reservations r,dynamic_cluster_sfu_nodes n,dynamic_cluster_meeting_creates c LIMIT 0`); err != nil {
			return fmt.Errorf("meeting state unavailable (run cluster init before starting nodes): %w", err)
		}
		if _, err = directory.Coordinators(ctx); err != nil {
			return fmt.Errorf("meeting directory unavailable (run cluster init before starting nodes): %w", err)
		}
	}
	if cfg.Cluster.MailSharding {
		if err = directory.CheckMailSchema(ctx); err != nil {
			return fmt.Errorf("cluster mail schema unavailable (run cluster init before starting nodes): %w", err)
		}
	}
	layer := auth.NewLayer(store, cfg.LDAP, cfg.MFA, cfg.OIDC)
	layer.Corporate = cfg.Corporate
	layer.StartDirectoryWatch(ctx)
	if cfg.Cluster.Role == "frontend" {
		return runClusterFrontend(ctx, parent, cancel, cfg, directory, layer, clientTLS)
	}
	return runClusterBackend(ctx, parent, cancel, cfg, directory, layer, store, serverTLS, clientTLS)
}

func runClusterFrontend(ctx, parent context.Context, cancel context.CancelCauseFunc, cfg *config.Config, directory *cluster.Directory, layer *auth.Layer, clientTLS *tls.Config) error {
	deployment := topology.New(cfg, directory.DB, "")
	metricHandler := metrics.Handler(layer.Store, deployment)
	frontend := &cluster.HTTPFrontend{Directory: directory, TLS: clientTLS, Account: func(r *http.Request) (string, error) { return dynamicAccount(cfg, layer, r) }}
	frontend.Meeting = clusterMeetingResolver(cfg, layer)
	handler, err := frontend.Handler()
	if err != nil {
		return err
	}
	websocketHandler := (&cluster.WebSocketFrontend{
		Directory: directory, TLS: clientTLS, PublicURL: cfg.HTTP.PublicURL, Context: ctx, DeviceCookie: auth.AndroidDeviceCookie,
		Authenticate: func(ctx context.Context, token string) (string, error) {
			u, err := layer.AuthenticateToken(ctx, "", token)
			if err != nil {
				return "", err
			}
			return "mattermost:" + u.ID, nil
		},
	}).Handler()
	uiHandler := embeddedUI.Handler()
	var httpHandler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cfg.Cluster.MailSharding && embeddedUI.IsAssetPath(r.URL.Path) {
			uiHandler.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/.well-known/caldav" {
			http.Redirect(w, r, "/dav/cal/", http.StatusPermanentRedirect)
			return
		}
		if r.URL.Path == "/.well-known/carddav" {
			http.Redirect(w, r, "/dav/card/", http.StatusPermanentRedirect)
			return
		}
		if cfg.Cluster.MailSharding && (strings.HasPrefix(r.URL.Path, "/dav/cal") || strings.HasPrefix(r.URL.Path, "/dav/card")) {
			w.Header().Set("WWW-Authenticate", `Basic realm="Tayga DAV", Bearer`)
		}
		if cfg.Cluster.MailSharding && r.URL.Path == "/readyz" {
			checkCtx, stop := context.WithTimeout(r.Context(), 3*time.Second)
			_, err := directory.AuthIngress(checkCtx)
			stop()
			if err != nil {
				http.Error(w, "no ready backend", http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path == "/metrics" {
			metricHandler.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/healthz" {
			w.WriteHeader(200)
			return
		}
		if r.URL.Path == "/api/v4/websocket" || r.URL.Path == "/mattermost/api/v4/websocket" {
			websocketHandler.ServeHTTP(w, r)
			return
		}
		handler.ServeHTTP(w, r)
	})
	if cfg.Cluster.MeetingRouting {
		httpHandler = clusterMeetingPages(httpHandler)
	}
	tlsManager, err := tlsutil.NewManager(cfg)
	if err != nil {
		return err
	}
	var servers []*http.Server
	var listeners []net.Listener
	defer func() {
		for _, s := range servers {
			s.Close()
		}
		for _, l := range listeners {
			l.Close()
		}
	}()
	for _, sp := range []struct {
		address string
		secure  bool
	}{{cfg.HTTP.Listen, false}, {cfg.HTTP.TLSListen, true}} {
		if sp.address == "" {
			continue
		}
		var publicTLS *tls.Config
		if sp.secure {
			publicTLS = tlsManager.HTTPConfig()
			if publicTLS == nil {
				return errors.New("cluster frontend HTTPS requires a public certificate")
			}
		}
		ln, err := net.Listen("tcp", sp.address)
		if err != nil {
			return err
		}
		listeners = append(listeners, ln)
		var publicHandler http.Handler = auth.AndroidWorkspace(layer.Store, httpHandler)
		if !sp.secure && cfg.HTTP.RedirectHTTPToTLS && cfg.HTTP.TLSListen != "" {
			publicHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/healthz" || (cfg.Cluster.MailSharding && r.URL.Path == "/readyz") {
					httpHandler.ServeHTTP(w, r)
					return
				}
				http.Redirect(w, r, strings.TrimRight(cfg.HTTP.PublicURL, "/")+r.URL.RequestURI(), http.StatusMovedPermanently)
			})
		}
		s := &http.Server{Handler: publicHandler, ReadHeaderTimeout: 10 * time.Second, TLSConfig: publicTLS}
		if sp.secure && cfg.HTTP.HTTP3 {
			stop := tlsutil.EnableHTTP3(s, ln.Addr(), slog.Default())
			defer func() {
				drain, done := context.WithTimeout(context.Background(), 5*time.Second)
				defer done()
				stop(drain)
			}()
		}
		servers = append(servers, s)
		go func(ln net.Listener, s *http.Server, secure bool) {
			var err error
			if secure {
				err = s.ServeTLS(ln, "", "")
			} else {
				err = s.Serve(ln)
			}
			if err != nil && !errors.Is(err, http.ErrServerClosed) && ctx.Err() == nil {
				cancel(err)
			}
		}(ln, s, sp.secure)
	}
	for protocol, address := range publicProtocols(cfg) {
		if address == "" {
			continue
		}
		ln, err := net.Listen("tcp", address)
		if err != nil {
			return err
		}
		listeners = append(listeners, ln)
		if cfg.Cluster.MailSharding && (protocol == "imap" || protocol == "imaps" || protocol == "pop3" || protocol == "pop3s") {
			gateway := &mailgateway.Gateway{Auth: layer, Directory: directory, PrivateTLS: clientTLS, PublicTLS: tlsManager.TLSConfig()}
			if (protocol == "imaps" || protocol == "pop3s") && gateway.PublicTLS == nil {
				return errors.New("public mail TLS certificate required")
			}
			if protocol == "imap" || protocol == "imaps" {
				go gateway.ServeIMAP(ctx, ln, protocol == "imaps")
			} else {
				go gateway.ServePOP3(ctx, ln, protocol == "pop3s")
			}
			continue
		}
		if cfg.Cluster.MailSharding {
			go cluster.ServeTCPResolved(ctx, ln, clientTLS, protocol, directory.Ingress)
		} else {
			go cluster.ServeTCP(ctx, ln, directory, clientTLS, workspaceKey, protocol)
		}
	}
	deployment.Start(ctx)
	<-ctx.Done()
	if parent.Err() != nil {
		return nil
	}
	return context.Cause(ctx)
}

func publicProtocols(c *config.Config) map[string]string {
	return map[string]string{"smtp": c.SMTP.MX, "submission": c.SMTP.Submission, "smtps": c.SMTP.SMTPS, "imap": c.IMAP.Listen, "imaps": c.IMAP.IMAPS, "pop3": c.POP3.Listen, "pop3s": c.POP3.POP3S, "sieve": c.ManageSieve.Listen}
}

func internalProtocols(base int) map[string]string {
	protocols := []string{"smtp", "submission", "smtps", "imap", "imaps", "pop3", "pop3s", "sieve"}
	targets := map[string]string{}
	for i, name := range protocols {
		targets[name] = net.JoinHostPort("127.0.0.1", strconv.Itoa(base+1+i))
	}
	return targets
}

func configureClusterWorkspace(c *config.Config) {
	targets := internalProtocols(c.Cluster.BasePort)
	for protocol, address := range publicProtocols(c) {
		if address == "" {
			targets[protocol] = ""
		}
	}
	c.HTTP.Listen = net.JoinHostPort("127.0.0.1", strconv.Itoa(c.Cluster.BasePort))
	c.HTTP.TLSListen = ""
	c.HTTP.RedirectHTTPToTLS = false
	c.SMTP.MX = targets["smtp"]
	c.SMTP.Submission = targets["submission"]
	c.SMTP.SMTPS = targets["smtps"]
	c.IMAP.Listen = targets["imap"]
	c.IMAP.IMAPS = targets["imaps"]
	c.POP3.Listen = targets["pop3"]
	c.POP3.POP3S = targets["pop3s"]
	c.ManageSieve.Listen = targets["sieve"]
	c.HA.Mode = "none"
	c.Seed.Enabled = false
	c.Cluster.RuntimeExternalChat = c.Mattermost.Enabled
	c.Mattermost.Enabled = false
	if c.Cluster.MailSharding {
		c.Cluster.RuntimeWorkspace = true
		c.SMTP.MX = ""
		c.SMTP.Submission = ""
		c.SMTP.SMTPS = ""
		c.IMAP.Listen = ""
		c.IMAP.IMAPS = ""
		c.POP3.Listen = ""
		c.POP3.POP3S = ""
		c.ManageSieve.Listen = ""
	}
}

// workspaceRuntime starts the complete legacy writer group exactly once and
// only after directory ownership has been checked. All local ports are private.
type workspaceRuntime struct {
	ctx        context.Context
	cancel     context.CancelCauseFunc
	directory  *cluster.Directory
	node       cluster.Node
	cfg        *config.Config
	once       sync.Once
	available  atomic.Bool
	deployment *topology.Provider
	started    chan struct{}
	run        func(context.Context, *config.Config, func(*config.Config)) error
}

func (w *workspaceRuntime) ready(ctx context.Context) error {
	route, err := w.directory.Resolve(ctx, workspaceKey)
	if err != nil {
		return err
	}
	if route.NodeID != w.node.ID || route.Incarnation != w.node.Incarnation {
		return cluster.ErrNotOwner
	}
	if err = w.directory.Check(ctx, route); err != nil {
		return err
	}
	if err = checkClusterVolume(w.cfg); err != nil {
		return err
	}
	if w.available.Load() {
		return nil
	}
	w.once.Do(func() {
		close(w.started)
		go func() {
			cfg := *w.cfg
			err := w.run(w.ctx, &cfg, func(c *config.Config) {
				configureClusterWorkspace(c)
				c.Cluster.RuntimeIncarnation = w.node.Incarnation
			})
			if w.ctx.Err() == nil {
				if err == nil {
					err = errors.New("workspace service stopped unexpectedly")
				}
				w.cancel(err)
			}
		}()
	})
	address := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(w.cfg.Cluster.BasePort)) + "/readyz"
	client := &http.Client{Timeout: time.Second}
	defer client.CloseIdleConnections()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		response, err := client.Do(req)
		if err == nil {
			response.Body.Close()
			if response.StatusCode == 200 && response.Header.Get("X-Tayga-Workspace-Incarnation") == w.node.Incarnation {
				w.available.Store(true)
				if w.deployment != nil {
					w.deployment.Set("workspace", "active")
				}
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-w.ctx.Done():
			return context.Cause(w.ctx)
		case <-deadline.C:
			return errors.New("workspace startup timed out")
		case <-ticker.C:
		}
	}
}

func runClusterBackend(ctx, parent context.Context, cancel context.CancelCauseFunc, cfg *config.Config, directory *cluster.Directory, layer *auth.Layer, store storage.Driver, serverTLS, clientTLS *tls.Config) error {
	if err := checkClusterVolume(cfg); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", cfg.Cluster.Listen)
	if err != nil {
		return err
	}
	defer ln.Close()
	node := cluster.Node{ID: cfg.Cluster.NodeID, Incarnation: uuid.NewString(), URL: cfg.Cluster.Endpoint, Capacity: cfg.Cluster.Capacity, State: "starting"}
	if err = directory.Register(ctx, node); err != nil {
		return err
	}
	agent := cluster.Agent{Directory: directory, Node: node, Interval: cfg.Cluster.Heartbeat, Stop: func(err error) { cancel(fmt.Errorf("backend heartbeat lost: %w", err)) }}
	agent.Before = func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := checkClusterVolume(cfg); err != nil {
			return err
		}
		return ctx.Err()
	}
	go func() {
		if err := agent.Run(ctx); err != nil && ctx.Err() == nil {
			cancel(err)
		}
	}()
	deployment := topology.New(cfg, directory.DB, node.Incarnation)
	workspace := &workspaceRuntime{ctx: ctx, cancel: cancel, directory: directory, node: node, cfg: cfg, started: make(chan struct{}), run: runServer}
	workspace.ctx = context.WithValue(ctx, deploymentRuntimeKey{}, deployment)
	workspace.deployment = deployment
	var coordinator *meetings.Service
	var meetingHandler http.Handler
	if cfg.Cluster.MeetingRouting && cfg.Cluster.MeetingRooms > 0 {
		coordinator, err = meetings.Start(ctx, cfg.Meetings)
		if err != nil {
			return fmt.Errorf("start meeting coordinator: %w", err)
		}
		defer coordinator.Close()
		if err = directory.RegisterCoordinator(ctx, node, cfg.Cluster.MeetingSite, cfg.Cluster.MeetingRooms); err != nil {
			return fmt.Errorf("register meeting coordinator: %w", err)
		}
		meetingAPI := httpapi.New(cfg, nil, store, layer, nil, nil, nil)
		meetingAPI.SetMeetings(coordinator)
		meetingHandler = meetingAPI.DurableMeetingHandler(directory.DB)
		go meetingAPI.MaintainMeetingRooms(ctx, directory.DB, node)
		go coordinator.MonitorClusterCapacity(ctx, directory.DB)
	}
	var mail *mailRuntime
	if cfg.Cluster.MailSharding {
		mail, err = newMailRuntime(ctx, cfg, node, directory, store, layer, clientTLS)
		if err != nil {
			return err
		}
		defer mail.Shutdown()
		workspace.ctx = context.WithValue(workspace.ctx, mailRuntimeKey{}, mail)
		mail.deployment = deployment
		mail.api.SetDeploymentProvider(deployment)
		close(mail.initialized)
	}
	var mm *mattermost.API
	var mmServer *httpapi.Server
	var mmHandler http.Handler
	if cfg.Mattermost.Enabled {
		if mail != nil {
			mmServer = mail.api
		} else {
			mmServer = httpapi.New(cfg, nil, store, layer, mailstore.New(cfg.Mailstore.Root), nil, nil)
		}
		mm = mmServer.ClusterMattermost()
		defer mm.Close()
		mmHandler = mmServer.MattermostServiceHandler()
		if err = mm.StartCluster(ctx, cfg.Storage.Postgres.DSN); err != nil {
			return err
		}
		deployment.SetProbe("mattermost", func() string {
			if mm.ClusterReady() {
				return "active"
			}
			return "error"
		})
	}
	legacyURL, _ := url.Parse("http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.Cluster.BasePort)))
	legacy := httputil.NewSingleHostReverseProxy(legacyURL)
	legacy.ModifyResponse = func(response *http.Response) error { response.Header.Del("X-Tayga-Workspace-Incarnation"); return nil }
	legacy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
		http.Error(w, "workspace connection failed; operation outcome may be unknown", 502)
	}
	targets := internalProtocols(cfg.Cluster.BasePort)
	if mail != nil {
		targets = mailProtocols(cfg.Cluster.BasePort)
	}
	tunnelReady := workspace.ready
	if mail != nil {
		tunnelReady = func(context.Context) error { return checkClusterVolume(cfg) }
	}
	tunnel := cluster.TunnelHandler(ctx, targets, tunnelReady, true)
	application := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if route, ok := cluster.RequestRoute(r.Context()); ok && route.IsMeeting() {
			if meetingHandler == nil {
				http.Error(w, "meeting coordinator unavailable", http.StatusServiceUnavailable)
				return
			}
			meetingHandler.ServeHTTP(w, r)
			return
		}
		if mail != nil && cluster.AuthIngressRequest(r) {
			mail.authHandler.ServeHTTP(w, r)
			return
		}
		if mail != nil && httpapi.IsFileServicePath(r.URL.Path) {
			mail.serveFiles(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, cluster.TunnelPrefix) {
			tunnel.ServeHTTP(w, r)
			return
		}
		if mail != nil && mailHTTPPath(r.URL.Path) {
			if route, ok := cluster.RequestRoute(r.Context()); ok && strings.HasPrefix(route.Account, "mail:") {
				mail.handler.ServeHTTP(w, r)
				return
			}
		}
		if isMattermostPath(r.URL.Path) {
			if err := checkClusterVolume(cfg); err != nil {
				http.Error(w, "shared volume unavailable", 503)
				return
			}
			if mm == nil {
				http.Error(w, "Mattermost compatibility disabled", 404)
			} else {
				if isMattermostSingletonPath(r.URL.Path) {
					if mail != nil {
						if err := mail.prepareFiles(); err != nil {
							http.Error(w, "file service unavailable", 503)
							return
						}
					} else {
						if err := workspace.ready(r.Context()); err != nil {
							http.Error(w, "workspace unavailable", 503)
							return
						}
						mmServer.StartClusterMattermostSingleton(ctx)
					}
				}
				mmHandler.ServeHTTP(w, r)
			}
			return
		}
		if err := workspace.ready(r.Context()); err != nil {
			http.Error(w, "workspace unavailable", 503)
			return
		}
		legacy.ServeHTTP(w, r)
	})
	frontends := map[string]bool{}
	for _, name := range cfg.Cluster.Frontends {
		frontends[name] = true
	}
	guard := &cluster.HTTPBackend{Directory: directory, Node: node, Frontends: frontends, AllowMailIngress: mail != nil, AllowAuthIngress: mail != nil, Account: func(r *http.Request) (string, error) { return dynamicAccount(cfg, layer, r) }}
	guard.Meeting = clusterMeetingResolver(cfg, layer)
	handler, err := guard.Handler(application)
	if err != nil {
		return err
	}
	metricHandler := metrics.Handler(store, deployment)
	guarded := auth.AndroidWorkspace(store, handler)
	handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/metrics" {
			allowed := false
			if r.TLS != nil && len(r.TLS.VerifiedChains) > 0 && len(r.TLS.VerifiedChains[0]) > 0 {
				name := r.TLS.VerifiedChains[0][0].Subject.CommonName
				allowed = frontends[name]
				for _, peer := range cfg.Cluster.MailPeers {
					allowed = allowed || name == peer
				}
			}
			if !allowed {
				http.Error(w, "monitoring certificate required", http.StatusForbidden)
				return
			}
			if r.Method != http.MethodGet {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			metricHandler.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, mailcluster.Prefix) {
			if mail == nil {
				http.Error(w, "mail sharding disabled", 503)
			} else {
				mail.ServeHTTP(w, r)
			}
			return
		}
		guarded.ServeHTTP(w, r)
	})
	server := &http.Server{Handler: handler, TLSConfig: serverTLS, ReadHeaderTimeout: 10 * time.Second}
	defer server.Close()
	// Bind before announcing, register before accepting, then run heartbeats.
	go func() {
		if err := server.ServeTLS(ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			cancel(err)
		}
	}()
	if err = directory.Activate(ctx, node.ID, node.Incarnation); err != nil {
		return err
	}
	if coordinator != nil {
		go collectMeetingAssignments(ctx, guard, coordinator)
	}
	deployment.Start(ctx)
	if mail != nil {
		go mail.warmFiles()
	}
	recovery := cluster.RecoveryWorker{Directory: directory, Self: node.ID, OnError: func(id string, err error) { slog.Warn("cluster recovery failed", "node", id, "error", err) }}
	recovery.Meetings = coordinator != nil
	if cfg.Cluster.FenceHelper != "" {
		recovery.Fencer = cluster.CommandFencer{Path: cfg.Cluster.FenceHelper}
	}
	go recovery.Run(ctx)
	// Background jobs must run even when no user connects after a transfer.
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			checkCtx, stop := context.WithTimeout(ctx, 35*time.Second)
			err := workspace.ready(checkCtx)
			stop()
			if err != nil && workspace.available.Load() {
				cancel(err)
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	<-ctx.Done()
	if parent.Err() != nil {
		return nil
	}
	return context.Cause(ctx)
}

func checkClusterVolume(cfg *config.Config) error {
	marker, err := os.ReadFile(filepath.Join(filepath.Dir(cfg.Mailstore.Root), ".cluster-volume-id"))
	if err != nil || strings.TrimSpace(string(marker)) != cfg.Cluster.VolumeID {
		return errors.New("cluster shared-volume marker missing or identity mismatch")
	}
	return nil
}

func isMattermostPath(p string) bool {
	for _, root := range []string{"/api/v4", "/mattermost", "/plugins", "/mm", "/hooks", "/api/v1/admin/mattermost"} {
		if p == root || strings.HasPrefix(p, root+"/") {
			return true
		}
	}
	return false
}
func isMattermostSingletonPath(p string) bool {
	if (p == "/mattermost" || strings.HasPrefix(p, "/mattermost/")) && !strings.HasPrefix(p, "/mattermost/api/v4/") {
		return true
	}
	p = strings.TrimPrefix(p, "/mattermost")
	for _, root := range []string{"/plugins", "/mm", "/hooks", "/api/v4/plugins", "/api/v4/commands", "/api/v4/hooks", "/api/v4/config/client", "/api/v1/admin/mattermost"} {
		if p == root || strings.HasPrefix(p, root+"/") {
			return true
		}
	}
	return false
}
