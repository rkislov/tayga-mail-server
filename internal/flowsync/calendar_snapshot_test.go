package flowsync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func legacyCalendarSnapshot(ctx context.Context, h *easHandler, u *storage.User, id string, state collectionState) (map[string]string, map[string]string, error) {
	full, _, err := h.syncCalendar(ctx, u, id, "snapshot", false, nil)
	if err != nil {
		return nil, nil, err
	}
	doc, err := parseProtocolXML([]byte(full))
	if err != nil {
		return nil, nil, err
	}
	a, b := snapshotItemHashes(kindCalendar, doc.find("Commands"), contextPreferences(ctx), state.Items, state.itemPreferences(), state.Preferences)
	return a, b, nil
}

func TestCalendarPingSnapshotRetainsSignedInviteAttachmentRevocation(t *testing.T) {
	f := newMeetingFixture(t)
	st := f.st.(*storage.Store)
	if e := st.SetCalendarAttachmentLinks("https://mail.example.com", bytes.Repeat([]byte{13}, 32)); e != nil {
		t.Fatal(e)
	}
	ctx := context.WithValue(f.ctx, easVersionKey{}, "16.1")
	file, e := st.CreateCalendarAttachment(ctx, &storage.CalendarAttachment{CalendarObjectID: f.original.ID, UserID: f.owner.ID, Filename: "Private & shared.pdf", ContentType: "application/pdf", StoragePath: "synthetic.pdf", Size: 100})
	if e != nil {
		t.Fatal(e)
	}
	compare := func() map[string]string {
		t.Helper()
		state := collectionState{Items: map[string]string{"prior": "hash"}}
		want, old, e := legacyCalendarSnapshot(ctx, f.h, f.guest, f.received.CalendarID, state)
		if e != nil {
			t.Fatal(e)
		}
		got, previous, e := f.h.collectionSnapshot(ctx, f.guest, f.received.CalendarID, state)
		if e != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(previous, old) {
			t.Fatalf("invite snapshot differs: %v", e)
		}
		return got
	}
	before := compare()
	full, _, e := f.h.syncCalendar(ctx, f.guest, f.received.CalendarID, "key", false, nil)
	if e != nil || !strings.Contains(full, "https://mail.example.com/calendar-download/") {
		t.Fatal("fixture did not include signed attachment links", e)
	}
	if _, e = f.h.wbCalendar(ctx, f.owner, f.original.CalendarID, calendarOp(t, "change", f.original.ID, `<Attendees/>`)); e != nil {
		t.Fatal(e)
	}
	after := compare()
	if before[f.received.ID] == after[f.received.ID] {
		t.Fatal("revoked attachment did not change guest snapshot")
	}
	files, e := st.ListCalendarEventAttachments(ctx, f.received.ID)
	if e != nil || len(files) != 0 {
		t.Fatal("revoked files remained visible", files, e)
	}
	if _, e = f.h.calendarAttachment(ctx, f.guest, "calendar:"+f.received.ID+":"+file.ID); e == nil {
		t.Fatal("revoked reference remained usable")
	}
}

