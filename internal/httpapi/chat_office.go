package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/storage"
)

// The document namespace uses a reserved UUID version, separate from user and
// shared-space owners. All access to it goes through chat membership.
func chatOfficeOwner(id string) string {
	sum := sha256.Sum256([]byte("chat-office:" + id))
	key := hex.EncodeToString(sum[:])
	return "c40ff1ce-" + key[:4] + "-8" + key[4:7] + "-a" + key[7:10] + "-" + key[10:22]
}
func isChatOfficeOwner(id string) bool {
	return storage.ValidFileSpaceID(id) && strings.HasPrefix(id, "c40ff1ce-") && id[14] == '8' && id[19] == 'a'
}

func (s *Server) officeAccess(r *http.Request, session officeSession, write bool) bool {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	return s.officeAccessLocked(r, session, write)
}

func (s *Server) officeAccessLocked(r *http.Request, session officeSession, write bool) bool {
	ctx := r.Context()
	user, err := s.store.GetUserByID(ctx, session.User)
	if err != nil || !user.Enabled {
		return false
	}
	if session.ChatAttachment != "" {
		file, _, err := s.mattermostAPI.ChatOfficeAttachment(ctx, user, session.ChatAttachment, false)
		if err != nil {
			return false
		}
		source, err := s.chatFileSourceLocked(ctx, file.ID)
		if err != nil {
			return false
		}
		if source.Owner == "" {
			return session.Owner == chatOfficeOwner(file.ID) && session.Path == file.Name
		}
		if session.Owner != source.Owner || session.Path != source.Path {
			return false
		}
	}
	return s.fileOwnerActive(ctx, session.Owner) && (session.Owner == user.ID || s.fileAccessAllowed(r, session.Owner, user.ID, session.Path, write))
}

func chatOfficeFormat(name, provider string) bool {
	return documentServerType(name) != "" || (strings.EqualFold(filepath.Ext(name), ".odg") && (provider == "" || provider == "collabora"))
}

func (s *Server) ServeChatOffice(w http.ResponseWriter, r *http.Request, user *storage.User, id string) {
	file, _, err := s.mattermostAPI.ChatOfficeAttachment(r.Context(), user, id, false)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	base := strings.TrimRight(s.cfgLive().Files.OfficeURL, "/")
	provider, err := url.Parse(base)
	public, e := url.Parse(s.publicBase())
	if err != nil || e != nil || provider.Scheme != "https" || provider.Host == "" || public.Scheme != "https" || public.Host == "" {
		writeJSON(w, 503, map[string]string{"error": "Online editor is unavailable"})
		return
	}
	if !chatOfficeFormat(file.Name, s.cfgLive().Files.OfficeProvider) ||
		cleanRel(file.Name) != file.Name || filepath.Base(file.Name) != file.Name || strings.ContainsAny(file.Name, "\\\x00") {
		writeJSON(w, 400, map[string]string{"error": "Unsupported document format"})
		return
	}
	source, err := s.chatFileSource(r.Context(), id)
	if err != nil {
		fileError(w, err)
		return
	}
	if source.Owner == "" {
		source = chatDocumentSource{Owner: chatOfficeOwner(id), Path: file.Name}
		if err = s.prepareChatDocument(r.Context(), user, file, source); err != nil {
			fileError(w, err)
			return
		}
	}
	if !chatOfficeFormat(source.Path, s.cfgLive().Files.OfficeProvider) {
		writeJSON(w, 400, map[string]string{"error": "Unsupported document format"})
		return
	}
	session := officeSession{Owner: source.Owner, Path: source.Path, User: user.ID, ChatAttachment: id}
	if !s.officeAccess(r, session, false) {
		http.NotFound(w, r)
		return
	}
	s.openOfficeFile(w, r, source.Owner, user.ID, source.Path, base, s.officeAccess(r, session, true), id)
}

func (s *Server) prepareChatDocument(ctx context.Context, user *storage.User, file chat.Attachment, source chatDocumentSource) error {
	root, err := s.filesRoot(source.Owner)
	if err != nil {
		return err
	}
	pathname, err := safeJoin(root, source.Path)
	if err != nil {
		return err
	}
	if _, err = os.Stat(pathname); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, reader, err := s.mattermostAPI.ChatOfficeAttachment(ctx, user, file.ID, true)
	if err != nil {
		return err
	}
	defer reader.Close()
	stage, _, err := s.stageFile(ctx, source.Owner, reader, file.Size)
	if err != nil {
		return err
	}
	defer s.removeFileStage(stage)
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	if _, err = os.Stat(pathname); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err = s.commitFile(source.Owner, source.Path, stage, fileETag(nil))
	return err
}

