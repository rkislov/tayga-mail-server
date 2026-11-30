package chat

import (
	"context"
	"database/sql"
	"errors"

	"github.com/tayga/tms/internal/storage"
)

func (s *Service) AttachmentSource(ctx context.Context, id string) (string, string, error) {
	var owner, object string
	err := s.db.QueryRowContext(ctx, s.q("SELECT owner_id,object_id FROM chat_file_sources WHERE file_id=?"), id).Scan(&owner, &object)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return owner, object, err
}

type fileReference struct {
	owner, object, name, contentType string
	size                             int64
}

// SendFileReference adds a standard attachment without copying its shared-space bytes.
func (s *Service) SendFileReference(ctx context.Context, u *storage.User, channel, owner, object, name, contentType string, size int64, pendingID string) (Post, error) {
	ref := &fileReference{owner: owner, object: object, name: name, contentType: contentType, size: size}
	return s.send(ctx, u, channel, "", "", pendingID, nil, "", nil, ref)
}

func (s *Service) insertFileReference(ctx context.Context, tx *sql.Tx, post Post, ref *fileReference) (Attachment, error) {
	file := Attachment{ID: newID(), ChannelID: post.ChannelID, UserID: post.UserID, PostID: post.ID, CreatedAt: post.CreatedAt, Name: ref.name, MIMEType: ref.contentType, Size: ref.size}
	// The bytes and quota remain in the space. The attachment snapshot in the post
	// contains the size shown at send time, and downloads resolve the live size.
	_, err := tx.ExecContext(ctx, s.q(`INSERT INTO chat_files(id,channel_id,user_id,post_id,created_at,name,mime_type,size_bytes,width,height,content,on_disk)
  VALUES(?,?,?,?,?,?,?,0,0,0,?,0)`), file.ID, file.ChannelID, file.UserID, file.PostID, file.CreatedAt, file.Name, file.MIMEType, []byte{})
	if err != nil {
		return Attachment{}, err
	}
	_, err = tx.ExecContext(ctx, s.q("INSERT INTO chat_file_sources(file_id,owner_id,object_id) VALUES(?,?,?)"), file.ID, ref.owner, ref.object)
	return file, err
}

func (s *Service) matchesFileReference(ctx context.Context, tx *sql.Tx, post Post, ref *fileReference) bool {
	if len(post.Attachments) != 1 {
		return false
	}
	var owner, object string
	err := tx.QueryRowContext(ctx, s.q("SELECT owner_id,object_id FROM chat_file_sources WHERE file_id=?"), post.Attachments[0].ID).Scan(&owner, &object)
	return err == nil && owner == ref.owner && object == ref.object
}
