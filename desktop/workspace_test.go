package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
)

func TestWorkspaceColumnsAndMenu(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := a.NewWindow("Тайга")
	defer w.Close()
	w.SetPadded(false)
	d := &desk{w: w, c: &client{}}
	surface := contextSurface(widget.NewLabel("Текст"), func(pos fyne.Position) { d.postMenu(pos, post{ID: "test"}, "me", "team", func() {}, func() {}) })
	s := d.split("test", .3, surface, widget.NewLabel("Тема"))
	w.SetContent(s)
	w.Resize(fyne.NewSize(800, 360))
	w.Show()
	before := s.Trailing.Size().Width
	test.Drag(w.Canvas(), fyne.NewPos(s.Leading.Size().Width+3, 100), 70, 0)
	if s.Offset <= .3 || s.Trailing.Size().Width >= before {
		t.Fatalf("drag %v %v", s.Offset, s.Size())
	}
	d.saveColumns()
	if a.Preferences().Float("split.test") != s.Offset {
		t.Fatal("not saved")
	}
	test.TapSecondary(surface.(fyne.SecondaryTappable))
	if w.Canvas().Overlays().Top() == nil {
		t.Fatal("no menu")
	}
}

func TestWorkspaceIntervals(t *testing.T) {
	day := time.Date(2026, 12, 20, 16, 0, 0, 0, time.Local)
	a, b := calendarRange(day, 1)
	if a.Day() != 14 || b.Day() != 21 || a.Hour() != 0 {
		t.Fatal(a, b)
	}
	start, end, err := eventInterval("16.12.2026 10:00", "16.12.2026 10:00", true)
	if err != nil || end.Sub(start) != 24*time.Hour || start.Hour() != 0 || (calEvent{Start: start, End: end}).occurs(end) {
		t.Fatal(start, end, err)
	}
	if _, _, err = eventInterval("16.12.2026 10:00", "16.12.2026 09:59", false); err == nil {
		t.Fatal("invalid range")
	}
	guests, err := guestList(" a@desktop.test, b@desktop.test", []calGuest{{Email: "a@desktop.test", Partstat: "ACCEPTED"}})
	if err != nil || len(guests) != 2 || guests[0].Partstat != "ACCEPTED" {
		t.Fatal(guests, err)
	}
	for _, value := range []string{"", "..", "/etc", "x/./y", "x/../y", "a\\b", "../x"} {
		if validCloudPath(value) {
			t.Fatal(value)
		}
	}
}

func TestWorkspaceActionsAndScope(t *testing.T) {
	team := strings.Repeat("a", 26)
	calls := make(chan string, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case mm + "tms/products":
			fmt.Fprintf(w, `[{"id":"boards","url":"https://example.test/boards"},{"id":"playbooks","url":"/mm/%s/playbooks"}]`, team)
		case mm + "users/me/teams":
			fmt.Fprintf(w, `[{"id":"%s"}]`, team)
		default:
			calls <- r.Method + " " + r.URL.Path
			fmt.Fprint(w, "{}")
		}
	}))
	defer srv.Close()
	c := newClient(t.Context(), testVault(t), account{Origin: srv.URL, Tokens: tokens{Access: "sample"}})
	if _, err := c.productScope("boards"); err == nil {
		t.Fatal("external scope")
	}
	if p, err := c.productScope("playbooks"); err != nil || p.base != "/mm/"+team+"/plugins/playbooks/api/v0" {
		t.Fatal(p.base, err)
	}
	p := post{ID: "child", Root: "parent"}
	if e := c.react(p, "me", "heart"); e != nil {
		t.Fatal(e)
	}
	p.Metadata.Reactions = []reaction{{"me", "heart"}}
	for _, err := range []error{c.react(p, "me", "heart"), c.follow(p, team, true), c.follow(p, team, false)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	thread := mm + "users/me/teams/" + team + "/threads/parent/following"
	for _, want := range []string{"POST " + mm + "reactions", "DELETE " + mm + "users/me/posts/child/reactions/heart", "PUT " + thread, "DELETE " + thread} {
		select {
		case got := <-calls:
			if got != want {
				t.Fatal(got, want)
			}
		default:
			t.Fatal(want)
		}
	}
}

func TestWorkspaceDelegateConflict(t *testing.T) {
	old := calDelegate{ID: "1", Email: "b@desktop.test", SendAs: true, ManageMail: true, ReadMail: true}
	results := make(chan calDelegate, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			json.NewEncoder(w).Encode(delegateList{[]calDelegate{old}})
			return
		}
		var v calDelegate
		json.NewDecoder(r.Body).Decode(&v)
		results <- v
		fmt.Fprint(w, "{}")
	}))
	defer srv.Close()
	c := newClient(t.Context(), testVault(t), account{Origin: srv.URL, Tokens: tokens{Access: "sample"}})
	change := calDelegate{Email: old.Email, Manage: true}
	if e := c.updateCalendarDelegate(calDelegate{}, change); e != statusError(409) {
		t.Fatal(e)
	}
	if e := c.updateCalendarDelegate(old, change); e != nil {
		t.Fatal(e)
	}
	oldCopy := old
	oldCopy.Manage = true
	if len(results) != 1 || <-results != oldCopy {
		t.Fatal("mail permissions changed")
	}
}

