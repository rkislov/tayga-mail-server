// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
)

const (
	mapiMailboxPath     = "/mapi/emsmdb"
	mapiAddressPath     = "/mapi/nspi"
	mapiContentType     = "application/mapi-http"
	mapiIdleTimeout     = 15 * time.Minute
	mapiMaxSessions     = 4096
	mapiMaxUserSessions = 24
	mapiMaxBody         = 256 << 10

	mapiInvalidVerb      = 2
	mapiInvalidHeader    = 4
	mapiInvalidOperation = 5
	mapiMissingHeader    = 7
	mapiAnonymousDenied  = 8
	mapiTooLarge         = 9
	mapiSessionNotFound  = 10
	mapiNoPrivilege      = 11
	mapiInvalidBody      = 12
	mapiMissingCookie    = 13
	mapiInvalidSequence  = 15

	mapiContextCookie  = "MapiContext"
	mapiSequenceCookie = "MapiSequence"
	mapiNotSupported   = 0x80040102 // MAPI_E_NO_SUPPORT
)

type mapiSession struct {
	user, tenant, endpoint string
	sequence               string
	expires                time.Time
	busy                   bool
	waitCancel             context.CancelFunc
	waitDisconnected       bool // set under h.mu only by an accepted Disconnect
	notifications          mapiNotifications
	mailbox                mapiMailboxSession
	directory              mapiDirectorySession
}

type mapiHTTP struct {
	store             storage.Driver
	mail              *mailstore.Store
	sender            *mailSubmission
	public            *url.URL
	mu                sync.Mutex
	sessions          map[string]*mapiSession
	notificationWaits int
}

func (d *Diagnostics) mountMAPIHTTP(mux *http.ServeMux, log *slog.Logger, store storage.Driver, authn *auth.Layer, mail *mailstore.Store, sender *mailSubmission, public string) {
	base := mapiPublicURL(public)
	if base == nil {
		log.Warn("experimental FlowSync MAPI/HTTP requires a public HTTPS URL")
		return
	}
	server := &mapiHTTP{store: store, mail: mail, sender: sender, public: base, sessions: make(map[string]*mapiSession)}
	if d != nil {
		d.mu.Lock()
		d.mapi = server
		d.mu.Unlock()
	}
	for _, path := range []string{mapiMailboxPath, mapiAddressPath} {
		handler := authMiddleware(authn, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			server.serve(w, r, path)
		}))
		secured := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if trace := traceRequest(r); trace != nil {
				trace.MAPIEndpoint = path
				trace.Command = mapiLogOperation(r.Header.Get("X-RequestType"))
			}
			if r.TLS == nil {
				http.NotFound(w, r)
				return
			}
			handler.ServeHTTP(w, r)
		})
		// Record request metadata only, never raw binary data or authentication cookies.
		mux.Handle(path, d.logRequests(log, "mapi-http", secured))
		mux.Handle(path+"/{$}", d.logRequests(log, "mapi-http", secured))
	}
}

func mapiPublicURL(public string) *url.URL {
	base, err := url.Parse(public)
	if err != nil || base.Scheme != "https" || base.Hostname() == "" || base.User != nil {
		return nil
	}
	return base
}

func mapiEndpointURL(public *url.URL, path string, user *storage.User) string {
	address := url.URL{Scheme: public.Scheme, Host: public.Host, Path: path,
		RawQuery: url.Values{"MailboxId": {mapiMailboxID(user)}}.Encode()}
	return address.String()
}

