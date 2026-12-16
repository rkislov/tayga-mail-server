package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
)

func TestMailBodyAndReply(t *testing.T) {
	m := message{
		HTML:    "<head><style>.x {}</style><title>не показывать</title></head><body>Привет<br/>Мир<script>скрыто</script></body>",
		From:    "Иван <ivan@desktop.test>",
		ReplyTo: "Отдел <group@desktop.test>",
		Subject: "Re: План\r\n на неделю",
	}
	if got := mailBody(m); got != "Привет\nМир" {
		t.Fatalf("HTML fallback %q", got)
	}
	if got := replyDraft(m); got.To != "group@desktop.test" || got.Subject != "Re: План на неделю" {
		t.Fatalf("reply %+v", got)
	}
	m.Text = strings.Repeat("ё", 60000)
	if got := mailBody(m); got != m.Text {
		t.Fatal("truncated multi-byte body at byte boundary")
	}
	m.Text += "!"
	if got := mailBody(m); !strings.HasPrefix(got, strings.TrimSuffix(m.Text, "!")+"\n…") {
		t.Fatal("wrong preview length")
	}
}

func TestMailAttachmentsFitView(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	d := desk{c: &client{}}
	var m message
	for range 20 {
		m.Attachments = append(m.Attachments, struct {
			ID, Filename string
			Size         int
		}{"1", strings.Repeat("Вложение", 30) + ".txt", 10})
	}
	pane := container.NewStack()
	d.showMail(pane, prepareMail(m))
	if sz := pane.MinSize(); sz.Width > 500 || sz.Height > 500 {
		t.Fatalf("oversized message view: %v", sz)
	}
	for raw, want := range map[string]string{"..": "attachment", "/": "attachment", "a/b.txt": "b.txt", "a\\b.txt": "b.txt", "abc\r\n.txt": "abc__.txt"} {
		if got := attachmentName(raw); got != want {
			t.Errorf("%q => %q, want %q", raw, got, want)
		}
	}
}

func TestSendMailNeedsAcknowledgement(t *testing.T) {
	t.Setenv("TAYGA_KES_ADAPTER", "")
	for _, tc := range []struct {
		body     string
		accepted bool
	}{
		{`{"status":"accepted","message_id":"<abc@tayga>"}`, true},
		{`{"status":"accepted"}`, false},
		{`{"status":"failed","message_id":"<abc@tayga>"}`, false},
		{`<html>login</html>`, false},
		{"", false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				To          []string
				Attachments []fileData
			}
			if r.Method != "POST" || r.URL.Path != api+"mail/send" || json.NewDecoder(r.Body).Decode(&req) != nil || len(req.To) != 2 || len(req.Attachments) != 1 || string(req.Attachments[0].Data) != "тест" {
				t.Error("wrong envelope")
			}
			_, _ = w.Write([]byte(tc.body))
		}))
		c := newClient(t.Context(), nil, account{Origin: srv.URL})
		err := c.sendMail(draft{To: "one@desktop.test; Иван <two@desktop.test>"}, []fileData{{"test.txt", []byte("тест")}})
		srv.Close()
		if (err == nil) != tc.accepted {
			t.Errorf("response %q: %v", tc.body, err)
		}
	}
}
func TestMailOutgoingLimits(t *testing.T) {
	c := newClient(t.Context(), nil, account{})
	for _, tc := range []struct {
		subject string
		files   []fileData
		reason  string
	}{
		{"a\r\nb", nil, "Тема"},
		{"ok", make([]fileData, 21), "20 файлов"},
		{"ok", []fileData{{"too-large", make([]byte, 10<<20+1)}}, "10 МиБ"},
	} {
		e := c.sendMail(draft{To: "test@desktop.test", Subject: tc.subject}, tc.files)
		if e == nil || !strings.Contains(e.Error(), tc.reason) {
			t.Errorf("expected %q, got %v", tc.reason, e)
		}
	}
}

func TestMailReaderAlternatives(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	m := message{
		Text: "Короткий анонс" + strings.Repeat("\u034f\u200c\u00a0", 150),
		HTML: `<div hidden>Скрытый текст</div><p>Полное письмо</p><img src="https://images.example.test/banner.jpg" alt="Баннер">`,
		From: `"Редакция" <sender@example.test>`, Date: "Wed, 16 Dec 2026 12:44:28 +0000",
	}
	doc := prepareMail(m)
	if !doc.remote || !doc.html || !strings.Contains(doc.body, "Полное письмо") || doc.alt != "Короткий анонс" || len(doc.images) != 0 {
		t.Fatal("reader did not select the visible part")
	}
	if addressLine(m.From) != "Редакция  <sender@example.test>" {
		t.Fatal("sender details missing")
	}
	fromHeader := mailDate(m, true)
	m.Internal = "2026-12-16T12:44:28Z"
	if fromHeader == "" || fromHeader != mailDate(m, true) {
		t.Fatal("inconsistent time zones")
	}
	d := desk{c: &client{}}
	pane := container.NewStack()
	d.showMail(pane, doc)
	content := pane.Objects[0].(*fyne.Container)
	var toggle *widget.Button
	var text *widget.Label
	var walk func(fyne.CanvasObject)
	walk = func(o fyne.CanvasObject) {
		switch w := o.(type) {
		case *fyne.Container:
			for _, child := range w.Objects {
				walk(child)
			}
		case *container.Scroll:
			walk(w.Content)
		case *widget.Button:
			if w.Text == "Текстовая версия" {
				toggle = w
			}
		case *widget.Label:
			if w.Text == doc.body {
				text = w
			}
		}
	}
	walk(content)
	if toggle == nil || text == nil {
		t.Fatal("reader missing body or version selector")
	}
	test.Tap(toggle)
	if text.Text != doc.alt {
		t.Fatal("did not show text alternative")
	}
	test.Tap(toggle)
	if text.Text != doc.body {
		t.Fatal("did not restore rendered HTML")
	}
}
