package sieve

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"time"

	"github.com/emersion/go-vcard"
	"github.com/tayga/tms/internal/mailsearch"
	"github.com/tayga/tms/internal/storage"
	"golang.org/x/net/html"
)

func (e *Engine) replyOnVacation(ctx context.Context, user *storage.User, from, to string, data []byte) error {
	vacation, err := e.Store.GetVacation(ctx, user.ID)
	now := time.Now().UTC()
	if err != nil || !vacation.Active(now) {
		return err
	}
	incoming, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	sender, ok := vacationRecipient(incoming.Header, user.Email, from, to)
	if !ok {
		return nil
	}
	// The envelope address is the reply destination. Resolving it also
	// avoids routing a same-server reply through a public SMTP relay.
	recipient, err := e.Store.ResolveRecipient(ctx, sender)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return err
	}
	if recipient != nil && (recipient.ID == user.ID || !recipient.Enabled) {
		return nil
	}
	body := vacation.InternalReply
	if recipient == nil || recipient.TenantID != user.TenantID {
		if vacation.ExternalAudience == storage.VacationNone {
			return nil
		}
		if vacation.ExternalAudience == storage.VacationKnown {
			known, err := e.vacationKnowsSender(ctx, user.ID, sender)
			if err != nil || !known {
				return err
			}
		}
		body = vacation.ExternalReply
	}
	if strings.TrimSpace(body) == "" {
		return nil
	}

	id := storage.NewID()
	domain := strings.SplitN(user.Email, "@", 2)[1]
	messageID := "<vacation-" + id + "@" + domain + ">"
	raw := buildVacationReply(user, sender, vacation.Subject, body, messageID, now, incoming.Header)
	reply := storage.OutboundItem{
		ID: id, EnvelopeTo: sender, MessageID: messageID, Data: raw,
		// A null reverse path prevents bounces and auto-reply loops.
		EnvelopeFrom: "",
	}
	var build func() (*storage.Message, error)
	if recipient != nil {
		if err := storage.EnsureQuota(ctx, e.Store, recipient, int64(len(raw))); err != nil {
			return err
		}
		if _, err := e.Mailstore.EnsureUser(recipient.Email); err != nil {
			return err
		}
		path, err := e.Mailstore.EnsureFolder(recipient.Email, "INBOX")
		if err != nil {
			return err
		}
		mailbox, err := e.Store.EnsureMailbox(ctx, recipient.ID, "INBOX", path)
		if err != nil {
			return err
		}
		build = func() (*storage.Message, error) {
			path, size, err := e.Mailstore.DeliverOnce(recipient.Email, "INBOX", id, raw)
			if err != nil {
				return nil, err
			}
			message := &storage.Message{
				ID: id, MailboxID: mailbox.ID, Size: size, FilePath: path, InternalDate: now, MessageID: messageID,
			}
			mailsearch.ApplyHeaders(message, raw)
			return message, nil
		}
	}
	inserted, err := e.Store.CommitVacationReply(ctx, user.ID, vacation.Revision, reply, build)
	if err != nil || inserted == nil {
		return err
	}
	_ = mailsearch.Index(ctx, e.Store, inserted.ID, raw)
	if notifier, ok := e.Notifier.(DeliveryNotifier); ok {
		notifier.NotifyDelivery(recipient.Email, "INBOX", inserted.Subject, inserted.FromAddr)
	} else if e.Notifier != nil {
		e.Notifier.Notify(recipient.Email, "INBOX")
	}
	return nil
}