func TestCalendarSnapshotCanonicalMatchesWire(t *testing.T) {
	templates := []calendarAdd{
		{},
		{ServerID: "id", Subject: "Встреча & <test>", UID: "uid", Body: "Описание\r\nстрока\t✓", StartTime: "20261023T161000Z", EndTime: "2026-10-23T17:10:00Z"},
		{ServerID: "all-day", AllDay: true, StartTime: "20261023", EndTime: "20261024", Location: "Office", Body: "emoji 🌲"},
		{LocationXML: `<Location xmlns="Calendar2:"><DisplayName>Room &amp; Hall</DisplayName><Latitude>55.7</Latitude></Location>`, MeetingXML: `<Calendar:BusyStatus xmlns:Calendar="Calendar:">2</Calendar:BusyStatus><Calendar:Recurrence xmlns:Calendar="Calendar:"><Calendar:Type>0</Calendar:Type></Calendar:Recurrence>`, AttachmentsXML: `<Attachments xmlns="AirSyncBase:"><Attachment><DisplayName>a.pdf</DisplayName><FileReference>calendar:a:b</FileReference></Attachment></Attachments>`},
		{MeetingXML: "\n<BusyStatus xmlns=\"Calendar:\">2</BusyStatus> \t", LocationXML: " <Location xmlns=\"Calendar:\">Room</Location>\n", AttachmentsXML: `<Attachments xmlns="AirSyncBase:"></Attachments>`},
		{Subject: string([]byte{'a', 0, 1, 0xff, 'b'}), Body: string([]byte{0xff, 'x', '\r', '\n', 0, 'y'})},
	}
	random := rand.New(rand.NewSource(42))
	alphabet := []rune("abc Жé&<>\"'\n\r\t🌲")
	for i := 0; i < 150; i++ {
		value := make([]rune, random.Intn(200))
		for j := range value {
			value[j] = alphabet[random.Intn(len(alphabet))]
		}
		a := templates[i%len(templates)]
		a.Subject = string(value)
		a.Body = string(value) + a.Body
		templates = append(templates, a)
	}
	for i, a := range templates {
		doc, e := parseProtocolXML([]byte(renderCalendarSyncXML("key", "collection", []calendarAdd{a}, nil)))
		if e != nil {
			t.Fatalf("legacy fixture %d: %v", i, e)
		}
		want := doc.find("Commands").Children[0].render()
		got, e := calendarSnapshotCanonical(a)
		if e != nil || got != want {
			t.Fatalf("case %d: %v\ngot %s\nwant %s", i, e, got, want)
		}
	}
	for _, fragment := range []string{"<Broken>", strings.Repeat("<x>", 70) + strings.Repeat("</x>", 70)} {
		a := calendarAdd{MeetingXML: fragment}
		_, old := parseProtocolXML([]byte(renderCalendarSyncXML("k", "c", []calendarAdd{a}, nil)))
		_, new := calendarSnapshotCanonical(a)
		if old == nil || new == nil {
			t.Fatal("malformed/deep XML accepted")
		}
	}
}

