// SPDX-License-Identifier: Apache-2.0
package flowsync_test

import (
	"bytes"
	"encoding/binary"
	"net/mail"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/sieve"
	"github.com/tayga/tms/internal/storage"
)

const mapiTestUnused = 0xffffffff

type mapiTestPIM struct {
	calendar, sharedMail, peer string
}

func seedMAPIPIM(t *testing.T, st storage.Driver, mail *mailstore.Store, owner, peer, other *storage.User) mapiTestPIM {
	t.Helper()
	ctx := t.Context()
	calendar := func(user *storage.User, name string) *storage.Calendar {
		t.Helper()
		cal, err := st.EnsureCalendar(ctx, user.ID, "default", name)
		if err != nil {
			t.Fatal(err)
		}
		return cal
	}
	add := func(cal *storage.Calendar, uid, subject, privacy string) {
		t.Helper()
		data := strings.Join([]string{"BEGIN:VCALENDAR", "VERSION:2.0", "BEGIN:VEVENT", "UID:" + uid, "SUMMARY:" + subject,
			"LOCATION:Конференц-зал", "DTSTART:20261209T100000Z", "DTEND:20261209T110000Z",
			"CLASS:" + privacy, "END:VEVENT", "END:VCALENDAR", ""}, "\r\n")
		if _, err := st.UpsertCalendarObject(ctx, &storage.CalendarObject{
			CalendarID: cal.ID, UID: uid, HrefName: uid + ".ics", Data: data, Component: "VEVENT",
		}); err != nil {
			t.Fatal(err)
		}
	}
	add(calendar(owner, "Календарь"), "own-event", "Планёрка", "PUBLIC")
	shared := calendar(peer, "Календарь коллеги")
	add(shared, "public-event", "Общая встреча", "PUBLIC")
	add(shared, "private-event", "Личная встреча", "PRIVATE")
	if err := st.UpsertMailboxDelegate(ctx, &storage.MailboxDelegate{OwnerID: peer.ID, DelegateID: owner.ID, CanReadCalendar: true, CanManageCalendar: true}); err != nil {
		t.Fatal(err)
	}
	foreign := calendar(other, "Чужой календарь")
	add(foreign, "foreign-event", "Из другой организации", "PUBLIC")
	if err := st.SetCalendarACL(ctx, foreign.ID, owner.ID, "read"); err != nil {
		t.Fatal(err)
	}
	book, err := st.EnsureAddressBook(ctx, owner.ID, "default", "Contacts")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertAddressObject(ctx, &storage.AddressObject{AddressBookID: book.ID, UID: "contact", HrefName: "contact.vcf",
		Data: "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:contact\r\nFN:Анна Северова\r\nN:Северова;Анна;;;\r\nEMAIL:anna@example.net\r\nEND:VCARD\r\n"}); err != nil {
		t.Fatal(err)
	}
	notes, err := st.EnsureNoteFolder(ctx, owner.ID, "notes", "Notes")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateNoteItem(ctx, &storage.NoteItem{
		UserID: owner.ID, FolderID: notes.ID, Title: "Список дел", BodyText: "Проверить отчёт", BodyHTML: "<p>Проверить отчёт</p>", Color: "green",
	}); err != nil {
		t.Fatal(err)
	}
	sharedMail, err := st.EnsureMailbox(ctx, peer.ID, "Проекты отдела", mail.UserRoot(peer.Email))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMailboxACL(ctx, sharedMail.ID, owner.ID, "lr"); err != nil {
		t.Fatal(err)
	}
	path, size, err := mail.Deliver(peer.Email, sharedMail.Name, []byte("Subject: Shared project\r\n\r\nShared message body"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertMessage(ctx, &storage.Message{MailboxID: sharedMail.ID, FilePath: path, Size: size, Subject: "Shared project"}); err != nil {
		t.Fatal(err)
	}
	return mapiTestPIM{calendar: shared.ID, sharedMail: sharedMail.ID, peer: peer.ID}
}

func mapiTestOpenFolder(id uint64, from, out byte) []byte {
	return append(binary.LittleEndian.AppendUint64([]byte{0x02, 0, from, out}, id), 0)
}

func mapiTestTags(op, handle byte, tags ...uint32) []byte {
	out := []byte{op, 0, handle, 0}
	if op == 0x07 {
		out = append(out, 0, 1, 0)
	}
	out = binary.LittleEndian.AppendUint16(out, uint16(len(tags)))
	for _, tag := range tags {
		out = binary.LittleEndian.AppendUint32(out, tag)
	}
	return out
}

func verifyMAPIPIM(t *testing.T, execute func([]byte) []byte, st storage.Driver, owner *storage.User,
	logon uint32, root, inbox uint64, data mapiTestPIM) {
	t.Helper()
	call := func(rops []byte, handles ...uint32) ([]byte, []uint32) {
		t.Helper()
		return mapiTestROPs(t, execute(mapiTestExecuteRequest(rops, 0x8008, false, handles...)))
	}
	props := append(mapiTestOpenFolder(inbox, 0, 1), mapiTestTags(0x07, 1, 0x36d00102, 0x36d10102, 0x36d30102, 0x36d40102)...)
	props = append(props, 0x01, 0, 1)
	reply, _ := call(props, logon, mapiTestUnused)
	if len(reply) != 8+6+1+4*48 || reply[14] != 0 {
		t.Fatalf("special folder properties: %x", reply)
	}
	taskFID := mapiTestFolderFID(reply[15+3*48:])
	task := &storage.Task{Title: "Проверка папки задач", Body: "Задача Tayga", Status: storage.TaskWaitingOnOthers, PercentComplete: 25}
	if err := st.SaveTask(t.Context(), owner.ID, task); err != nil {
		t.Fatal(err)
	}
	taskRows := append(mapiTestOpenFolder(taskFID, 0, 1), 0x05, 0, 1, 2, 0)
	taskRows = append(taskRows, mapiTestTags(0x12, 2, 0x0037001f, 0x674a0014)...)
	taskRows = append(taskRows, 0x15, 0, 2, 0, 1, 1, 0)
	items, taskHandles := call(taskRows, logon, mapiTestUnused, mapiTestUnused)
	if !bytes.Contains(items, mapiTestUTF16(task.Title)) || len(items) < 43 {
		t.Fatalf("Tasks EntryID did not open the stored Tasks collection: %x", items)
	}
	taskMID := binary.LittleEndian.Uint64(items[len(items)-8:])
	openTask := binary.LittleEndian.AppendUint64([]byte{0x03, 0, 1, 3, 0xff, 0x0f}, taskFID)
	openTask = binary.LittleEndian.AppendUint64(append(openTask, 0), taskMID)
	openTask = append(openTask, mapiTestTags(0x07, 3, 0x001a001f, 0x1000001f, 0x81010003, 0x81020005)...)
	values, _ := call(openTask, append(taskHandles, mapiTestUnused)...)
	if !bytes.Contains(values, mapiTestUTF16("IPM.Task")) || !bytes.Contains(values, mapiTestUTF16(task.Body)) ||
		!bytes.HasSuffix(values, []byte{3, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xd0, 0x3f}) {
		t.Fatalf("Tasks properties not returned: %x", values)
	}
	for i, check := range []struct {
		subject, value, class string
		tag                   uint32
	}{
		{"Планёрка", "Конференц-зал", "IPM.Appointment", 0x8208001f},
		{"Анна Северова", "anna@example.net", "IPM.Contact", 0x8083001f},
		{"Список дел", "Проверить отчёт", "IPM.StickyNote", 0x1000001f},
	} {
		id := mapiTestFolderFID(reply[15+i*48 : 15+(i+1)*48])
		query := append(mapiTestOpenFolder(id, 0, 1), 0x05, 0, 1, 2, 0)
		query = append(query, mapiTestTags(0x12, 2, 0x0037001f, 0x674a0014)...)
		query = append(query, 0x15, 0, 2, 0, 1, 1, 0)
		result, handles := call(query, logon, mapiTestUnused, mapiTestUnused)
		if !bytes.Contains(result, mapiTestUTF16(check.subject)) || len(result) < 43 {
			t.Fatalf("collection %d did not return its entry: %x", i, result)
		}
		mid := binary.LittleEndian.Uint64(result[len(result)-8:])
		open := binary.LittleEndian.AppendUint64([]byte{0x03, 0, 1, 3, 0xff, 0x0f}, id)
		open = binary.LittleEndian.AppendUint64(append(open, 0), mid)
		open = append(open, mapiTestTags(0x07, 3, 0x001a001f, check.tag)...)
		result, _ = call(open, append(handles, mapiTestUnused)...)
		if !bytes.Contains(result, mapiTestUTF16(check.class)) || !bytes.Contains(result, mapiTestUTF16(check.value)) {
			t.Fatalf("opening %s did not return its properties: %x", check.class, result)
		}
		edit := binary.LittleEndian.AppendUint64([]byte{0x03, 0, 1, 3, 0xff, 0x0f}, id)
		edit = binary.LittleEndian.AppendUint64(append(edit, 1), mid)
		_, handles = call(edit, append(handles, mapiTestUnused)...)
		var tag uint32
		switch i {
		case 0:
			tag = 0x8208001f
		case 1:
			tag = 0x3001001f
		case 2:
			tag = 0x1000001f
		}
		const changed = "Обновлено в MAPI"
		write := append(mapiTestTaggedText(3, tag, changed), 0x0c, 0, 1, 3, 2)
		result, _ = call(write, handles...)
		if len(result) != 23 || binary.LittleEndian.Uint32(result[10:]) != 0 {
			t.Fatalf("updating %s: %x", check.class, result)
		}
		result, _ = call(mapiTestTags(0x07, 3, tag), handles...)
		if !bytes.Contains(result, mapiTestUTF16(changed)) {
			t.Fatalf("updated %s value unavailable: %x", check.class, result)
		}
		create := binary.LittleEndian.AppendUint64([]byte{0x06, 0, 1, 3, 0xff, 0x0f}, id)
		create = append([]byte{0x01, 0, 3}, append(create, 0)...)
		create = append(create, mapiTestTaggedText(3, 0x0037001f, "Новый объект MAPI")...)
		if i == 0 {
			start := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)
			values := []byte{2, 0}
			for j, property := range []uint32{0x820d0040, 0x820e0040} {
				ticks := uint64(start.Add(time.Duration(j)*time.Hour).Unix()+11644473600) * 10_000_000
				values = binary.LittleEndian.AppendUint32(values, property)
				values = binary.LittleEndian.AppendUint64(values, ticks)
			}
			create = append(binary.LittleEndian.AppendUint16(append(create, 0x0a, 0, 3), uint16(len(values))), values...)
		}
		create = append(create, 0x0c, 0, 1, 3, 2)
		result, handles = call(create, handles...)
		if len(result) < 30 || len(handles) != 4 || handles[3] == mapiTestUnused ||
			binary.LittleEndian.Uint32(result[len(result)-13:]) != 0 {
			t.Fatalf("creating %s: %x, handles = %v", check.class, result, handles)
		}
		result, _ = call(mapiTestTags(0x07, 3, 0x0037001f), handles...)
		if !bytes.Contains(result, mapiTestUTF16("Новый объект MAPI")) {
			t.Fatalf("created %s was not persisted: %x", check.class, result)
		}
	}
	named := append([]byte{0x56, 0, 0, 0, 1, 0, 0}, []byte{0x02, 0x20, 0x06, 0x00, 0, 0, 0, 0, 0xc0, 0, 0, 0, 0, 0, 0, 0x46}...)
	named = binary.LittleEndian.AppendUint32(named, 0x820d)
	resolved, _ := call(named, logon)
	if !bytes.Equal(resolved, []byte{0x56, 0, 0, 0, 0, 0, 1, 0, 0x0d, 0x82}) {
		t.Fatalf("calendar named property lookup: %x", resolved)
	}
	hierarchy := append(mapiTestOpenFolder(root, 0, 1), 0x04, 0, 1, 2, 4)
	hierarchy = append(hierarchy, mapiTestTags(0x12, 2, 0x3001001f, 0x67480014)...)
	hierarchy = append(hierarchy, 0x15, 0, 2, 0, 1, 64, 0)
	result, _ := call(hierarchy, logon, mapiTestUnused, mapiTestUnused)
	if bytes.Contains(result, mapiTestUTF16("Чужой календарь")) {
		t.Fatalf("different organization's collection leaked: %x", result)
	}
	for _, test := range []struct {
		name, title, private string
		revoke               func() error
	}{
		{"Календарь коллеги", "Общая встреча", "Личная встреча", func() error {
			return st.DeleteMailboxDelegate(t.Context(), data.peer, owner.ID)
		}},
		{"Проекты отдела", "Shared project", "", func() error {
			return st.DeleteMailboxACL(t.Context(), data.sharedMail, owner.ID)
		}},
	} {
		needle := mapiTestUTF16(test.name)
		at := bytes.Index(result, needle)
		if at < 0 || at+len(needle)+8 > len(result) {
			t.Fatalf("shared folder %q missing: %x", test.name, result)
		}
		fid := binary.LittleEndian.Uint64(result[at+len(needle):])
		query := append(mapiTestOpenFolder(fid, 0, 1), 0x05, 0, 1, 2, 0)
		query = append(query, mapiTestTags(0x12, 2, 0x0037001f, 0x674a0014)...)
		query = append(query, 0x15, 0, 2, 0, 1, 8, 0)
		rows, handles := call(query, logon, mapiTestUnused, mapiTestUnused)
		if len(rows) < 34 || binary.LittleEndian.Uint16(rows[32:]) != 1 || !bytes.Contains(rows, mapiTestUTF16(test.title)) ||
			test.private != "" && bytes.Contains(rows, mapiTestUTF16(test.private)) {
			t.Fatalf("shared folder %q returned unexpected rows: %x", test.name, rows)
		}
		if test.private != "" {
			mid := binary.LittleEndian.Uint64(rows[len(rows)-8:])
			edit := binary.LittleEndian.AppendUint64([]byte{0x03, 0, 1, 3, 0xff, 0x0f}, fid)
			edit = binary.LittleEndian.AppendUint64(append(edit, 1), mid)
			_, handles = call(edit, append(handles, mapiTestUnused)...)
			update := append(mapiTestTaggedText(3, 0x8208001f, "Секретарь обновил зал"), 0x0c, 0, 1, 3, 2)
			rows, _ = call(update, handles...)
			if len(rows) != 23 || binary.LittleEndian.Uint32(rows[10:]) != 0 {
				t.Fatalf("delegated calendar write failed: %x", rows)
			}
			items, err := st.ListCalendarObjects(t.Context(), data.calendar)
			if err != nil || len(items) != 2 || !strings.Contains(items[0].Data+items[1].Data, "Секретарь обновил зал") {
				t.Fatalf("delegated calendar write not persisted to owner: %v, %v", items, err)
			}
		}
		if err := test.revoke(); err != nil {
			t.Fatal(err)
		}
		rows, _ = call([]byte{0x15, 0, 2, 0, 1, 8, 0}, handles...)
		if !bytes.Equal(rows, []byte{0x15, 2, 5, 0, 7, 0x80}) {
			t.Fatalf("shared folder %q retained access after revoke: %x", test.name, rows)
		}
	}
}

func mapiTestTaggedText(index byte, tag uint32, value string) []byte {
	data := binary.LittleEndian.AppendUint32([]byte{1, 0}, tag)
	data = append(data, mapiTestUTF16(value)...)
	header := binary.LittleEndian.AppendUint16([]byte{0x0a, 0, index}, uint16(len(data)))
	return append(header, data...)
}

func verifyMAPIDelegateSend(t *testing.T, execute func([]byte) []byte, st storage.Driver, actor, peer *storage.User,
	logon uint32, outbox uint64, attempts *atomic.Int32, submitted <-chan mapiTestSubmission) {
	t.Helper()
	call := func(rops []byte, handles ...uint32) ([]byte, []uint32) {
		t.Helper()
		return mapiTestROPs(t, execute(mapiTestExecuteRequest(rops, 0x8008, false, handles...)))
	}
	create := binary.LittleEndian.AppendUint64([]byte{0x06, 0, 1, 2, 0xff, 0x0f}, outbox)
	rops := append(mapiTestOpenFolder(outbox, 0, 1), append(create, 0)...)
	rops = append(rops, mapiTestTaggedText(2, 0x5d02001f, peer.Email)...)
	rops = append(rops, 0x0e, 0, 2, 0, 0, 1, 0, 0, 0, 0, 0, 1)
	row := append([]byte{0x0b, 0x02}, mapiTestUTF16(actor.Email)...)
	row = append(row, 0, 0)
	rops = append(binary.LittleEndian.AppendUint16(rops, uint16(len(row))), row...)
	result, handles := call(rops, logon, mapiTestUnused, mapiTestUnused)
	if len(result) != 29 || handles[2] == mapiTestUnused {
		t.Fatalf("delegated draft: %x", result)
	}
	submit := []byte{0x32, 0, 2, 0}
	result, _ = call(submit, handles...)
	if !bytes.Equal(result, []byte{0x32, 2, 5, 0, 7, 0x80}) || attempts.Load() != 2 {
		t.Fatalf("delegation without send rights reached transport: %x", result)
	}
	ctx := t.Context()
	if err := st.UpsertMailboxDelegate(ctx, &storage.MailboxDelegate{OwnerID: peer.ID, DelegateID: actor.ID,
		CanManageCalendar: true, CanReadCalendar: true, CanSendOnBehalf: true}); err != nil {
		t.Fatal(err)
	}
	result, _ = call(submit, handles...)
	if !bytes.Equal(result, []byte{0x32, 2, 0, 0, 0, 0}) || attempts.Load() != 3 {
		t.Fatalf("submission with send-on-behalf rights failed: %x", result)
	}
	select {
	case item := <-submitted:
		msg, err := mail.ReadMessage(bytes.NewReader(item.raw))
		if err != nil {
			t.Fatal(err)
		}
		from, fromErr := mail.ParseAddress(msg.Header.Get("From"))
		sender, senderErr := mail.ParseAddress(msg.Header.Get("Sender"))
		if fromErr != nil || senderErr != nil || item.sender != actor.Email || from.Address != peer.Email || sender.Address != actor.Email {
			t.Fatalf("incorrect delegated From or Sender: %v", msg.Header)
		}
	default:
		t.Fatal("delegated message did not reach the submission callback")
	}
}

func mapiTestFolderFID(prop []byte) uint64 {
	var fid [8]byte
	fid[0] = 1
	copy(fid[2:], prop[len(prop)-8:len(prop)-2])
	return binary.LittleEndian.Uint64(fid[:])
}

func verifyMAPIRules(t *testing.T, execute func([]byte) []byte, st storage.Driver, owner *storage.User, logon uint32, inbox, sent uint64) {
	t.Helper()
	ctx := t.Context()
	const personal = `require "fileinto"; fileinto "Archive";`
	if _, err := st.PutSieveScript(ctx, owner.ID, "personal", personal); err != nil {
		t.Fatal(err)
	}
	if err := st.SetActiveSieveScript(ctx, owner.ID, "personal"); err != nil {
		t.Fatal(err)
	}
	call := func(rops []byte, handles ...uint32) ([]byte, []uint32) {
		t.Helper()
		return mapiTestROPs(t, execute(mapiTestExecuteRequest(rops, 0x8008, false, handles...)))
	}
	create := []byte{0x41, 0, 1, 0, 1, 0, 1, 5, 0}
	create = binary.LittleEndian.AppendUint32(create, 0x6681001f)
	create = append(create, mapiTestUTF16("RuleOrganizer")...)
	create = binary.LittleEndian.AppendUint32(create, 0x6682001f)
	create = append(create, mapiTestUTF16("Read reports")...)
	create = binary.LittleEndian.AppendUint32(create, 0x66770003)
	create = binary.LittleEndian.AppendUint32(create, 1)
	create = binary.LittleEndian.AppendUint32(create, 0x667900fd)
	create = binary.LittleEndian.AppendUint32(append(create, 3), 0x00010001)
	create = binary.LittleEndian.AppendUint32(create, 0x0037001f)
	create = binary.LittleEndian.AppendUint32(create, 0x0037001f)
	create = append(create, mapiTestUTF16("Отчёт")...)
	create = binary.LittleEndian.AppendUint32(create, 0x668000fe)
	create = append(create, 2, 0, 9, 0, 0x0b, 0, 0, 0, 0, 0, 0, 0, 0)
	create = append(create, 36, 0, 2, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 0, 0, 21, 0, 1)
	create = binary.LittleEndian.AppendUint64(create, sent)
	create = append(create, make([]byte, 12)...)
	result, handles := call(mapiTestOpenFolder(inbox, 0, 1), logon, mapiTestUnused)
	if len(result) != 8 {
		t.Fatalf("open Inbox: %x", result)
	}
	bad := execute(mapiTestExecuteRequest(append(bytes.Clone(create), 0xf0, 0, 1), 0x8008, false, handles...))
	if len(bad) != 8 || binary.LittleEndian.Uint32(bad) != 0x80040102 {
		t.Fatalf("malformed chained rule request: %x", bad)
	}
	saved, err := st.GetInboxRules(ctx, owner.ID)
	if err != nil || saved.Revision != 0 {
		t.Fatalf("malformed request changed the rule set: %+v, %v", saved, err)
	}
	result, _ = call(create, handles...)
	if !bytes.Equal(result, []byte{0x41, 1, 0, 0, 0, 0}) {
		t.Fatalf("create rule: %x", result)
	}
	saved, err = st.GetInboxRules(ctx, owner.ID)
	if err != nil || saved.Revision != 1 || !strings.Contains(saved.Script, "addflag") {
		t.Fatalf("saved rule unavailable: %+v, %v", saved, err)
	}
	active, err := st.GetActiveSieveScript(ctx, owner.ID)
	if err != nil || active.Script != personal {
		t.Fatalf("managed rule changed the personal script: %v, %v", active, err)
	}
	raw := []byte("From: sender@example.net\r\nTo: " + owner.Email + "\r\nSubject: Отчёт за неделю\r\n\r\nbody")
	deliver, err := sieve.ExecuteScripts([]string{saved.Script, active.Script}, "sender@example.net", owner.Email, owner.Email, raw)
	if err != nil || len(deliver.Deliveries) != 2 || deliver.Deliveries[0].Mailbox != "Sent" ||
		deliver.Deliveries[1].Mailbox != "Archive" || !storage.HasFlag(strings.Join(deliver.Deliveries[0].Flags, " "), `\Seen`) {
		t.Fatalf("managed and personal rules did not execute together: %+v, %v", deliver, err)
	}
	list := append([]byte{0x3f, 0, 1, 2, 0}, mapiTestTags(0x12, 2, 0x66740014, 0x6682001f)...)
	list = append(list, 0x15, 0, 2, 0, 1, 8, 0)
	result, _ = call(list, append(handles, mapiTestUnused)...)
	if len(result) < 31 || result[20] != 1 || !bytes.Contains(result, mapiTestUTF16("Read reports")) {
		t.Fatalf("Outlook rules table: %x", result)
	}
	id := binary.LittleEndian.Uint64(result[23:])
	remove := binary.LittleEndian.AppendUint32([]byte{0x41, 0, 1, 0, 1, 0, 4, 1, 0}, 0x66740014)
	remove = binary.LittleEndian.AppendUint64(remove, id)
	result, _ = call(remove, handles...)
	listed, err := st.GetInboxRules(ctx, owner.ID)
	if !bytes.Equal(result, []byte{0x41, 1, 0, 0, 0, 0}) || err != nil || listed.Revision != 2 || strings.Contains(listed.Script, "addflag") {
		t.Fatalf("rule deletion did not remove Sieve effect: %x, %+v, %v", result, listed, err)
	}
}
