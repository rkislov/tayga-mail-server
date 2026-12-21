package httpapi

import (
	"net/http"

	"github.com/tayga/tms/internal/dav"
)

// MailHandler avoids starting file recovery or global background loops.
func (s *Server) MailHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/notifications", s.handleNotifications)
	mux.HandleFunc("/api/v1/notifications/", s.handleNotifications)
	mux.HandleFunc("/api/v1/push", s.handleWebPush)
	mux.HandleFunc(pushStatusPath, s.handleWebPush)
	mux.HandleFunc("/api/v1/sieve/scripts", s.handleSieveScripts)
	mux.HandleFunc("/api/v1/sieve/scripts/", s.handleSieveScripts)
	mux.HandleFunc("/api/v1/travel", s.handleTravel)
	mux.HandleFunc("/api/v1/travel/", s.handleTravel)
	mux.HandleFunc("/api/v1/calendar/subscriptions", s.handleCalendarSubscriptions)
	mux.HandleFunc("/api/v1/calendar", s.handleCalendar)
	mux.HandleFunc("/api/v1/calendar/", s.handleCalendar)
	mux.HandleFunc("/api/v1/contacts", s.handleContacts)
	mux.HandleFunc("/api/v1/contacts/", s.handleContacts)
	mux.HandleFunc("/api/v1/notes", s.handleNotes)
	mux.HandleFunc("/api/v1/notes/", s.handleNotes)
	mux.HandleFunc("/api/v1/tasks", s.handleTasks)
	mux.HandleFunc("/api/v1/tasks/", s.handleTasks)
	mux.HandleFunc("/api/v1/directory", s.handleDirectory)
	mux.HandleFunc("/api/v1/me", s.handleMe)
	mux.HandleFunc("/api/v1/me/outlook-chat", s.handleOutlookChat)
	mux.HandleFunc("/api/v1/me/branding", s.handleBranding)
	mux.HandleFunc("/api/v1/me/password", s.handleChangePassword)
	mux.HandleFunc("/api/v1/migration", s.handleMigration)
	mux.HandleFunc("/api/v1/migration/", s.handleMigration)
	mux.HandleFunc("/api/v1/mail-sources", s.handleMailSources)
	mux.HandleFunc("/api/v1/mail-sources/", s.handleMailSources)
	mux.HandleFunc("/api/v1/mail/signature", s.handleSignature)
	mux.HandleFunc("/api/v1/mail/image-preferences", s.handleMailImages)
	mux.HandleFunc("/api/v1/mail/", s.handleMail)
	mux.HandleFunc("/api/v1/mail", s.handleMail)
	s.flowDiagnostics.Mount(mux, s.cfg, s.log, s.store, s.authn, s.ms, s.flowSubmit)
	dav.Mount(mux, s.store, s.authn)
	return mux
}
