package httpapi

import (
	"context"
	"net/http"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

// SetStorageCheck is bootstrap-only; it prevents an absent shared mount from
// becoming a local shadow tree on a backend.
func (s *Server) SetStorageCheck(check func() error) { s.storageCheck = check }
func (s *Server) checkSharedStorage() error {
	if s.storageCheck != nil {
		return s.storageCheck()
	}
	return nil
}

// All file writers, editor sessions and DAV locks belong to one fenced service.
func (s *Server) mountFileRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/chat-upload/", s.handleChatUploadPut)
	mux.HandleFunc("/chat-download/", s.handleChatDownload)
	mux.HandleFunc("/api/v1/chat/upload", s.handleChatUploadSlot)
	mux.HandleFunc("/api/v1/files/space-recovery/", s.handleSpaceRecoveryGlobal)
	mux.HandleFunc("/api/v1/files/spaces", s.handleFileSpaces)
	mux.HandleFunc("/api/v1/files/spaces/", s.handleFileSpaces)
	mux.HandleFunc("/dav/spaces/", s.handleFileDAV)
	mux.HandleFunc("/api/v1/files/shares", s.handleFileShares)
	mux.HandleFunc("/api/v1/files/shares/", s.handleFileShares)
	mux.HandleFunc("/api/v1/files/", s.handleFiles)
	mux.HandleFunc("/api/v1/files", s.handleFiles)
	mux.HandleFunc("/dav/files/", s.handleFileDAV)
	mux.HandleFunc("/dav/shared/", s.handleFileDAV)
	mux.HandleFunc("/api/v1/files/library/", s.handleFileLibrary)
	mux.HandleFunc("/api/v1/files/uploads", s.handleFileUploads)
	mux.HandleFunc("/api/v1/files/uploads/", s.handleFileUploads)
	mux.HandleFunc("/api/v1/files/office", s.handleOfficeSession)
	mux.HandleFunc("/api/v1/files/templates", s.handleFileTemplates)
	mux.HandleFunc("/wopi/files/", s.handleWOPI)
	mux.HandleFunc("/office/document/", s.handleDocumentServer)
	mux.HandleFunc("/office/compare/", s.handleOfficeComparison)
	mux.HandleFunc("/calendar/public/", s.handlePublicCalendar)
	mux.HandleFunc("/s/", s.handlePublicShare)
	mux.HandleFunc("/file-request-assets/", s.handleFileRequestAsset)
	mux.HandleFunc(storage.CalendarDownloadPath, s.handleCalendarDownload)
}

func (s *Server) initializeWorkspaceFiles(ctx context.Context) error {
	if s.cfg.Cluster.RuntimeWorkspace {
		return nil
	}
	return s.initializeSpaceRecovery(ctx)
}

func (s *Server) FileServiceHandler(ctx context.Context) (http.Handler, error) {
	if err := s.checkSharedStorage(); err != nil {
		return nil, err
	}
	if err := s.initializeSpaceRecovery(ctx); err != nil {
		return nil, err
	}
	s.StartClusterMattermostSingleton(ctx)
	mux := http.NewServeMux()
	s.mountFileRoutes(mux)
	mux.HandleFunc("/api/v1/mail/", s.handleMail)
	mux.HandleFunc("/api/v1/mail", s.handleMail)
	mux.HandleFunc("/api/v1/me/avatar", s.handleAvatar)
	mux.HandleFunc("/api/v1/calendar/subscriptions", s.handleCalendarSubscriptions)
	s.fileWorkerOnce.Do(func() { go s.runUploadCleanup(ctx); go s.runCalendarSubscriptions(ctx) })
	return s.spaceRecoveryReadIsolation(mux), nil
}

func IsFileServicePath(path string) bool {
	for _, root := range []string{"/api/v1/calendar/subscriptions", "/api/v1/files", "/dav/files", "/dav/shared", "/dav/spaces", "/wopi/files", "/office/document", "/office/compare", "/s", "/file-request-assets", "/chat-upload", "/chat-download", "/api/v1/chat/upload", "/calendar/public", "/calendar-download", "/api/v1/me/avatar"} {
		if path == root || strings.HasPrefix(path, root+"/") {
			return true
		}
	}
	return path == "/api/v1/mail/send" || path == "/api/v1/mail/attachments" || (strings.HasPrefix(path, "/api/v1/mail/messages/") && strings.Contains(path, "/attachments/") && strings.HasSuffix(path, "/prepare"))
}

func IsCollaborationPath(path string) bool {
	for _, root := range []string{"/api/v1/notifications", "/api/v1/push", "/api/v1/sieve/scripts", "/api/v1/travel", "/api/v1/calendar", "/api/v1/contacts", "/api/v1/notes", "/api/v1/tasks", "/api/v1/directory", "/api/v1/me", "/dav/cal", "/dav/card"} {
		if path == root || strings.HasPrefix(path, root+"/") {
			return true
		}
	}
	return false
}
