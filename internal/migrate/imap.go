package migrate

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/client"
	imapwire "github.com/tayga/tms/internal/imaplimit"
	"github.com/tayga/tms/internal/mailsearch"
	"github.com/tayga/tms/internal/storage"
)

type imapOptions struct {
	SkipTLSVerify bool     `json:"skip_tls_verify"`
	Folders       []string `json:"folders"` // empty = all
}

// A folder FETCH may stream for much longer than a command timeout. Bound
// network inactivity while allowing continuous imports of large mailboxes.
type importIdleConn struct{ net.Conn }

func (c importIdleConn) Read(p []byte) (int, error) {
	c.Conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	return c.Conn.Read(p)
}
func (c importIdleConn) Write(p []byte) (int, error) {
	c.Conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
	return c.Conn.Write(p)
}

func (s *Service) runIMAP(ctx context.Context, job *Job) error {
	if err := s.checkImportLease(ctx, job); err != nil {
		return err
	}
	if job.LeaseToken != "" {
	}
	password, err := decryptPassword(s.key, job.PasswordCiphertext)
	if err != nil {
		return err
	}
	user, err := s.store.GetUserByID(ctx, job.UserID)
	if err != nil {
		return err
	}
	if _, err := s.ms.EnsureUser(user.Email); err != nil {
		return err
	}
	if !user.Enabled {
		return errors.New("local account unavailable")
	}

	var opts imapOptions
	_ = json.Unmarshal([]byte(job.Options), &opts)
	addr := net.JoinHostPort(job.Host, fmt.Sprint(job.Port))
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer conn.Close()
	original := conn
	stopConnection := context.AfterFunc(ctx, func() { original.Close() })
	defer stopConnection()
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	if job.TLS {
		secure := tls.Client(conn, &tls.Config{ServerName: job.Host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: opts.SkipTLSVerify})
		if err = secure.HandshakeContext(ctx); err != nil {
			return fmt.Errorf("TLS: %w", err)
		}
		conn = secure
	}
	c, err := client.New(imapwire.Limit(importIdleConn{conn}, 64<<20))
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	c.Timeout = 30 * time.Second
	defer func() { _ = c.Logout() }()

	if err := c.Login(job.Username, password); err != nil {
		return fmt.Errorf("login: %w", err)
	}

	mailboxes := make(chan *imap.MailboxInfo, 32)
	done := make(chan error, 1)
	go func() {
		done <- c.List("", "*", mailboxes)
	}()
	var boxes []string
	for m := range mailboxes {
		if m == nil || m.Name == "" {
			continue
		}
		boxes = append(boxes, m.Name)
	}
	if err := <-done; err != nil {
		return fmt.Errorf("list: %w", err)
	}
	if len(opts.Folders) > 0 {
		want := map[string]bool{}
		for _, f := range opts.Folders {
			want[strings.ToLower(f)] = true
		}
		var filtered []string
		for _, b := range boxes {
			if want[strings.ToLower(b)] {
				filtered = append(filtered, b)
			}
		}
		boxes = filtered
	}

	copied, skipped, errs := job.Copied, job.Skipped, job.Errors
	for _, box := range boxes {
		if err := s.checkImportLease(ctx, job); err != nil {
			return err
		}
		if ctx.Err() != nil || s.isCancelled(ctx, job.ID) {
			job.Copied, job.Skipped, job.Errors = copied, skipped, errs
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return context.Canceled
		}
		localName := mapIMAPFolder(box)
		if job.LeaseToken != "" {
			localName = strings.ReplaceAll(localName, "/", ".")
		}
		root, err := s.ms.EnsureFolder(user.Email, localName)
		if err != nil {
			errs++
			_ = s.bumpProgress(ctx, job, copied, skipped, errs, err.Error(), `{"folder":`+jsonString(box)+`}`)
			continue
		}
		mb, err := s.store.EnsureMailbox(ctx, user.ID, localName, root)
		if err != nil {
			errs++
			continue
		}
		// Archive sizes in the index are compressed on disk; deduplication uses
		// the uncompressed RFC822 size, as supplied by the source IMAP server.
		archiveSizes := map[string]map[int64]bool{}
		if true {
			existing, e := s.store.ListMessages(ctx, mb.ID)
			if e != nil {
				return fmt.Errorf("archive index: %w", e)
			}
			for _, m := range existing {
				raw, e := s.ms.Read(m.FilePath)
				if e != nil {
					return fmt.Errorf("archive read: %w", e)
				}
				messageID := m.MessageID
				if messageID == "" {
					messageID = mailsearch.ParseDocument(raw).MessageID
				}
				if messageID == "" {
					messageID = fmt.Sprintf("<tayga-import-%x@local>", sha256.Sum256(raw))
				}
				if archiveSizes[messageID] == nil {
					archiveSizes[messageID] = map[int64]bool{}
				}
				archiveSizes[messageID][int64(len(raw))] = true
			}
		}
		if _, err := c.Select(box, true); err != nil {
			errs++
			_ = s.bumpProgress(ctx, job, copied, skipped, errs, err.Error(), `{"folder":`+jsonString(box)+`}`)
			continue
		}
		if c.Mailbox() == nil || c.Mailbox().Messages == 0 {
			continue
		}
		validity := c.Mailbox().UidValidity
		if job.LeaseToken != "" && validity == 0 {
			return errors.New("source IMAP omitted UIDVALIDITY")
		}
		seqset := new(imap.SeqSet)
		seqset.AddRange(1, c.Mailbox().Messages)
		section := &imap.BodySectionName{}
		items := []imap.FetchItem{section.FetchItem(), imap.FetchFlags, imap.FetchInternalDate, imap.FetchUid, imap.FetchRFC822Size}
		messages := make(chan *imap.Message, 16)
		fetchDone := make(chan error, 1)
		c.Timeout = 0 // inactivity is bounded by importIdleConn instead
		go func() {
			fetchDone <- c.Fetch(seqset, items, messages)
		}()
		completed := false
		defer func() {
			if !completed {
				c.Terminate()
				for range messages {
				}
				<-fetchDone
			}
		}()
		for msg := range messages {
			if err := s.checkImportLease(ctx, job); err != nil {
				return err
			}
			if ctx.Err() != nil || s.isCancelled(ctx, job.ID) {
				job.Copied, job.Skipped, job.Errors = copied, skipped, errs
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return context.Canceled
			}
			if msg == nil {
				continue
			}
			r := msg.GetBody(section)
			if r == nil {
				errs++
				continue
			}
			raw, err := io.ReadAll(io.LimitReader(r, 64<<20+1))
			if err != nil {
				errs++
				continue
			}
			if len(raw) > 64<<20 {
				return errors.New("source message exceeds 64 MiB import limit")
			}
			key := ""
			if job.LeaseToken != "" {
				if msg.Uid == 0 {
					return errors.New("source IMAP omitted message UID")
				}
				key = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%d", box, validity, msg.Uid))))
				seen, e := s.store.(*storage.Store).HasIMAPImportReceipt(ctx, job.ID, key)
				if e != nil {
					return e
				}
				if seen {
					continue
				}
			}
			tmp := &storage.Message{}
			mailsearch.ApplyHeaders(tmp, raw)
			if tmp.MessageID == "" {
				tmp.MessageID = fmt.Sprintf("<tayga-import-%x@local>", sha256.Sum256(raw))
			}
			exists, err := s.store.MessageExistsByMessageID(ctx, mb.ID, tmp.MessageID, int64(len(raw)))
			if err != nil {
				return fmt.Errorf("duplicate lookup: %w", err)
			}
			if exists || archiveSizes[tmp.MessageID][int64(len(raw))] {
				if job.LeaseToken != "" {
					if err = s.store.(*storage.Store).CommitIMAPImport(ctx, nil, job.ID, job.LeaseToken, key); err != nil {
						if errors.Is(err, storage.ErrImportReceipt) {
							continue
						}
						return err
					}
				}
				skipped++
				continue
			}
			if qerr := storage.EnsureQuota(ctx, s.store, user, int64(len(raw))); qerr != nil {
				errs++
				_ = s.bumpProgress(ctx, job, copied, skipped, errs, qerr.Error(), `{"folder":`+jsonString(box)+`}`)
				continue
			}
			if err = s.checkImportLease(ctx, job); err != nil {
				return err
			}
			rel, size, err := s.ms.Deliver(user.Email, localName, raw)
			if err != nil {
				errs++
				continue
			}
			flags := imapFlagsToStorage(msg.Flags)
			date := msg.InternalDate
			if date.IsZero() {
				date = time.Now().UTC()
			}
			ins := &storage.Message{
				MailboxID:    mb.ID,
				Size:         size,
				Flags:        flags,
				InternalDate: date,
				FilePath:     rel,
				MessageID:    tmp.MessageID,
				Subject:      tmp.Subject,
				FromAddr:     tmp.FromAddr,
				ToAddr:       tmp.ToAddr,
				DateHdr:      tmp.DateHdr,
				Archived:     strings.EqualFold(localName, "Archive"),
			}
			var inserted *storage.Message
			if job.LeaseToken != "" {
				err = s.store.(*storage.Store).CommitIMAPImport(ctx, ins, job.ID, job.LeaseToken, key)
				inserted = ins
			} else {
				inserted, err = s.store.InsertMessage(ctx, ins)
			}
			if err != nil {
				errs++
				_ = s.ms.Delete(rel)
				if job.LeaseToken != "" {
					if errors.Is(err, storage.ErrImportReceipt) {
						continue
					}
					return err
				}
				job.LastError = "index imported message: " + err.Error()
				_ = s.bumpProgress(ctx, job, copied, skipped, errs, job.LastError, `{"folder":`+jsonString(box)+`}`)
				continue
			}
			if strings.EqualFold(localName, "Archive") && tmp.MessageID != "" {
				if archiveSizes[tmp.MessageID] == nil {
					archiveSizes[tmp.MessageID] = map[int64]bool{}
				}
				archiveSizes[tmp.MessageID][int64(len(raw))] = true
			}
			_ = mailsearch.Index(ctx, s.store, inserted.ID, raw)
			copied++
			if (copied+skipped+errs)%25 == 0 {
				_ = s.bumpProgress(ctx, job, copied, skipped, errs, "", `{"folder":`+jsonString(box)+`}`)
			}
		}
		if err := <-fetchDone; err != nil {
			errs++
			_ = s.bumpProgress(ctx, job, copied, skipped, errs, err.Error(), `{"folder":`+jsonString(box)+`}`)
		}
		c.Timeout = 30 * time.Second
		completed = true
		_ = s.bumpProgress(ctx, job, copied, skipped, errs, "", `{"folder":`+jsonString(box)+`}`)
	}
	job.Copied, job.Skipped, job.Errors = copied, skipped, errs
	_ = s.bumpProgress(ctx, job, copied, skipped, errs, "", "{}")
	return nil
}

