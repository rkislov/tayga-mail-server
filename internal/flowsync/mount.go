// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
)

// Mount registers FlowSync endpoints for Autodiscover, ActiveSync, EWS and optional MAPI/HTTP.
func Mount(mux *http.ServeMux, cfg *config.Config, log *slog.Logger, store storage.Driver, authn *auth.Layer, ms *mailstore.Store, submit ...SubmitFunc) {
	(*Diagnostics)(nil).Mount(mux, cfg, log, store, authn, ms, submit...)
}

// Mount attaches a server-local diagnostics collector to the protocol handlers.
func (d *Diagnostics) Mount(mux *http.ServeMux, cfg *config.Config, log *slog.Logger, store storage.Driver, authn *auth.Layer, ms *mailstore.Store, submit ...SubmitFunc) {
	if cfg == nil || !cfg.FlowSync.Enabled {
		log.Info("flowsync disabled")
		return
	}
	if d != nil {
		d.mu.Lock()
		d.enabled = true
		d.mu.Unlock()
	}
	public := strings.TrimRight(cfg.HTTP.PublicURL, "/")
	if public == "" {
		public = "http://127.0.0.1" + cfg.HTTP.Listen
	}

	ad := &autodiscover{publicURL: public, hostname: cfg.Server.Hostname, cfg: cfg, store: store}
	sender := &mailSubmission{store: store, ms: ms}
	if len(submit) > 0 {
		sender.submit = submit[0]
	}
	eas := &easHandler{store: store, ms: ms, sender: sender}
	ews := &ewsHandler{store: store, ms: ms, publicURL: public, sender: sender, mattermostEnabled: cfg.ChatAvailable(), outlookRecoveryMailboxes: cfg.FlowSync.EWSOutlookRecoveryMailboxes}

	mapiEnabled := cfg.FlowSync.MAPIHTTPExperimental && cfg.Cluster.Role == "" && store != nil && authn != nil
	var pox http.Handler = http.HandlerFunc(ad.handlePOX)
	if mapiEnabled && cfg.FlowSync.MAPIHTTPAutodiscover {
		ad.mapiBase = mapiPublicURL(public)
		if ad.mapiBase != nil {
			plain := pox
			authenticated := authMiddleware(authn, plain)
			pox = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.TLS != nil && wantsExperimentalMAPIProfile(r) {
					authenticated.ServeHTTP(w, r)
					return
				}
				plain.ServeHTTP(w, r)
			})
		}
	}
	pox = d.logRequests(log, "autodiscover", pox, cfg.FlowSync.ProtocolDebug)
	mux.Handle("/Autodiscover/Autodiscover.xml", pox)
	mux.Handle("/autodiscover/autodiscover.xml", pox)
	mux.Handle("/Autodiscover/", pox)
	mux.Handle("/autodiscover/autodiscover.json", d.logRequests(log, "autodiscover", http.HandlerFunc(ad.handleJSON), cfg.FlowSync.ProtocolDebug))
	mux.Handle("/autodiscover/autodiscover.json/", d.logRequests(log, "autodiscover", http.HandlerFunc(ad.handleJSON), cfg.FlowSync.ProtocolDebug))
	mux.Handle("/.well-known/autoconfig/mail/config-v1.1.xml", d.logRequests(log, "autodiscover", http.HandlerFunc(ad.handleMozilla), cfg.FlowSync.ProtocolDebug))
	mux.Handle("/mail/config-v1.1.xml", d.logRequests(log, "autodiscover", http.HandlerFunc(ad.handleMozilla), cfg.FlowSync.ProtocolDebug))

	mux.Handle("/Microsoft-Server-ActiveSync", d.logRequests(log, "activesync", authMiddleware(authn, eas), cfg.FlowSync.ProtocolDebug))
	mux.Handle("/Microsoft-Server-ActiveSync/", d.logRequests(log, "activesync", authMiddleware(authn, eas), cfg.FlowSync.ProtocolDebug))
	mux.Handle("/EWS/Exchange.asmx", d.logRequests(log, "ews", authMiddleware(authn, ews), cfg.FlowSync.ProtocolDebug))
	mux.Handle("/ews/exchange.asmx", d.logRequests(log, "ews", authMiddleware(authn, ews), cfg.FlowSync.ProtocolDebug))
	photo := d.logRequests(log, "ews", authMiddleware(authn, http.HandlerFunc(ews.serveUserPhoto)), false)
	mux.Handle("/EWS/Exchange.asmx/s/GetUserPhoto", photo)
	mux.Handle("/ews/exchange.asmx/s/GetUserPhoto", photo)
	if mapiEnabled {
		d.mountMAPIHTTP(mux, log, store, authn, ms, sender, public)
	}

	log.Info("flowsync enabled",
		"engine", "FlowSync/1.0",
		"activesync", "/Microsoft-Server-ActiveSync",
		"ews", "/EWS/Exchange.asmx",
		"autodiscover", "/Autodiscover/Autodiscover.xml",
		"mozilla_autoconfig", "/.well-known/autoconfig/mail/config-v1.1.xml",
		"license", "Apache-2.0",
	)
}