func TestLocalWorkspace(t *testing.T) {
	if os.Getenv("TAYGA_DESKTOP_PHONE_FIXTURE") != "1" {
		t.Skip("requires isolated fixture")
	}
	login := func(name string) (*client, profile) {
		c := newClient(t.Context(), testVault(t), account{Origin: "http://127.0.0.1:38962"})
		if _, err := c.login(name+"@desktop.test", "demo-local-only", "", ""); err != nil {
			t.Fatal(err)
		}
		me, err := c.verify()
		if err != nil {
			t.Fatal(err)
		}
		return c, me
	}
	c, owner := login("anna")
	peer, user := login("boris")
	call := func(method, path string, data, out any) {
		t.Helper()
		if err := c.call(method, path, data, out); err != nil {
			t.Fatal(method, path, err)
		}
	}
	t.Run("files", func(t *testing.T) {
		call := func(method, path string, data, out any) {
			t.Helper()
			if err := c.call(method, path, data, out); err != nil {
				t.Fatal(method, path, err)
			}
		}
		f := filePlace{}
		folder := "Проекты"
		name := folder + "/План + #1.txt"
		call("POST", filesAPI+"/mkdir", map[string]string{"path": folder}, nil)
		content := f.endpoint("/content", name)
		call("PUT", content, fileUpload("data"), nil)
		if e := c.call("PUT", content, fileUpload("other"), nil); e == nil {
			t.Fatal("overwritten")
		}
		call("POST", filesAPI+"/access", map[string]string{"email": user.Email, "path": folder, "rights": "read"}, nil)
		raw, e := peer.authorized("GET", filePlace{owner: owner.ID}.endpoint("/content", name), nil)
		if e != nil || string(raw) != "data" {
			t.Fatal(e, len(raw))
		}
		call("POST", filesAPI+"/shares", map[string]any{"path": folder, "rights": "read", "ttl_hours": 3, "max_downloads": 2}, nil)
		card, e := live[fileCard](c, f.endpoint("/card", folder))
		if e != nil || !card.Manage || !card.Dir || card.Path != folder || len(card.Access) != 1 || len(card.Shares) != 1 || card.Shares[0].URL == "" {
			t.Fatalf("card %v %v %v %v %v", e, card.Manage, card.Dir, len(card.Access), len(card.Shares))
		}
		call("DELETE", filesAPI+"/shares/"+recordPath(card.Shares[0].ID), nil, nil)
		call("DELETE", filesAPI+"/access", map[string]string{"grantee_id": card.Access[0].Grantee, "path": folder}, nil)
		if _, e := peer.authorized("GET", filePlace{owner: owner.ID}.endpoint("/content", name), nil); e == nil {
			t.Fatal("not revoked")
		}
		call("POST", filesAPI+"/move", map[string]string{"from": name, "to": folder + "/new.txt"}, nil)
		call("DELETE", f.endpoint("", folder), nil, nil)
	})
	var cal calendarInfo
	call("POST", calAPI+"calendars", map[string]string{"display_name": "Задачи"}, &cal)
	if cal.ID == "" {
		t.Fatal("no calendar")
	}
	call("PUT", cal.endpoint()+"/acl", map[string]string{"email": user.Email, "rights": "write"}, nil)
	perms, e := live[struct{ ACL []calPermission }](c, cal.endpoint()+"/acl")
	if e != nil || len(perms.ACL) != 1 || perms.ACL[0].User != user.ID {
		t.Fatal(e, perms)
	}
	a := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	call("POST", cal.endpoint()+"/events", map[string]any{"summary": "Тест", "location": "Площадь", "geo": "55.750000;37.620000", "start": a, "end": a.Add(time.Hour), "recurrence": map[string]any{"frequency": "DAILY", "interval": 1, "count": 3}}, nil)
	results, e := c.agenda([]calendarInfo{cal}, a.Add(-time.Hour), a.AddDate(0, 0, 4))
	if e != nil || len(results.Events) != 3 || !results.Events[0].CanEdit || results.Events[0].Recurrence == "" || results.Events[0].Geo != "55.750000;37.620000" {
		t.Fatal(e, results)
	}
	call("DELETE", cal.endpoint()+"/acl/"+recordPath(user.ID), nil, nil)
	call("DELETE", cal.endpoint(), nil, nil)
	if e := c.updateCalendarDelegate(calDelegate{}, calDelegate{Email: user.Email, Read: true, Respond: true}); e != nil {
		t.Fatal(e)
	}
	delegates, e := live[delegateList](c, delegateAPI)
	if e != nil || len(delegates.Delegates) != 1 || delegates.Delegates[0].ReadMail || !delegates.Delegates[0].Respond {
		t.Fatal(e, delegates)
	}
	if e := c.updateCalendarDelegate(delegates.Delegates[0], calDelegate{Email: user.Email}); e != nil {
		t.Fatal(e)
	}
}