func (h *mapiHTTP) serve(w http.ResponseWriter, r *http.Request, endpoint string) {
	start := time.Now()
	operation := r.Header.Get("X-RequestType")
	respond := func(code int, description string, body []byte) {
		mapiRespond(w, r, start, code, description, body)
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		respond(mapiInvalidVerb, "POST required", nil)
		return
	}
	user, ok := userFrom(r.Context())
	if !ok || !user.Enabled || user.AuthSource == "resource" || !storage.ServiceAllowed(r.Context(), h.store, user, "imap") {
		respond(mapiNoPrivilege, "mailbox access denied", nil)
		return
	}
	if operation == "" || r.Header.Get("X-RequestId") == "" {
		respond(mapiMissingHeader, "request type and request ID required", nil)
		return
	}
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != mapiContentType {
		respond(mapiInvalidHeader, "invalid content type", nil)
		return
	}
	if id := r.URL.Query().Get("MailboxId"); id != "" &&
		!strings.EqualFold(id, user.Email) && !strings.EqualFold(id, mapiMailboxID(user)) {
		respond(mapiNoPrivilege, "mailbox access denied", nil)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, mapiMaxBody))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			respond(mapiTooLarge, "request body too large", nil)
		} else {
			respond(mapiInvalidBody, "cannot read request body", nil)
		}
		return
	}

	if endpoint == mapiMailboxPath && operation == "Connect" || endpoint == mapiAddressPath && operation == "Bind" {
		h.connect(w, r, user, endpoint, operation, body, start)
		return
	}
	if endpoint == mapiMailboxPath && operation == "NotificationWait" {
		h.waitForNotification(w, r, user, body, start)
		return
	}
	if operation == "PING" && len(body) != 0 {
		respond(mapiInvalidBody, "PING requires an empty request body", nil)
		return
	}
	closing := endpoint == mapiMailboxPath && operation == "Disconnect" || endpoint == mapiAddressPath && operation == "Unbind"
	var result []byte
	var run func(*mapiSession) []byte
	switch {
	case operation == "PING":
	case closing:
		if operation == "Unbind" && len(body) >= 4 {
			body = body[4:]
		}
		if mapiValidAux(body) {
			result = mapiWords(0, 0, 0)
		}
	case endpoint == mapiMailboxPath && operation == "Execute":
		rop, maxOutput, valid := mapiExecuteFrame(body)
		if len(body) == 0 {
			maxOutput, valid = mapiRPCMaxPayload+mapiRPCHeaderSize, true
		}
		if valid && len(rop) == 0 && maxOutput == 0 {
			maxOutput = mapiRPCMaxPayload + mapiRPCHeaderSize
		}
		if valid {
			run = func(session *mapiSession) []byte {
				return session.mailbox.execute(r.Context(), h.store, h.mail, h.sender, user, rop, maxOutput, start, &session.notifications)
			}
		}
	case endpoint == mapiAddressPath && (operation == "GetMailboxUrl" || operation == "GetAddressBookUrl"):
		result = h.referenceURL(user, operation, body)
	case endpoint == mapiAddressPath && operation == "DNToMId":
		if names, valid := mapiDirectoryNames(body); valid {
			run = func(s *mapiSession) []byte {
				return s.directory.resolve(r.Context(), h.store, user, names)
			}
		}
	case endpoint == mapiAddressPath && operation == "GetProps":
		if query, valid := mapiDirectoryProperties(body); valid {
			run = func(s *mapiSession) []byte {
				return s.directory.properties(r.Context(), h.store, user, query)
			}
		}
	case endpoint == mapiAddressPath && nspiRequestType(operation):
		if query, valid := nspiReadRequest(operation, body); valid {
			run = func(s *mapiSession) []byte {
				return h.runNSPI(r.Context(), s, operation, user, query)
			}
		}
	default:
		respond(mapiInvalidOperation, "operation unavailable on this endpoint", nil)
		return
	}
	if operation != "PING" && result == nil && run == nil {
		respond(mapiInvalidBody, "invalid binary request", nil)
		return
	}

	session, code := h.advance(w, r, user, endpoint, operation, closing, run != nil, start)
	if code != 0 {
		respond(code, "session invalid or unavailable", nil)
		return
	}
	if run != nil {
		defer func() {
			h.mu.Lock()
			session.busy = false
			if cookie, err := r.Cookie(mapiContextCookie); err == nil && h.sessions[cookie.Value] != session {
				session.mailbox.releaseStreamLocks()
			}
			h.mu.Unlock()
		}()
		result = run(session)
	}
	if trace := traceRequest(r); trace != nil && len(result) >= 4 {
		status := binary.LittleEndian.Uint32(result)
		if endpoint == mapiAddressPath && status == 0 && len(result) >= 8 {
			status = binary.LittleEndian.Uint32(result[4:])
		}
		trace.MAPIPayloadStatus = fmt.Sprintf("0x%08x", status)
	}
	respond(0, "", result)
}

