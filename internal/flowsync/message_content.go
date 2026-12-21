// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"fmt"
	"github.com/emersion/go-message"
	_ "github.com/emersion/go-message/charset"
	msgmail "github.com/emersion/go-message/mail"
	"github.com/tayga/tms/internal/mailsearch"
	"io"
	"strings"
	"time"
)

type messageContent struct {
	ThreadIndex, ThreadTopic                           string
	MessageID, References, InReplyTo                   string
	Subject, From, Sender, To, Cc, ReplyTo, Text, HTML string
	SentDate                                           time.Time
	Attachments                                        []messageAttachment
	MIME                                               []byte
	SMIME                                              bool
}
type messageAttachment struct {
	EWSItemXML                      string
	EWSItemType                     string
	Name, ContentType, ContentID    string
	CalendarMethod, CalendarCharset string
	ContentLocation                 string
	Inline                          bool
	Data                            []byte
}

// NativeBodyType describes the stored body, not a requested plain-text preview.
// Mail clients use it to decide whether opening the item should fetch HTML.
func (c messageContent) nativeBodyType() string {
	if c.HTML != "" {
		return "2"
	}
	return "1"
}

func parseMessageContent(raw []byte) (messageContent, error) {
	return readMessageContent(bytes.NewReader(raw), raw, false)
}

// Metadata discovery must not allocate/decode every attachment or reject a
// readable message merely because a MIME part exceeds the body-preview limit.
func parseMessageMetadata(source io.Reader) (messageContent, error) {
	return readMessageContent(source, nil, true)
}

func readMessageContent(source io.Reader, raw []byte, metadataOnly bool) (messageContent, error) {
	var out messageContent
	r, err := msgmail.CreateReader(source)
	if err != nil && !message.IsUnknownCharset(err) {
		return out, err
	}
	defer r.Close()
	out.MIME = raw
	out.ThreadIndex = r.Header.Get("Thread-Index")
	out.ThreadTopic = mailsearch.DecodeHeader(r.Header.Get("Thread-Topic"))
	out.MessageID = r.Header.Get("Message-ID")
	out.References = r.Header.Get("References")
	out.InReplyTo = r.Header.Get("In-Reply-To")
	out.SentDate, _ = r.Header.Date()
	media, params, _ := r.Header.ContentType()
	out.SMIME = media == "application/pkcs7-mime" || media == "application/x-pkcs7-mime" || (media == "multipart/signed" && strings.Contains(params["protocol"], "pkcs7-signature"))
	out.Subject = mailsearch.DecodeHeader(r.Header.Get("Subject"))
	out.From = mailsearch.DecodeHeader(r.Header.Get("From"))
	out.Sender = mailsearch.DecodeHeader(r.Header.Get("Sender"))
	out.To = mailsearch.DecodeHeader(r.Header.Get("To"))
	out.Cc = mailsearch.DecodeHeader(r.Header.Get("Cc"))
	out.ReplyTo = mailsearch.DecodeHeader(r.Header.Get("Reply-To"))
	total := 0
	for count := 0; count <= 256; count++ {
		p, err := r.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil && !message.IsUnknownCharset(err) {
			return out, err
		}
		if count == 256 {
			return out, fmt.Errorf("too many MIME parts")
		}
		var data []byte
		if !metadataOnly {
			data, err = io.ReadAll(io.LimitReader(p.Body, (32<<20)+1))
			if err != nil {
				return out, err
			}
			if len(data) > 32<<20 {
				return out, fmt.Errorf("MIME part too large")
			}
			total += len(data)
			if total > 64<<20 {
				return out, fmt.Errorf("decoded message too large")
			}
		}
		switch h := p.Header.(type) {
		case *msgmail.InlineHeader:
			media, params, _ := h.ContentType()
			_, disposition, _ := h.ContentDisposition()
			name := disposition["filename"]
			if name == "" {
				name = params["name"]
			}
			plainCalendar := media == "text/plain" && strings.HasSuffix(strings.ToLower(name), ".ics")
			if media == "text/plain" && !plainCalendar && out.Text == "" {
				out.Text = string(data)
			}
			if media == "text/html" && out.HTML == "" {
				out.HTML = string(data)
			}
			if plainCalendar || media != "text/plain" && media != "text/html" {
				out.Attachments = append(out.Attachments, messageAttachment{Name: name, ContentType: media, CalendarMethod: strings.ToUpper(params["method"]), CalendarCharset: params["charset"], ContentID: strings.Trim(h.Get("Content-ID"), " <>"), ContentLocation: h.Get("Content-Location"), Inline: true, Data: data})
			}
		case *msgmail.AttachmentHeader:
			name, _ := h.Filename()
			media, params, _ := h.ContentType()
			out.Attachments = append(out.Attachments, messageAttachment{Name: name, ContentType: media, CalendarMethod: strings.ToUpper(params["method"]), CalendarCharset: params["charset"], ContentID: strings.Trim(h.Get("Content-ID"), " <>"), ContentLocation: h.Get("Content-Location"), Data: data})
		}
		// Metadata only needs to know whether any attachment exists. Do not
		// drain its payload or subsequent parts once the answer is known.
		// A non-multipart message has only the part already inspected.
		if metadataOnly && (len(out.Attachments) > 0 || !strings.HasPrefix(media, "multipart/")) {
			return out, nil
		}

	}
	// Some senders label CID parts as attachments even though HTML embeds them.
	for i := range out.Attachments {
		a := &out.Attachments[i]
		if (a.ContentID != "" && strings.Contains(out.HTML, "cid:"+a.ContentID)) || (a.ContentLocation != "" && strings.Contains(out.HTML, a.ContentLocation)) {
			a.Inline = true
		}
	}
	return out, nil
}