func vacationRecipient(headers mail.Header, self, from, to string) (string, bool) {
	from = strings.TrimSpace(from)
	address, err := mail.ParseAddress(from)
	if err != nil || address.Name != "" || !strings.EqualFold(address.Address, from) || strings.ContainsAny(from, "\r\n") || strings.EqualFold(from, self) {
		return "", false
	}
	local, _, ok := strings.Cut(strings.ToLower(from), "@")
	if !ok || local == "postmaster" || local == "mailer-daemon" || strings.HasPrefix(local, "owner-") || strings.HasSuffix(local, "-request") {
		return "", false
	}
	for _, value := range headers["Auto-Submitted"] {
		if kind, _, _ := strings.Cut(value, ";"); !strings.EqualFold(strings.TrimSpace(kind), "no") {
			return "", false
		}
	}
	for _, field := range []string{"List-Id", "List-Help", "List-Subscribe", "List-Unsubscribe", "List-Post", "List-Owner", "List-Archive"} {
		if _, present := headers[field]; present {
			return "", false
		}
	}
	switch strings.ToLower(strings.TrimSpace(headers.Get("Precedence"))) {
	case "bulk", "junk", "list":
		return "", false
	}
	for _, value := range headers["X-Auto-Response-Suppress"] {
		for _, flag := range strings.Split(strings.ToLower(value), ",") {
			switch strings.TrimSpace(flag) {
			case "all", "oof", "autoreply":
				return "", false
			}
		}
	}
	// Only explicitly addressed mail qualifies. This also excludes Bcc and
	// messages reaching a mailbox through an unrelated distribution list.
	for _, field := range []string{"To", "Cc"} {
		addresses, _ := headers.AddressList(field)
		for _, target := range addresses {
			if strings.EqualFold(target.Address, self) || strings.EqualFold(target.Address, to) {
				return from, true
			}
		}
	}
	return "", false
}

func (e *Engine) vacationKnowsSender(ctx context.Context, userID, email string) (bool, error) {
	books, err := e.Store.ListAddressBooks(ctx, userID)
	if err != nil {
		return false, err
	}
	for _, book := range books {
		cards, err := e.Store.ListAddressObjects(ctx, book.ID)
		if err != nil {
			return false, err
		}
		for _, obj := range cards {
			card, err := vcard.NewDecoder(strings.NewReader(obj.Data)).Decode()
			if err != nil {
				continue
			}
			for _, field := range card[vcard.FieldEmail] {
				if strings.EqualFold(field.Value, email) {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

func buildVacationReply(user *storage.User, to, subject, body, messageID string, now time.Time, incoming mail.Header) []byte {
	if subject == "" {
		original, err := new(mime.WordDecoder).DecodeHeader(incoming.Get("Subject"))
		original = strings.Join(strings.Fields(original), " ")
		if err != nil || original == "" {
			subject = "Automatic reply"
		} else {
			subject = "Automatic reply: " + original
		}
	}
	contentType := "text/plain"
	tokens := html.NewTokenizer(strings.NewReader(body))
	for kind := tokens.Next(); kind != html.ErrorToken; kind = tokens.Next() {
		if kind == html.StartTagToken || kind == html.SelfClosingTagToken {
			contentType = "text/html"
			break
		}
	}
	var raw bytes.Buffer
	fmt.Fprintf(&raw, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: %s\r\n",
		(&mail.Address{Name: user.DisplayName, Address: user.Email}).String(),
		(&mail.Address{Address: to}).String(), mime.BEncoding.Encode("UTF-8", subject), now.Format(time.RFC1123Z), messageID)
	parent := strings.TrimSpace(incoming.Get("Message-ID"))
	if strings.HasPrefix(parent, "<") && strings.HasSuffix(parent, ">") && len(parent) <= 250 &&
		!strings.ContainsAny(parent[1:len(parent)-1], "<>\r\n \t") {
		fmt.Fprintf(&raw, "In-Reply-To: %s\r\nReferences: %s\r\n", parent, parent)
	}
	fmt.Fprintf(&raw, "Auto-Submitted: auto-replied\r\nMIME-Version: 1.0\r\nContent-Type: %s; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n", contentType)
	writer := quotedprintable.NewWriter(&raw)
	_, _ = writer.Write([]byte(body))
	_ = writer.Close()
	return raw.Bytes()
}