// Request type names are short ASCII tokens. Avoid putting arbitrary headers in logs.
func mapiLogOperation(operation string) string {
	if len(operation) > 32 {
		return "invalid"
	}
	for _, c := range operation {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return "invalid"
		}
	}
	return operation
}

func (h *mapiHTTP) connect(w http.ResponseWriter, r *http.Request, user *storage.User, endpoint, operation string, body []byte, now time.Time) {
	var code int
	var response []byte
	var directory mapiDirectorySession
	if operation == "Connect" {
		code = mapiConnectStatus(body, user)
		response = mapiConnectResponse(user)
	} else {
		code = mapiBindStatus(body)
		if code == 0 {
			directory.guid = uuid.New()
			response = mapiBindResponse(directory.guid)
		}
	}
	if code != 0 {
		mapiRespond(w, r, now, code, "invalid identity or binary request", nil)
		return
	}
	token, sequence := storage.NewID(), storage.NewID()
	h.mu.Lock()
	if cookie, err := r.Cookie(mapiContextCookie); err == nil {
		if existing, ok := h.sessions[cookie.Value]; ok && existing.belongsTo(user, endpoint) {
			if !existing.busy {
				existing.mailbox.releaseStreamLocks()
			}
			delete(h.sessions, cookie.Value)
		}
	}
	count := 0
	for key, existing := range h.sessions {
		if !existing.expires.After(now) {
			if !existing.busy {
				existing.mailbox.releaseStreamLocks()
			}
			delete(h.sessions, key)
		} else if existing.user == user.ID && existing.tenant == user.TenantID {
			count++
		}
	}
	if len(h.sessions) >= mapiMaxSessions || count >= mapiMaxUserSessions {
		h.mu.Unlock()
		mapiRespond(w, r, now, 1, "session limit reached", nil)
		return
	}
	h.sessions[token] = &mapiSession{
		notifications: mapiNotifications{hub: h},
		user:          user.ID, tenant: user.TenantID, endpoint: endpoint,
		sequence: sequence, expires: now.Add(mapiIdleTimeout), directory: directory,
	}
	h.mu.Unlock()
	mapiSetCookie(w, endpoint, mapiContextCookie, token, 0)
	mapiSetCookie(w, endpoint, mapiSequenceCookie, sequence, 0)
	mapiExpiration(w)
	mapiRespond(w, r, now, 0, "", response)
}

