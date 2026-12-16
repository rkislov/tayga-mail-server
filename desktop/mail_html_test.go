package main

import (
	"encoding/base64"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestMailHTMLDocument(t *testing.T) {
	raw := `<!doctype html><html><head><base href="https://blocked.test">
 <meta http-equiv="refresh" content="0;url=https://blocked.test"><link rel="preconnect" href="https://blocked.test">
 <style>body{background:url(https://blocked.test)}</style></head>
 <body onload="bad()"><div class="pre-header">hidden</div><div style="display:none">hidden</div>
 <script>bad()</script><iframe src="https://blocked.test"></iframe><form action="https://blocked.test"><input value="bad"></form>
 <svg><script>bad()</script><image href="https://blocked.test" /></svg>
 <table width="1000" background="https://blocked.test"><tr><td bgcolor="#FAFAFA" style="color:#000; padding: 8px 12px; background:url(https://blocked.test);width:2000px;position:fixed; font-family:bad; color:u\72l(bad)">
 Привет <b>мир</b>! <a href="https://example.test/a?x=1&amp;y=2" ping="https://blocked.test" onclick="bad()">Документ</a>
 <a href="javascript:bad()">Подпись</a> <a href="//blocked.test">Относительная</a>
 <a href="file:///blocked.test">Локальная</a></td></tr></table>
 <p>&lt;script&gt;экранировано&lt;/script&gt;</p></body></html>`
	out := mailHTML(raw, nil)
	for _, want := range []string{"default-src 'none'", "script-src 'none'", "style-src 'unsafe-inline'", "font-src 'none'", "form-action 'none'", "img-src data:;", "x-dns-prefetch-control", "no-referrer", "<table>", "background-color:#fafafa", "color:#000;", "padding:8px 12px", "Привет <b>мир</b>!", "Подпись", "Относительная", "Локальная", "&lt;script&gt;экранировано&lt;/script&gt;", `href="https://example.test/a?x=1&amp;y=2"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, bad := range []string{"hidden", "blocked.test", "bad()", "<base", "<link", "<script", "<form", "<svg", "<iframe", "<input", "javascript:", "2000px", "1000", "position:", "url(", "\\", "font-family:", "onclick", "onload", "ping="} {
		if strings.Contains(out, bad) {
			t.Errorf("unexpected %q", bad)
		}
	}
	if strings.Count(out, "https://") != 1 || strings.Count(out, "href=") != 1 {
		t.Fatalf("duplicated link or untrusted destination in %s", out)
	}
}

func TestMailHTMLImagesOptIn(t *testing.T) {
	raw := `<table><tr><td height="999" style="height:999px"><img width="720" height="999" alt="Фото &amp; описание" src="https://img.example.test/news.jpg" onerror="bad()" srcset="https://blocked.test/1.jpg 2x"></td>
 <td height="999"><img src="https://img.example.test/empty.jpg"></td></tr></table>
 <p>Письмо</p><img width="1" height="1" src="https://blocked.test/beacon" alt="tracker"><div hidden><img src="https://blocked.test/hide"></div>`
	off := mailHTML(raw, nil)
	if !strings.Contains(off, "Фото &amp; описание") || strings.Contains(off, "<img") || strings.Contains(off, ".test") || strings.Contains(off, "999") || strings.Count(off, "<td") != 1 || strings.Contains(off, "tracker") {
		t.Fatal("remote content or gaps in default view", off)
	}
	on := mailHTML(raw, map[string]string{"https://img.example.test/news.jpg": "data:image/png;base64,QQ==", "https://img.example.test/empty.jpg": "data:image/png;base64,Qg=="})
	if !strings.Contains(on, "img-src data:;") || strings.Count(on, "<img ") != 2 || strings.Contains(on, "blocked.test") || strings.Contains(on, "onerror") || strings.Contains(on, "srcset") || strings.Contains(on, "999") {
		t.Fatal("invalid opt-in view", on)
	}
	if _, err := html.Parse(strings.NewReader(on)); err != nil {
		t.Fatal(err)
	}
}

func TestMailHTMLBlockedImageSources(t *testing.T) {
	for _, src := range []string{"https://localhost/a", "https://LOCALHOST.:8443/a", "https://a.localhost/img", "https://127.0.0.1/a", "https://127.1/a", "https://[::1]/a", "https://10.1.1.1/test", "https://u:pass@example.test/a", "https://2130706433/a", "http://example.test/p", "file:///tmp/x", "//example.test/a", "https://example.test/pixel.gif", "data:image/svg+xml;base64,YQ==", "data:image/png;base64,invalid"} {
		if got := mailHTML(`<p>Пример</p><img src="`+src+`">`, nil); remoteSource(src) || got == "" || strings.Contains(got, "<img") {
			t.Errorf("bad image handling for %q", src)
		}
	}
}

func TestMailHTMLRasterAndBudgets(t *testing.T) {
	raw := mailTestImage(t, "jpeg", 8, 8) + mailTestImage(t, "gif", 8, 8) + mailTestImage(t, "png", 8, 8)
	raw += mailTestImage(t, "png", 1, 1) + strings.Replace(mailTestImage(t, "png", 8, 8), "image/png", "image/jpeg", 1)
	if got := mailHTML(raw, nil); strings.Count(got, "data:image/png;base64,") != 3 || strings.Count(got, "<img") != 3 {
		t.Fatal("raster conversion or validation failed")
	}
	if got := mailHTML(strings.Repeat(mailTestImage(t, "png", 8, 8), 12), nil); strings.Count(got, "<img") != 6 {
		t.Fatal("image limit ignored")
	}
	for _, bad := range []string{"", "<script>only()</script>", "<img src='https://example.test/pixel.png'>", strings.Repeat("x", 2<<20+1), strings.Repeat("<div>", 160) + "deep"} {
		if mailHTML(bad, nil) != "" {
			t.Error("expected plain-text fallback")
		}
	}
}

func TestMailHTMLFullHD(t *testing.T) {
	b, _ := assets.ReadFile("assets/forest.jpg")
	body := "<p>Озеро</p><img alt=\"Озеро\" src=\"data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(b) + "\">"
	if !strings.Contains(mailHTML(body, nil), "<img src=\"data:image/jpeg;base64,") {
		t.Fatal("expected 1920x1080 photograph in the formatted letter")
	}
	if len(embeddedMailImages(body)) != 1 {
		t.Fatal("expected photograph in the text view")
	}
}
func TestMailHTMLImageOnly(t *testing.T) {
	if !nativeMailHTML {
		t.Skip("system HTML view on Mac only")
	}
	d := prepareMail(message{HTML: `<table><tr><td><img src="https://external.example.test/promo.jpg"></td></tr></table>`})
	if !d.remote || d.rawHTML == "" || d.markup == "" || strings.Contains(d.markup, "external.example.test") {
		t.Fatal("missing opt-in view for image-only mail")
	}
}