func (s *Server) ServeChatDocument(w http.ResponseWriter, r *http.Request, user *storage.User, file chat.Attachment, kind string) bool {
	if s.ms == nil {
		return false
	}
	s.fileMu.Lock()
	unlockFile := sync.OnceFunc(s.fileMu.Unlock)
	defer unlockFile()
	source, err := s.chatFileSourceLocked(r.Context(), file.ID)
	if errors.Is(err, storage.ErrNotFound) {
		http.NotFound(w, r)
		return true
	}
	if err != nil {
		fileError(w, err)
		return true
	}
	isReference := source.Owner != ""
	if !isReference {
		source = chatDocumentSource{Owner: chatOfficeOwner(file.ID), Path: file.Name}
	}
	if !isReference && (file.PostID == "" || kind != "info" && kind != "") {
		return false
	}
	if isReference && kind != "info" && kind != "" {
		http.NotFound(w, r)
		return true
	}
	if !isReference && kind == "info" {
		if documentServerType(file.Name) == "" && !strings.EqualFold(filepath.Ext(file.Name), ".odg") {
			return false
		}
	}
	if isReference && !s.officeAccessLocked(r, officeSession{Owner: source.Owner, Path: source.Path, User: user.ID, ChatAttachment: file.ID}, false) {
		http.NotFound(w, r)
		return true
	}
	// Avoid creating a document directory just to look up an unedited attachment.
	root := filepath.Join(s.ms.Root, "files", source.Owner)
	pathname, err := safeJoin(root, source.Path)
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	latest, err := os.Open(pathname)
	if err != nil && (isReference || !errors.Is(err, os.ErrNotExist)) {
		http.NotFound(w, r)
		return true
	}
	if latest != nil {
		defer latest.Close()
	}
	if latest == nil && kind != "info" {
		return false
	}
	if _, _, err = s.mattermostAPI.ChatOfficeAttachment(r.Context(), user, file.ID, false); err != nil {
		http.NotFound(w, r)
		return true
	}
	if latest != nil {
		info, err := latest.Stat()
		if err != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return true
		}
		file.Size = info.Size()
		file.Name = info.Name()
		if kind == "" {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": file.Name}))
			unlockFile()
			http.ServeContent(w, r, file.Name, info.ModTime(), latest)
			return true
		}
	}
	unlockFile()
	w.Header().Set("Content-Type", "application/json")
	result, _ := json.Marshal(file)
	var model map[string]any
	_ = json.Unmarshal(result, &model)
	model["user_id"] = chat.ID(file.UserID)
	model["extension"] = strings.TrimPrefix(strings.ToLower(filepath.Ext(file.Name)), ".")
	model["has_preview_image"] = false
	model["office_enabled"] = s.ChatOfficeEnabled() && chatOfficeFormat(file.Name, s.cfgLive().Files.OfficeProvider)
	_ = json.NewEncoder(w).Encode(model)
	return true
}

type chatDocumentSource struct{ Owner, Path string }

func (s *Server) chatFileSource(ctx context.Context, id string) (chatDocumentSource, error) {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	return s.chatFileSourceLocked(ctx, id)
}

func (s *Server) chatFileSourceLocked(ctx context.Context, id string) (chatDocumentSource, error) {
	owner, object, err := s.mattermostAPI.ChatFileSource(ctx, id)
	if err != nil || owner == "" {
		return chatDocumentSource{}, err
	}
	if !s.fileOwnerActive(ctx, owner) {
		return chatDocumentSource{}, storage.ErrNotFound
	}
	activity, err := s.fileActivity(owner)
	if err != nil {
		return chatDocumentSource{}, err
	}
	for path, current := range activity.Paths {
		if current == object {
			return chatDocumentSource{Owner: owner, Path: path}, nil
		}
	}
	return chatDocumentSource{}, storage.ErrNotFound
}

func (s *Server) ServeChatFileLink(w http.ResponseWriter, r *http.Request, user *storage.User) {
	var req struct {
		SpaceID   string `json:"space_id"`
		Path      string `json:"path"`
		Channel   string `json:"channel_id"`
		PendingID string `json:"pending_id"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req) != nil || req.Path == "" || cleanRel(req.Path) != req.Path {
		http.Error(w, "Invalid file link", 400)
		return
	}
	ctx := r.Context()
	space, err := s.store.GetFileSpace(ctx, req.SpaceID)
	if err != nil || space.TenantID != user.TenantID || !s.fileAccessAllowed(r, space.ID, user.ID, req.Path, false) {
		http.NotFound(w, r)
		return
	}
	root, err := s.filesRoot(space.ID)
	if err != nil {
		fileError(w, err)
		return
	}
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	if !s.fileAccessAllowed(r, space.ID, user.ID, req.Path, false) {
		http.NotFound(w, r)
		return
	}
	pathname, err := safeJoin(root, req.Path)
	if err != nil {
		fileError(w, err)
		return
	}
	info, err := os.Stat(pathname)
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	activity, err := s.fileActivity(space.ID)
	if err != nil {
		fileError(w, err)
		return
	}
	object := activity.Paths[req.Path]
	if object == "" {
		object = storage.NewID()
		if err = s.appendFileActivity(space.ID, fileActivityEvent{Action: "linked", Object: object, Path: req.Path, Actor: fileActor{ID: user.ID, Source: "chat"}}); err != nil {
			fileError(w, err)
			return
		}
	}
	contentType := mime.TypeByExtension(filepath.Ext(info.Name()))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	if err = s.mattermostAPI.SendChatFileLink(ctx, user, req.Channel, space.ID, object, info.Name(), contentType, info.Size(), req.PendingID); err != nil {
		if errors.Is(err, chat.ErrInvalid) || errors.Is(err, chat.ErrForbidden) || errors.Is(err, storage.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		fileError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) ChatOfficeEnabled() bool { return s.ms != nil && s.cfgLive().Files.OfficeURL != "" }