func (h *mapiHTTP) advance(w http.ResponseWriter, r *http.Request, user *storage.User, endpoint, operation string, closing, exclusive bool, now time.Time) (*mapiSession, int) {
	cookie, err := r.Cookie(mapiContextCookie)
	if err != nil {
		return nil, mapiMissingCookie
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	session, ok := h.sessions[cookie.Value]
	if !ok || !session.expires.After(now) {
		if ok && !session.busy {
			session.mailbox.releaseStreamLocks()
		}
		delete(h.sessions, cookie.Value)
		return nil, mapiSessionNotFound
	}
	if !session.belongsTo(user, endpoint) {
		return nil, mapiNoPrivilege
	}
	if operation != "PING" {
		sequence, err := r.Cookie(mapiSequenceCookie)
		if err != nil {
			return nil, mapiMissingCookie
		}
		if session.busy || sequence.Value != session.sequence {
			return nil, mapiInvalidSequence
		}
		session.sequence = storage.NewID()
	}
	if closing {
		if session.waitCancel != nil {
			session.waitDisconnected = operation == "Disconnect"
			session.waitCancel()
		}
		if !session.busy {
			session.mailbox.releaseStreamLocks()
		}
		delete(h.sessions, cookie.Value)
		mapiSetCookie(w, endpoint, mapiContextCookie, "", -1)
		mapiSetCookie(w, endpoint, mapiSequenceCookie, "", -1)
		return nil, 0
	}
	session.expires = now.Add(mapiIdleTimeout)
	if exclusive {
		session.busy = true
	}
	if operation != "PING" {
		mapiSetCookie(w, endpoint, mapiSequenceCookie, session.sequence, 0)
	}
	mapiExpiration(w)
	return session, 0
}

func (s *mapiSession) belongsTo(user *storage.User, endpoint string) bool {
	return s.user == user.ID && s.tenant == user.TenantID && s.endpoint == endpoint
}

func (h *mapiHTTP) referenceURL(user *storage.User, operation string, body []byte) []byte {
	if len(body) < 10 {
		return nil
	}
	dn, aux, valid := mapiReadUnicode(body[4:])
	if !valid || !mapiValidAux(aux) {
		return nil
	}
	endpoint := mapiAddressPath
	allowed := mapiOwnDN(user, dn)
	if operation == "GetMailboxUrl" {
		endpoint = mapiMailboxPath
		allowed = strings.EqualFold(dn, mapiServerDN) || strings.EqualFold(dn, h.public.Hostname())
	}
	if !allowed {
		return nspiAppendAux(mapiUnicode(mapiWords(0, mapiNotFound), ""))
	}
	out := mapiUnicode(mapiWords(0, 0), mapiEndpointURL(h.public, endpoint, user))
	return append(out, 0, 0, 0, 0)
}

func mapiMailboxID(user *storage.User) string {
	_, domain, _ := strings.Cut(user.Email, "@")
	return user.ID + "@" + domain
}

func mapiExpiration(w http.ResponseWriter) {
	w.Header().Set("X-ExpirationInfo", fmt.Sprint(mapiIdleTimeout.Milliseconds()))
}

func mapiSetCookie(w http.ResponseWriter, path, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: path, MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

func mapiRespond(w http.ResponseWriter, r *http.Request, start time.Time, code int, description string, body []byte) {
	headers := w.Header()
	headers.Set("Content-Type", mapiContentType)
	headers.Set("X-RequestType", boundedLog(r.Header.Get("X-RequestType")))
	headers.Set("X-RequestId", boundedLog(r.Header.Get("X-RequestId")))
	if clientInfo := r.Header.Get("X-ClientInfo"); clientInfo != "" {
		headers.Set("X-ClientInfo", clientInfo)
	}
	headers.Set("X-ServerApplication", "Exchange/15.00.0000.000")
	headers.Set("X-ResponseCode", fmt.Sprint(code))
	headers.Set("X-Content-Type-Options", "nosniff")
	if trace := traceRequest(r); trace != nil && code != 0 {
		trace.Result = fmt.Sprintf("mapi_status_%d", code)
	}
	meta := fmt.Sprintf("PROCESSING\r\nDONE\r\nX-ResponseCode: %d\r\nX-ElapsedTime: %d\r\nX-StartTime: %s\r\n",
		code, time.Since(start).Milliseconds(), start.UTC().Format(http.TimeFormat))
	if code != 0 {
		headers.Set("Content-Type", "text/html; charset=utf-8")
		body = []byte("<p>" + html.EscapeString(description) + "</p>")
	}
	meta += "\r\n"
	headers.Set("Content-Length", fmt.Sprint(len(meta)+len(body)))
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, meta)
	_, _ = w.Write(body)
}
