package storage

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
)

type SIPDirectoryEntry struct {
	Name         string `json:"name"`
	Email        string `json:"email"`
	Extension    string `json:"extension"`
	UserID       string `json:"-"`
	CredentialID string `json:"-"`
	DomainID     string `json:"-"`
}

func (s *Store) ListSIPExtensions(ctx context.Context, tenantID string) ([]SIPDirectoryEntry, error) {
	r, err := s.db.QueryContext(ctx, s.rebind(`SELECT u.display_name,u.email,e.extension,u.id,e.credential_id,u.domain_id FROM sip_extensions e
		JOIN users u ON e.user_id=u.id AND e.tenant_id=u.tenant_id WHERE e.tenant_id=? AND u.enabled AND u.auth_source<>'resource'
		ORDER BY e.extension,u.email`), tenantID)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	rows := []SIPDirectoryEntry{}
	for r.Next() {
		var e SIPDirectoryEntry
		if err := r.Scan(&e.Name, &e.Email, &e.Extension, &e.UserID, &e.CredentialID, &e.DomainID); err != nil {
			return nil, err
		}
		rows = append(rows, e)
	}
	return rows, r.Err()
}

type SIPMedia struct {
	ID        string `json:"id"`
	TenantID  string `json:"-"`
	UserID    string `json:"-"`
	Kind      string `json:"kind"`
	Caller    string `json:"caller"`
	Recipient string `json:"recipient"`
	CreatedAt int64  `json:"created_at"`
	Seconds   int    `json:"seconds"`
}

func (s *Store) SaveSIPMedia(ctx context.Context, m SIPMedia, audio []byte) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO sip_media(id,tenant_id,user_id,kind,caller,recipient,created_at,seconds,audio)
		VALUES(?,?,NULLIF(?,''),?,?,?,?,?,?)`), m.ID, m.TenantID, m.UserID, m.Kind, m.Caller, m.Recipient, m.CreatedAt, m.Seconds, audio)
	return err
}

func (s *Store) ListSIPMedia(ctx context.Context, tenantID, userID, kind string) ([]SIPMedia, error) {
	r, err := s.db.QueryContext(ctx, s.rebind(`SELECT id,kind,caller,recipient,created_at,seconds FROM sip_media
		WHERE tenant_id=? AND kind=? AND (COALESCE(user_id,'')=?) ORDER BY created_at DESC,id DESC LIMIT 100`), tenantID, kind, userID)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	rows := []SIPMedia{}
	for r.Next() {
		var m SIPMedia
		if err := r.Scan(&m.ID, &m.Kind, &m.Caller, &m.Recipient, &m.CreatedAt, &m.Seconds); err != nil {
			return nil, err
		}
		rows = append(rows, m)
	}
	return rows, r.Err()
}

func (s *Store) ReadSIPMedia(ctx context.Context, tenantID, userID, kind, id string) ([]byte, error) {
	r, err := s.OpenSIPMedia(ctx, tenantID, userID, kind, id)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

// OpenSIPMedia keeps legacy WAV blobs readable and streams new recordings.
// Access is checked on the parent before looking up any PCM data.
func (s *Store) OpenSIPMedia(ctx context.Context, tenantID, userID, kind, id string) (io.ReadSeeker, error) {
	var audio []byte
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT audio FROM sip_media WHERE tenant_id=? AND kind=? AND COALESCE(user_id,'')=? AND id=?`), tenantID, kind, userID, id).Scan(&audio)
	if err != nil {
		return nil, mapErr(err)
	}
	if kind != "recording" || len(audio) != 44 {
		return bytes.NewReader(audio), nil
	}
	size := int64(binary.LittleEndian.Uint32(audio[40:]))
	r := &recordingReader{ctx: ctx, s: s, id: id, tenant: tenantID, header: audio, part: -1}
	return io.NewSectionReader(r, 0, size+44), nil
}

// A fixed block size permits seeking even during a long conversation.
const RecordingBlock = 320000

func (s *Store) AppendSIPRecording(ctx context.Context, m SIPMedia, part int, header, pcm []byte) error {
	if part < 0 || len(header) != 44 || len(pcm) == 0 || len(pcm) > RecordingBlock || int64(binary.LittleEndian.Uint32(header[40:])) != int64(part)*RecordingBlock+int64(len(pcm)) {
		return errors.New("invalid SIP recording block")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if part == 0 {
		_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO sip_media(id,tenant_id,kind,caller,recipient,created_at,seconds,audio) VALUES(?,?,'recording',?,?,?,?,?)`), m.ID, m.TenantID, m.Caller, m.Recipient, m.CreatedAt, m.Seconds, header)
		if err != nil {
			return err
		}
	} else {
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE sip_media SET audio=?,seconds=? WHERE tenant_id=? AND id=? AND kind='recording' AND EXISTS (SELECT 1 FROM sip_recording_chunks WHERE media_id=? AND part=? AND length(pcm)=?)`), header, m.Seconds, m.TenantID, m.ID, m.ID, part-1, RecordingBlock)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return ErrNotFound
		}
	}
	if _, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO sip_recording_chunks(media_id,part,pcm) VALUES(?,?,?)`), m.ID, part, pcm); err != nil {
		return err
	}
	return tx.Commit()
}

type recordingReader struct {
	ctx           context.Context
	s             *Store
	id, tenant    string
	header, block []byte
	part          int64
}

func (r *recordingReader) ReadAt(buf []byte, off int64) (int, error) {
	n := 0
	if off < 0 {
		return 0, errors.New("negative WAV offset")
	}
	if off < 44 {
		n = copy(buf, r.header[off:])
		off += int64(n)
	}
	off -= 44
	for n < len(buf) {
		part := off / RecordingBlock
		if r.part != part {
			var b []byte
			err := r.s.db.QueryRowContext(r.ctx, r.s.rebind(`SELECT c.pcm FROM sip_recording_chunks c JOIN sip_media m ON m.id=c.media_id WHERE c.media_id=? AND c.part=? AND m.tenant_id=? AND m.kind='recording'`), r.id, part, r.tenant).Scan(&b)
			if err != nil {
				return n, err
			}
			r.block, r.part = b, part
		}
		pos := off % RecordingBlock
		if pos >= int64(len(r.block)) {
			return n, io.ErrUnexpectedEOF
		}
		k := copy(buf[n:], r.block[pos:])
		n += k
		off += int64(k)
	}
	return n, nil
}
