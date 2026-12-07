// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync_test

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
)

type mapiTestSubmission struct {
	sender     string
	recipients []string
	raw        []byte
}

func verifyMAPIWriting(t *testing.T, execute func([]byte) []byte, store storage.Driver, ms *mailstore.Store,
	owner *storage.User, logon uint32, inboxID uint64, attempts *atomic.Int32, submitted <-chan mapiTestSubmission) {
	t.Helper()
	const unused = 0xffffffff
	const text = "Текст через поток MAPI"
	const html = "<p>Body</p>"
	const subject = "Сохранённый черновик"
	const updated = "Обновлённый черновик"
	const filename = "Отчёт.bin"
	payload := []byte{0, 0x80, 0xff, 0x2a, 0x00}
	ctx := t.Context()
	call := func(rops []byte, handles ...uint32) ([]byte, []uint32) {
		t.Helper()
		return mapiTestROPs(t, execute(mapiTestExecuteRequest(rops, 0x8008, false, handles...)))
	}
	openFolder := func(id uint64) []byte {
		return append(binary.LittleEndian.AppendUint64([]byte{0x02, 0, 0, 1}, id), 0)
	}
	getDrafts := append(openFolder(inboxID), 0x07, 0, 1, 0, 0, 1, 0, 1, 0)
	getDrafts = binary.LittleEndian.AppendUint32(getDrafts, 0x36d70102)
	getDrafts = append(getDrafts, 0x01, 0, 1)
	reply, _ := call(getDrafts, logon, unused)
	if len(reply) != 8+6+1+2+46 || reply[14] != 0 || binary.LittleEndian.Uint16(reply[15:]) != 46 {
		t.Fatalf("Inbox did not return a Drafts entry ID: %x", reply)
	}
	var fid [8]byte
	fid[0] = 1
	copy(fid[2:], reply[len(reply)-8:len(reply)-2])
	draftsID := binary.LittleEndian.Uint64(fid[:])
	create := binary.LittleEndian.AppendUint64([]byte{0x06, 0, 1, 2, 0xff, 0x0f}, draftsID)
	rops := append(openFolder(draftsID), append(create, 0)...)
	rops = append(rops, mapiTestSetDraftProps(2, subject, html)...)
	// Two explicit SMTP rows. Bcc must be an envelope recipient only.
	rops = append(rops, 0x0e, 0, 2, 0, 0, 2, 0)
	for id, address := range []string{"peer@example.test", "hidden@example.net"} {
		row := append([]byte{0x0b, 0x02}, mapiTestUTF16(address)...)
		row = append(row, 0, 0)
		rops = binary.LittleEndian.AppendUint32(rops, uint32(id))
		rops = binary.LittleEndian.AppendUint16(append(rops, byte(1+id*2)), uint16(len(row)))
		rops = append(rops, row...)
	}
	stream := binary.LittleEndian.AppendUint32([]byte{0x2b, 0, 2, 3}, 0x1000001f)
	rops = append(rops, append(stream, 2)...)
	reply, handles := call(rops, logon, unused, unused, unused)
	if !bytes.Equal(reply, []byte{
		0x02, 1, 0, 0, 0, 0, 0, 0, 0x06, 2, 0, 0, 0, 0, 0, 0x0a, 2, 0, 0, 0, 0, 0, 0,
		0x0e, 2, 0, 0, 0, 0, 0x2b, 3, 0, 0, 0, 0, 0, 0, 0, 0,
	}) || len(handles) != 4 || handles[3] == unused {
		t.Fatalf("draft creation with recipients and a body stream failed: %x", reply)
	}
	body := mapiTestUTF16(text)
	writeStream := func(chunk []byte) []byte {
		return append(binary.LittleEndian.AppendUint16([]byte{0x2d, 0, 3}, uint16(len(chunk))), chunk...)
	}
	// Split the first UTF-16 code unit across separate Execute requests.
	if reply, _ := call(writeStream(body[:1]), handles...); !bytes.Equal(reply, []byte{0x2d, 3, 0, 0, 0, 0, 1, 0}) {
		t.Fatalf("first write: %x", reply)
	}
	commit := append(writeStream(body[1:]), 0x5d, 0, 3, 0x01, 0, 3)
	if reply, handles = call(commit, handles...); len(reply) != 14 || binary.LittleEndian.Uint32(reply[10:]) != 0 || handles[3] != unused {
		t.Fatalf("body commit: %x, handles = %v", reply, handles)
	}
	attachment := append([]byte{0x23, 0, 2, 3}, mapiTestTaggedText(3, 0x3707001f, filename)...)
	attachment = append(attachment, 0x2b, 0, 3, 4)
	attachment = binary.LittleEndian.AppendUint32(attachment, 0x37010102)
	attachment = append(attachment, 2, 0x2d, 0, 4)
	attachment = binary.LittleEndian.AppendUint16(attachment, uint16(len(payload)))
	attachment = append(attachment, payload...)
	attachment = append(attachment, 0x5d, 0, 4, 0x01, 0, 4, 0x25, 0, 2, 3, 2, 0x01, 0, 3)
	if reply, handles = call(attachment, append(handles, unused)...); len(reply) != 48 ||
		binary.LittleEndian.Uint32(reply[44:]) != 0 || handles[3] != unused || handles[4] != unused {
		t.Fatalf("attachment upload and save: %x, handles = %v", reply, handles)
	}
	handles = handles[:4]
	save := []byte{0x0c, 0, 1, 2, 2}
	reply = execute(mapiTestExecuteRequest(append(bytes.Clone(save), 0xf0, 0, 2), 0x8008, false, handles...))
	if len(reply) != 8 || binary.LittleEndian.Uint32(reply) != 0x80040102 {
		t.Fatalf("malformed batch after Save: %x", reply)
	}
	reply = execute(mapiTestExecuteRequest(save, 30, false, handles...))
	if len(reply) != 8 || binary.LittleEndian.Uint32(reply) != 0x47d {
		t.Fatalf("undersized Save response: %x", reply)
	}
	if box, err := store.GetMailbox(ctx, owner.ID, "Drafts"); err == nil {
		messages, err := store.ListMessages(ctx, box.ID)
		if err != nil || len(messages) != 0 {
			t.Fatalf("rejected Save wrote to Drafts: %v, %v", messages, err)
		}
	}
	reply, handles = call(save, handles...)
	if len(reply) != 15 || binary.LittleEndian.Uint32(reply[2:]) != 0 || reply[6] != 2 {
		t.Fatalf("draft Save: %x", reply)
	}
	mid := binary.LittleEndian.Uint64(reply[7:])
	box, err := store.GetMailbox(ctx, owner.ID, "Drafts")
	if err != nil {
		t.Fatal(err)
	}
	drafts, err := store.ListMessages(ctx, box.ID)
	if err != nil || len(drafts) != 1 || !storage.HasFlag(drafts[0].Flags, `\Draft`) || drafts[0].Subject != subject {
		t.Fatalf("stored draft = %v, %v", drafts, err)
	}
	// Two editable handles created from the same saved revision.
	openDraft := func(output byte) []byte {
		rop := binary.LittleEndian.AppendUint64([]byte{0x03, 0, 1, output, 0xff, 0x0f}, draftsID)
		return binary.LittleEndian.AppendUint64(append(rop, 1), mid)
	}
	reopen := append([]byte{0x01, 0, 2}, openDraft(2)...)
	reopen = append(reopen, openDraft(3)...)
	reply, handles = call(reopen, handles...)
	if len(reply) < 12 || len(handles) != 4 || handles[2] == unused || handles[3] == unused || binary.LittleEndian.Uint32(reply[2:]) != 0 {
		t.Fatalf("reopening the draft twice: %x, handles = %v", reply, handles)
	}
	reply, _ = call([]byte{0x0f, 0, 2, 1, 0, 0, 0, 0, 0}, handles...)
	if len(reply) < 18 || binary.LittleEndian.Uint32(reply[2:]) != 0 || reply[6] != 1 ||
		binary.LittleEndian.Uint32(reply[7:]) != 1 || reply[11] != 3 || !bytes.Contains(reply, mapiTestUTF16("hidden@example.net")) {
		t.Fatalf("reopened draft lost the Bcc recipient: %x", reply)
	}
	reply, _ = call(append(mapiTestSetDraftProps(2, updated, ""), save...), handles...)
	if len(reply) != 23 || binary.LittleEndian.Uint32(reply[10:]) != 0 || binary.LittleEndian.Uint64(reply[15:]) != mid {
		t.Fatalf("saving reopened draft: %x", reply)
	}
	stale := append(mapiTestSetDraftProps(3, "Stale", ""), 0x0c, 0, 1, 3, 2)
	reply, _ = call(stale, handles...)
	if len(reply) != 14 || binary.LittleEndian.Uint32(reply[10:]) != 0x80040109 {
		t.Fatalf("stale revision must not overwrite the saved draft: %x", reply)
	}
	submit := []byte{0x32, 0, 2, 0}
	reply = execute(mapiTestExecuteRequest(append(bytes.Clone(submit), 0xf0, 0, 2), 0x8008, false, handles...))
	if len(reply) != 8 || binary.LittleEndian.Uint32(reply) != 0x80040102 || attempts.Load() != 0 {
		t.Fatalf("malformed batch after Submit reached the mail transport: %x", reply)
	}
	reply, _ = call(submit, handles...)
	if len(reply) != 6 || binary.LittleEndian.Uint32(reply[2:]) != 0x80004005 || attempts.Load() != 1 {
		t.Fatalf("temporary SMTP failure was not reported: %x", reply)
	}
	drafts, err = store.ListMessages(ctx, box.ID)
	if err != nil || len(drafts) != 1 || drafts[0].Subject != updated {
		t.Fatalf("failed submission must preserve the draft: %v, %v", drafts, err)
	}
	for range 2 {
		reply, _ = call(submit, handles...)
		if !bytes.Equal(reply, []byte{0x32, 2, 0, 0, 0, 0}) {
			t.Fatalf("successful submission and replay: %x", reply)
		}
	}
	if attempts.Load() != 2 {
		t.Fatalf("expected one successful submission and one retryable failure, got %d attempts", attempts.Load())
	}
	select {
	case item := <-submitted:
		msg, err := mail.ReadMessage(bytes.NewReader(item.raw))
		if err != nil {
			t.Fatal(err)
		}
		subject, subjectErr := (&mime.WordDecoder{}).DecodeHeader(msg.Header.Get("Subject"))
		from, fromErr := msg.Header.AddressList("From")
		media, params, mimeErr := mime.ParseMediaType(msg.Header.Get("Content-Type"))
		if subjectErr != nil || fromErr != nil || mimeErr != nil || len(from) != 1 ||
			item.sender != owner.Email || from[0].Address != owner.Email || subject != updated ||
			msg.Header.Get("Bcc") != "" || !slices.Equal(item.recipients, []string{"peer@example.test", "hidden@example.net"}) ||
			media != "multipart/mixed" {
			t.Fatalf("wrong submission envelope or MIME: %v / %v", item.recipients, msg.Header)
		}
		reader := multipart.NewReader(msg.Body, params["boundary"])
		body, err := reader.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		bodyType, bodyParams, err := mime.ParseMediaType(body.Header.Get("Content-Type"))
		if err != nil || bodyType != "multipart/alternative" {
			t.Fatalf("multipart body missing inside message: %v, %v", body.Header, err)
		}
		alternatives := multipart.NewReader(body, bodyParams["boundary"])
		for _, expected := range []string{text, html} {
			part, err := alternatives.NextPart()
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(part)
			if err != nil || string(data) != expected {
				t.Fatalf("incorrect body part: %q, %v", data, err)
			}
		}
		file, err := reader.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, file))
		if err != nil || !bytes.Equal(data, payload) || file.FileName() != filename {
			t.Fatalf("outgoing attachment changed: %q %x, %v", file.FileName(), data, err)
		}
	default:
		t.Fatal("expected a message accepted by the submission callback")
	}
	drafts, err = store.ListMessages(ctx, box.ID)
	if err != nil || len(drafts) != 0 {
		t.Fatalf("accepted draft still visible: %v, %v", drafts, err)
	}
	sent, err := store.GetMailbox(ctx, owner.ID, "Sent")
	if err != nil {
		t.Fatal(err)
	}
	items, err := store.ListMessages(ctx, sent.ID)
	if err != nil || len(items) != 1 || items[0].Subject != updated {
		t.Fatalf("expected one Sent copy: %v, %v", items, err)
	}
	sentRaw, err := ms.Read(items[0].FilePath)
	if err != nil || bytes.Contains(sentRaw, []byte("hidden@example.net")) || !bytes.Contains(sentRaw, []byte(html)) {
		t.Fatalf("invalid Sent MIME: %q, %v", sentRaw, err)
	}
}

func mapiTestSetDraftProps(index byte, subject, html string) []byte {
	values := binary.LittleEndian.AppendUint32([]byte{1, 0}, 0x0037001f)
	values = append(values, mapiTestUTF16(subject)...)
	if html != "" {
		values[0] = 2
		values = binary.LittleEndian.AppendUint32(values, 0x10130102)
		values = binary.LittleEndian.AppendUint16(values, uint16(len(html)))
		values = append(values, html...)
	}
	rop := binary.LittleEndian.AppendUint16([]byte{0x0a, 0, index}, uint16(len(values)))
	return append(rop, values...)
}
