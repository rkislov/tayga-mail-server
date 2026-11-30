package mattermost

import (
	"context"
	"github.com/mattermost/mattermost/server/public/model"
	"net/http"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/storage"
)

// AttachmentOffice bridges chat attachment actions to the configured TMS editors.
type AttachmentOffice interface {
	ChatOfficeEnabled() bool
	ServeChatFileLink(http.ResponseWriter, *http.Request, *storage.User)
	ServeChatOffice(http.ResponseWriter, *http.Request, *storage.User, string)
	ServeChatDocument(http.ResponseWriter, *http.Request, *storage.User, chat.Attachment, string) bool
}

func (s *API) SetAttachmentOffice(office AttachmentOffice) { s.attachmentOffice = office }

func (s *API) ChatOfficeAttachment(ctx context.Context, u *storage.User, id string, content bool) (chat.Attachment, chat.AttachmentContent, error) {
	policy, err := s.policy.Resolve(ctx, userScope(u))
	if err != nil {
		return chat.Attachment{}, nil, err
	}
	if !u.Enabled || !policy.Enabled || u.AuthSource == "bot" || u.AuthSource == "federated" {
		return chat.Attachment{}, nil, chat.ErrForbidden
	}
	file, reader, err := s.chat.Attachment(ctx, u, id, false)
	if err != nil {
		return file, nil, err
	}
	if file.PostID == "" {
		return file, nil, storage.ErrNotFound
	}
	if _, err = s.chat.Post(ctx, u, file.PostID); err != nil {
		return file, nil, err
	}
	if content {
		return s.chat.Attachment(ctx, u, id, true)
	}
	return file, reader, nil
}

func (s *API) ChatFileSource(ctx context.Context, id string) (string, string, error) {
	return s.chat.AttachmentSource(ctx, id)
}
func (s *API) SendChatFileLink(ctx context.Context, u *storage.User, channel, owner, object, name, contentType string, size int64, pendingID string) error {
	_, err := s.chat.SendFileReference(ctx, u, channel, owner, object, name, contentType, size, pendingID)
	return err
}

func (s *API) chatOfficeEnabled(r *http.Request) bool {
	enabled, _ := r.Context().Value(webAppRequestKey{}).(bool)
	return enabled && s.attachmentOffice != nil && s.attachmentOffice.ChatOfficeEnabled()
}

func chatOfficeManifest() *model.Manifest {
	return &model.Manifest{Id: "tms-chat-office", Name: "TMS Office", Version: "1.0.0", Webapp: &model.ManifestWebapp{BundlePath: "/static/plugins/tms-chat-office/main.js"}}
}

// The Web App initializes plugin actions before showing login. The built-in
// bundle contains no account or configuration data; installed plugins stay scoped.
func (s *API) writePublicWebPlugins(w http.ResponseWriter, r *http.Request) {
	manifests := []*model.Manifest{s.desktopProductManifest()}
	if s.chatOfficeEnabled(r) {
		manifests = append(manifests, chatOfficeManifest())
	}
	write(w, http.StatusOK, manifests)
}
