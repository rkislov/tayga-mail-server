package main

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMailVersions(t *testing.T) {
	filler := strings.Repeat("\u034f\u200c\u00a0·\u00ad", 100)
	for _, tc := range []struct {
		name        string
		m           message
		text, other string
		html        bool
	}{
		{"empty", message{Text: filler, HTML: "<script>hidden</script>"}, "Без текста", "", false},
		{"HTML only", message{Text: " \u200b ", HTML: "<p>Привет</p><p>Мир</p>"}, "Привет\n\nМир", "", true},
		{"short teaser", message{Text: "Только сегодня!" + filler, HTML: `<div class="pre-header">Только сегодня!</div><h2>Новости</h2><p>Полный текст письма.</p>`}, "Новости\n\nПолный текст письма.", "Только сегодня!", true},
		{"plain and HTML", message{Text: "Обычная версия", HTML: "<div>Подробная версия</div>"}, "Обычная версия", "Подробная версия", false},
		{"same content", message{Text: "Добрый  день!\nСпасибо", HTML: "Добрый день!<br>Спасибо"}, "Добрый  день!\nСпасибо", "", false},
		{"no HTML", message{Text: "Часть 1\n" + filler + "Часть 2"}, "Часть 1\nЧасть 2", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, other, html := mailVersions(tc.m)
			if first != tc.text || other != tc.other || html != tc.html {
				t.Fatalf("got %q / %q (HTML %v)", first, other, html)
			}
		})
	}
}

func TestMailUnicodeSpacers(t *testing.T) {
	keep := "👨‍👩‍👧‍👦  پزشک\u200cها / क्\u200dष / e\u0301 / 東京・大阪…  12:00"
	if got := mailBody(message{Text: keep}); got != keep {
		t.Fatalf("altered meaningful text: %q", got)
	}
	for _, pad := range []string{"\u034f\u200c\u00a0", "\u200b\u2060\u00ad", "· ", ".\n", "◌\u00a0", "\u2800\u200d", "\ufeff"} {
		run := strings.Repeat(pad, 160)
		if got := mailPreview("Тема\n\t" + run + "Текст"); got != "Тема Текст" {
			t.Errorf("filler %q in %q", pad, got)
		}
		if got := mailPreview("👩‍💻 Пример... " + run); got != "👩‍💻 Пример..." {
			t.Errorf("suffix %q: %q", pad, got)
		}
	}
}