func TestCalendarPingSnapshotMatchesSyncAndDetectsAttachmentChange(t *testing.T) {
	ctx, st, u, h, dev, _ := syncFixture(t)
	ctx = context.WithValue(ctx, easVersionKey{}, "16.1")
	cal, e := st.GetCalendarByName(ctx, u.ID, "default")
	if e != nil {
		t.Fatal(e)
	}
	var first *storage.CalendarObject
	for i, details := range []string{
		"DTSTART:20261023T161000Z\r\nDTEND:20261023T171000Z\r\nDESCRIPTION:Text & <tag>\\nmore\r\nLOCATION:Room\r\n",
		"DTSTART;VALUE=DATE:20261023\r\nDTEND;VALUE=DATE:20261024\r\n",
		"DTSTART;TZID=Europe/Moscow:20261023T161000\r\nDTEND;TZID=Europe/Moscow:20261023T171000\r\nRRULE:FREQ=DAILY;COUNT=3\r\n",
		"DTSTART:20261023T161000Z\r\nDTEND:20261023T171000Z\r\nCLASS:PRIVATE\r\n",
		"DTSTART:20261023T161000Z\r\nDTEND:20261023T171000Z\r\nORGANIZER:mailto:bob@example.com\r\nATTENDEE;PARTSTAT=DECLINED:mailto:alice@example.com\r\n",
	} {
		id := fmt.Sprintf("calendar-ping-%d", i)
		data := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:" + id + "\r\nSUMMARY:Meeting Ж & < >\r\n" + details + "END:VEVENT\r\nEND:VCALENDAR\r\n"
		o, e := st.UpsertCalendarObject(ctx, &storage.CalendarObject{CalendarID: cal.ID, UID: id, HrefName: id + ".ics", Component: "VEVENT", Data: data})
		if e != nil {
			t.Fatal(e)
		}
		if i == 0 {
			first = o
		}
	}
	for _, version := range []string{"12.1", "14.1", "16.0", "16.1"} {
		for _, filter := range []int{0, 4, 5, 6, 7} {
			prefs := syncPreferences{Filter: filter, Bodies: []bodyPreference{{Type: "1", Size: 32, HasSize: true}}}
			c := context.WithValue(context.WithValue(ctx, easVersionKey{}, version), preferencesKey{}, prefs)
			state := collectionState{Items: map[string]string{"old-deleted": "prior"}, Preferences: syncPreferences{Filter: 4}}
			want, previous, e := legacyCalendarSnapshot(c, h, u, cal.ID, state)
			if e != nil {
				t.Fatal(e)
			}
			got, ack, e := h.collectionSnapshot(c, u, cal.ID, state)
			if e != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(ack, previous) {
				t.Fatalf("version=%s filter=%d: snapshot differs: %v", version, filter, e)
			}
		}
	}
	request := func(key string) string {
		return `<Sync xmlns="AirSync:"><Collections><Collection><SyncKey>` + key + `</SyncKey><CollectionId>` + cal.ID + `</CollectionId><WindowSize>100</WindowSize></Collection></Collections></Sync>`
	}
	call := func(key string) string {
		t.Helper()
		out, e := h.syncCollections(ctx, u, dev, []byte(request(key)))
		if e != nil {
			t.Fatal(e)
		}
		return out
	}
	initial := call("0")
	out := call(extractTag(initial, "SyncKey"))
	key := extractTag(out, "SyncKey")
	if replay := call(extractTag(initial, "SyncKey")); replay != out {
		t.Fatal("Sync replay changed")
	}
	state, e := loadCollectionState(ctx, st, u.ID, dev.ID, cal.ID)
	if e != nil {
		t.Fatal(e)
	}
	current, _, e := h.collectionSnapshot(ctx, u, cal.ID, state)
	if e != nil || !reflect.DeepEqual(current, state.Items) {
		t.Fatalf("Ping disagrees with acknowledged Sync: %v", e)
	}
	ping := []byte(`<Ping><HeartbeatInterval>60</HeartbeatInterval><Folders><Folder><Id>` + cal.ID + `</Id><Class>Calendar</Class></Folder></Folders></Ping>`)
	quiet, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancel()
	if response, e := h.ping(quiet, u, dev, ping); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatalf("unchanged calendar woke Ping: %s %v", response, e)
	}
	file, e := st.CreateCalendarAttachment(ctx, &storage.CalendarAttachment{CalendarObjectID: first.ID, UserID: u.ID, Filename: "Plan.pdf", ContentType: "application/pdf", StoragePath: "synthetic.pdf", Size: 100})
	if e != nil {
		t.Fatal(e)
	}
	if response, e := h.ping(ctx, u, dev, ping); e != nil || !strings.Contains(response, "<Status>2</Status>") {
		t.Fatalf("attachment change did not wake Ping: %s %v", response, e)
	}
	changed := call(key)
	if !strings.Contains(changed, "<Change ") {
		t.Fatal("attachment edit not sent as Change", changed)
	}
	if e = st.DeleteCalendarAttachment(ctx, file.ID); e != nil {
		t.Fatal(e)
	}
	want, _, e := legacyCalendarSnapshot(ctx, h, u, cal.ID, state)
	if e != nil {
		t.Fatal(e)
	}
	got, _, e := h.collectionSnapshot(ctx, u, cal.ID, state)
	if e != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("attachment removal changed fingerprint compatibility")
	}
	other := *u
	other.ID = "foreign-user"
	if _, _, e = h.collectionSnapshot(ctx, &other, cal.ID, state); e == nil {
		t.Fatal("foreign calendar snapshot allowed")
	}
}