func mapIMAPFolder(name string) string {
	n := strings.Trim(name, "/")
	lower := strings.ToLower(n)
	switch lower {
	case "inbox", "inbox.":
		return "INBOX"
	case "sent", "sent items", "sent messages", "[gmail]/sent mail":
		return "Sent"
	case "drafts", "[gmail]/drafts":
		return "Drafts"
	case "trash", "deleted items", "[gmail]/trash":
		return "Trash"
	case "junk", "spam", "junk e-mail", "[gmail]/spam":
		return "Junk"
	case "archive", "[gmail]/all mail":
		return "Archive"
	}
	// flatten hierarchy separators commonly used by IMAP
	n = strings.ReplaceAll(n, ".", "/")
	n = strings.TrimPrefix(n, "INBOX/")
	if n == "" {
		return "INBOX"
	}
	return n
}

func imapFlagsToStorage(flags []string) string {
	var out []string
	for _, f := range flags {
		switch strings.ToLower(f) {
		case `\seen`:
			out = append(out, `\Seen`)
		case `\flagged`:
			out = append(out, `\Flagged`)
		case `\answered`:
			out = append(out, `\Answered`)
		case `\deleted`:
			out = append(out, `\Deleted`)
		case `\draft`:
			out = append(out, `\Draft`)
		}
	}
	return storage.NormalizeFlags(out)
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