func TestMailHTMLStructure(t *testing.T) {
	html := `<head><style>.x {}</style><title>не показывать</title></head>
 <p>Пре<strong>красный</strong> день &amp; ночь<br>Новая строка</p>
 <ul><li>Первый</li><li><p>Второй</p></li></ul>
 <ol start="4"><li>План</li><li>Итоги</li></ol>
 <table><tr><th>Тема</th><th>Дата</th></tr>
 <tr><td>Аудит</td><td>Сегодня</td></tr></table>
 <pre>А  Б
   В</pre>`
	want := "Прекрасный день & ночь\nНовая строка\n\n• Первый\n• Второй\n4. План\n5. Итоги\nТема | Дата\nАудит | Сегодня\n\nА  Б\n   В"
	if got := plain(html); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestMailHTMLVisibleElements(t *testing.T) {
	html := `<div id="email_preheader">omit</div>
 <div aria-hidden="true">omit</div><aside hidden>omit</aside>
 <span style="display: NONE !important"><i>omit</i></span>
 <div style="max-height:0px;overflow:hidden">omit</div><div style="visibility:hidden">omit</div>
 <div style="opacity:0">omit</div><span class="preview-text">omit</span>
 <template>omit</template><script>omit</script><style>omit</style>
 <a href="https://tracking.example.test/pixel"><img src="https://tracking.example.test" width="1" height="1" alt="omit"></a>
 <img alt="omit" style="height:1px"><iframe src="https://tracking.example.test">omit</iframe>
 <p>Что нового <img src="https://tracking.example.test/photo.png" alt="Обзор &amp; планы"></p>`
	if got := plain(html); got != "Что нового Обзор & планы" {
		t.Fatalf("unexpected hidden content: %q", got)
	}
}

func TestMailHTMLLinks(t *testing.T) {
	const base = "https://example.test/"
	for _, tc := range []struct{ href, label, want string }{
		{base + "docs?a=1&amp;b=2", "Документ", "Документ"},
		{base, base, base},
		{base + "redirect?tag=" + strings.Repeat("x", 7000), "Детали", "Детали"},
		{"http://example.test/", "Текст", "Текст"},
		{"https://me:password@example.test/", "Текст", "Текст"},
		{"javascript:alert(1)", "Текст", "Текст"},
		{"file:///test", "Текст", "Текст"},
	} {
		if got := plain(`<a href="` + tc.href + `">` + tc.label + `</a>`); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestMailHTMLRuneLimit(t *testing.T) {
	body := strings.Repeat("я", 60_000)
	if got := plain("<p>" + body + "</p>"); got != body {
		t.Fatal("truncated at exactly 60000")
	}
	got := plain(body + strings.Repeat("🌿", 1<<19))
	if !utf8.ValidString(got) || !strings.HasPrefix(got, body+"\n…") || len(got) > len(body)+100 {
		t.Fatal("invalid large preview")
	}
}

func TestMailNewsletterLayout(t *testing.T) {
	const raw = `<table role="presentation"><tr><td>&nbsp;</td><td> | </td>
	<td><a href="https://tracking.example.test/promo">Название</a></td><td></td>
	<td><table><tr><td>&#8203;</td><td><p>Первый абзац</p>
	<p>Второй абзац</p></td><td><img width="1" alt="пиксель"></td></tr></table></td>
	<td></td></tr></table>`
	if got := plain(raw); got != "Название\n\nПервый абзац\n\nВторой абзац" {
		t.Fatal(got)
	}
	if got := plain(`<table><tr><td></td><td>А</td><td>&nbsp;</td><td>Б</td><td></td></tr></table>`); got != "А | Б" {
		t.Fatal(got)
	}
}

func TestMailLinksVisibleOnly(t *testing.T) {
	const raw = `<div hidden><a href="https://example.test/hidden">Скрыто</a></div>
	<a href="https://example.test/a?x=1&amp;y=2"> Краткий <b>план</b><span hidden>скрыто</span></a>
	<a href="https://example.test/a?x=1&amp;y=2">Повтор</a>
	<a href="https://example.test/b"><img alt="Летний   выпуск"></a>
	<a href="https://example.test/pixel"><img width="1" alt="пиксель"></a>
	<a href="http://example.test">HTTP</a><a href="https://example.test/c">https://example.test/c</a>`
	got := mailLinks(raw)
	if len(got) != 3 || got[0] != (mailLinkTarget{"Краткий план", "https://example.test/a?x=1&y=2"}) ||
		got[1].Label != "Летний выпуск" || got[2].Label != "Открыть ссылку" {
		t.Fatal(got)
	}
	var many strings.Builder
	for i := range 120 {
		many.WriteString(`<a href="https://example.test/` + strings.Repeat("x", i) + `">Текст</a>`)
	}
	if len(mailLinks(many.String())) != 100 || len(mailLinks(strings.Repeat(" ", mailInputLimit)+raw)) != 0 {
		t.Fatal("link budget")
	}
}

func TestMailHTTPS(t *testing.T) {
	for _, raw := range []string{"http://example.test", "https:///path", "https://me:password@example.test/", "https://example.test:70000", "https://example.test/\u202e", "https://example.test/a b", "https://a\\b/", "https://example.test/\n", "https://example.test/" + strings.Repeat("x", 8192)} {
		if mailHTTPS(raw) {
			t.Fatalf("accepted %q", raw)
		}
	}
	if !mailHTTPS("HTTPS://example.test:8443/план") {
		t.Fatal("valid URL rejected")
	}
}
