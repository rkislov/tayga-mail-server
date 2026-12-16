package main

import (
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
)

func TestChatMarkdown(t *testing.T) {
	open := func(string) {}
	a := test.NewApp()
	defer a.Quit()
	for _, s := range []string{"обычное сообщение", "AI_helper", "a_b@desktop.test", strings.Repeat("**x** ", 12000)} {
		if chatMarkdown(s, open) != nil {
			t.Fatal("expected selectable plain message")
		}
	}
	if chatMarkdown("1. Один\n2. Два", open) == nil {
		t.Fatal("ordered list")
	}
	r := chatMarkdown("**Привет**, *мир*!\n\n1. **Раз**\n2. Два\n\n~~Устарело~~ и `**код**`\n\n![фото](file:///private/x) [сайт](https://example.test)\n\n```go\nfmt.Println(1)\n```", open)
	if r == nil {
		t.Fatal("expected formatting")
	}
	var text strings.Builder
	var bold, italic, struck, code bool
	for _, part := range r.Segments {
		if l, ok := part.(*widget.HyperlinkSegment); ok {
			if l.Text != "сайт" || l.URL.String() != "https://example.test" {
				t.Fatal(l.Text, l.URL)
			}
			continue
		}
		s, ok := part.(*widget.TextSegment)
		if !ok {
			t.Fatalf("nontext %T", part)
		}
		text.WriteString(s.Text)
		bold = bold || s.Style.TextStyle.Bold && s.Text == "Привет"
		italic = italic || s.Style.TextStyle.Italic && s.Text == "мир"
		struck = struck || s.Style.TextStyle.Strikethrough && s.Text == "Устарело"
		code = code || s.Style.TextStyle.Monospace && s.Text == "**код**"
	}
	if !bold || !italic || !struck || !code || !strings.Contains(text.String(), "1. Раз2. Два") || strings.Contains(text.String(), "file:") || !strings.Contains(text.String(), "fmt.Println(1)") {
		t.Fatal(text.String(), bold, italic, struck, code)
	}
}
func TestChatMarkdownToggle(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	raw := "**Задача** и `код`"
	block := (&desk{}).chatPost(hint("Автор"), "12:00", raw, nil).(*fyne.Container)
	header := block.Objects[0].(*fyne.Container)
	toggle := header.Objects[3].(*widget.Button)
	plain := block.Objects[2].(*widget.Label)
	test.Tap(toggle)
	if !plain.Visible() || plain.Text != raw || !plain.Selectable || block.Objects[1].Visible() {
		t.Fatal("source")
	}
	test.Tap(toggle)
	if plain.Visible() || !block.Objects[1].Visible() {
		t.Fatal("preview")
	}
}

func TestChatClickableLinks(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	var opened []string
	open := func(raw string) { opened = append(opened, raw) }
	body := chatMarkdown("• [**Новости дня**](https://news.example.test/very/long?a=1&amp;b=2) — текст\n\n[Обзор](https://other.example.test/a)\n\nhttps://site.example.test/b\n\n[HTTP](http://intranet.test/a)", open)
	if body == nil {
		t.Fatal("no links")
	}
	w := a.NewWindow("Тест")
	defer w.Close()
	w.Resize(fyne.NewSize(215, 370))
	w.SetContent(body)
	w.Show()
	labels := []string{"Новости дня", "Обзор", "site.example.test", "HTTP"}
	want := []string{"https://news.example.test/very/long?a=1&b=2", "https://other.example.test/a", "https://site.example.test/b", "http://intranet.test/a"}
	if len(opened) != 0 {
		t.Fatal("automatic navigation")
	}
	for _, s := range body.Segments {
		if strings.Contains(s.Textual(), "://") {
			t.Fatal("visible address", s.Textual())
		}
		h, ok := s.(*widget.HyperlinkSegment)
		if !ok {
			continue
		}
		i := len(opened)
		if i >= len(labels) || h.Text != labels[i] || h.URL.String() != want[i] {
			t.Fatal(i, h.Text, h.URL)
		}
		if i == 0 && !h.TextStyle.Bold {
			t.Fatal("lost bold title")
		}
		v := h.Visual()
		h.Update(v)
		test.Tap(v.(*fyne.Container).Objects[0].(*widget.Hyperlink))
		if len(opened) != i+1 || opened[i] != want[i] {
			t.Fatal(opened)
		}
	}
	if len(opened) != len(want) {
		t.Fatal(opened)
	}
}
func TestChatUnsafeLinks(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	for _, dest := range []string{"javascript:alert(1)", "file:///tmp/test", "data:text/plain,x", "https://me:secret@example.test", "//example.test", "https://example.test:99999", "https://example.test/&#x202e;abc", "/local"} {
		body := chatMarkdown("[Проверка]("+dest+")", func(string) { t.Error("unexpected navigation") })
		if body == nil {
			continue
		}
		for _, s := range body.Segments {
			if _, ok := s.(*widget.HyperlinkSegment); ok {
				t.Error(dest)
			}
		}
	}
}
