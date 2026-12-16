package main

import (
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

const (
	mailRuneLimit  = 60_000
	mailInputLimit = 1 << 20
)

// Cap input before parsing or normalizing. In particular a multi-megabyte data:
// image must not make the reader allocate a DOM for the whole MIME response.
func mailInput(s string) (string, bool) {
	if len(s) <= mailInputLimit {
		return s, false
	}
	end := mailInputLimit
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end], true
}

func mailLimit(s string, truncated bool) string {
	count := 0
	for i := range s {
		if count == mailRuneLimit {
			return s[:i] + "\n… Показаны первые 60 000 символов."
		}
		count++
	}
	if truncated && s != "" {
		return s + "\n… Показана часть большого письма."
	}
	return s
}

func mailInvisible(r rune) bool {
	switch r {
	case '\u00ad', '\u034f', '\u061c', '\u180e', '\u2800', '\u3164', '\ufeff', '\uffa0':
		return true
	}
	return r >= '\u200b' && r <= '\u200f' || r >= '\u2060' && r <= '\u2064'
}

// Newsletter spacers combine dots, non-breaking spaces and format controls.
// Preserve isolated joiners in words and emoji, and the original spacing of
// plain text. A run can span line wraps and several different filler characters.
func cleanMailText(s string) (string, bool) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var out strings.Builder
	copied, start, marks, dots := 0, -1, 0, 0
	flush := func(end int) {
		if start < 0 {
			return
		}
		if marks >= 4 || marks+dots >= 8 {
			prefix, run := s[copied:start], s[start:end]
			out.WriteString(prefix)
			prev, _ := utf8.DecodeLastRuneInString(prefix)
			if prefix != "" && !unicode.IsSpace(prev) {
				// Avoid swallowing sentence punctuation immediately before the gap.
				if strings.HasPrefix(run, "... ") {
					out.WriteString("...")
				} else if strings.HasPrefix(run, ". ") {
					out.WriteByte('.')
				}
				if strings.ContainsRune(run, '\n') {
					out.WriteByte('\n')
				} else {
					out.WriteByte(' ')
				}
			}
			copied = end
		}
		start, marks, dots = -1, 0, 0
	}
	for i, r := range s {
		switch {
		case mailInvisible(r):
			marks++
		case strings.ContainsRune(".·•․…∙⋅◌●・", r):
			dots++
		case start >= 0 && unicode.IsSpace(r):
			continue
		default:
			if start >= 0 {
				flush(i)
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	flush(len(s))
	if copied > 0 {
		out.WriteString(s[copied:])
		s = out.String()
	}
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || mailInvisible(r) }), copied > 0
}

func mailPreview(s string) string {
	raw, _ := mailInput(s)
	text, _ := cleanMailText(raw)
	return strings.Join(strings.Fields(text), " ")
}

func mailBody(m message) string {
	text, _, _ := mailVersions(m)
	return text
}

func mailVersions(m message) (mainText, alternative string, mainHTML bool) {
	raw, cut := mailInput(m.Text)
	text, padded := cleanMailText(raw)
	text = mailLimit(text, cut)
	rendered := plain(m.HTML)
	if text == "" && rendered == "" {
		return "Без текста", "", false
	}
	if text == "" {
		return rendered, "", true
	}
	if rendered == "" || strings.Join(strings.Fields(text), " ") == strings.Join(strings.Fields(rendered), " ") {
		return text, "", false
	}
	// A short teaser followed by padding is common in the text/plain part.
	// Keep both distinct versions, with the full message first.
	n := utf8.RuneCountInString(text)
	if padded && n <= 300 || n <= 180 && utf8.RuneCountInString(rendered) > max(2*n, 80) {
		return rendered, text, true
	}
	return text, rendered, false
}

func mailAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return strings.TrimSpace(a.Val)
		}
	}
	return ""
}

func mailHidden(n *html.Node) bool {
	switch n.Data {
	case "head", "title", "style", "script", "noscript", "template", "iframe", "object", "embed", "svg", "canvas", "audio", "video", "input", "button", "select", "textarea":
		return true
	}
	for _, a := range n.Attr {
		switch a.Key {
		case "hidden":
			return true
		case "aria-hidden":
			if strings.EqualFold(strings.TrimSpace(a.Val), "true") {
				return true
			}
		case "id", "class":
			for _, name := range strings.Fields(strings.ToLower(a.Val)) {
				name = strings.ReplaceAll(strings.ReplaceAll(name, "-", ""), "_", "")
				if strings.Contains(name, "preheader") || name == "previewtext" || name == "hidden" || name == "sronly" || name == "visuallyhidden" || name == "displaynone" {
					return true
				}
			}
		case "width", "height":
			if n.Data == "img" && mailPixel(a.Val) {
				return true
			}
		case "style":
			for decl := range strings.SplitSeq(strings.ToLower(a.Val), ";") {
				key, value, ok := strings.Cut(decl, ":")
				if !ok {
					continue
				}
				value, _, _ = strings.Cut(value, "!")
				value = strings.TrimSpace(value)
				switch strings.TrimSpace(key) {
				case "display":
					if value == "none" {
						return true
					}
				case "visibility":
					if value == "hidden" || value == "collapse" {
						return true
					}
				case "mso-hide":
					if value == "all" {
						return true
					}
				case "opacity", "max-height":
					if value == "0" || value == "0px" || value == "0%" || value == "0.0" {
						return true
					}
				case "width", "height":
					if n.Data == "img" && mailPixel(value) {
						return true
					}
				}
			}
		}
	}
	return false
}

func mailPixel(value string) bool {
	size, e := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), "px")), 64)
	return e == nil && size >= 0 && size <= 1
}

func mailHTTPS(raw string) bool { return webLink(raw, false) }

func webLink(raw string, allowHTTP bool) bool {
	https := len(raw) >= 9 && strings.EqualFold(raw[:8], "https://")
	http := allowHTTP && len(raw) >= 8 && strings.EqualFold(raw[:7], "http://")
	if (!https && !http) || len(raw) > 8192 || !utf8.ValidString(raw) ||
		strings.ContainsAny(raw, "\\<>\"") || strings.IndexFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}) >= 0 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.HasSuffix(u.Host, ":") || strings.Contains(u.Host, "%") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return false
		}
	}
	return true
}

type mailLinkTarget struct{ Label, URL string }

func mailLinks(raw string) []mailLinkTarget {
	raw, _ = mailInput(raw)
	if raw == "" {
		return nil
	}
	root, err := html.Parse(strings.NewReader(raw))
	if err != nil {
		return nil
	}
	var links []mailLinkTarget
	seen := make(map[string]bool)
	nodes := 32_768
	var visit func(*html.Node)
	visit = func(n *html.Node) {
		nodes--
		if n.Type != html.ElementNode && n.Type != html.DocumentNode || mailHidden(n) {
			return
		}
		if n.Data == "a" {
			href := mailAttr(n, "href")
			if !mailHTTPS(href) || seen[href] {
				return
			}
			var label mailRenderer
			label.walk(n, false)
			text := mailPreview(label.b.String())
			if text == "" {
				return
			}
			if strings.HasPrefix(strings.ToLower(text), "https://") || strings.HasPrefix(strings.ToLower(text), "http://") {
				text = "Открыть ссылку"
			}
			if utf8.RuneCountInString(text) > 160 {
				text = string([]rune(text)[:159]) + "…"
			}
			seen[href] = true
			links = append(links, mailLinkTarget{text, href})
			return
		}
		for child := n.FirstChild; child != nil && nodes > 0 && len(links) < 100; child = child.NextSibling {
			visit(child)
		}
	}
	visit(root)
	return links
}

// Delayed whitespace keeps inline formatting inside a word intact and avoids
// empty rows from nested layout tables. No CSS engine or resource loader.
type mailRenderer struct {
	b      strings.Builder
	breaks int
	space  bool
	cell   bool
	inCell bool
	layout bool
}

func (r *mailRenderer) line(n int) {
	r.breaks = max(r.breaks, n)
}
func (r *mailRenderer) write(s string) {
	if s == "" {
		return
	}
	if r.b.Len() > 0 {
		if r.cell {
			r.b.WriteString(" | ")
		} else if r.breaks > 0 {
			r.b.WriteString("\n\n"[:r.breaks])
		} else if r.space {
			r.b.WriteByte(' ')
		}
	}
	r.breaks = 0
	r.cell = false
	r.space = false
	r.b.WriteString(s)
}
func (r *mailRenderer) text(s string) {
	if s == "" {
		return
	}
	first, _ := utf8.DecodeRuneInString(s)
	r.space = r.space || unicode.IsSpace(first)
	for word := range strings.FieldsSeq(s) {
		if r.b.Len() > mailRuneLimit*4 {
			return
		}
		r.write(word)
		r.space = true
	}
	last, _ := utf8.DecodeLastRuneInString(s)
	r.space = unicode.IsSpace(last)
}

func (r *mailRenderer) walk(n *html.Node, pre bool) {
	if r.b.Len() > mailRuneLimit*4 {
		return
	}
	if n.Type == html.TextNode {
		if r.inCell && !pre && strings.TrimFunc(n.Data, func(c rune) bool {
			return c == '|' || unicode.IsSpace(c) || mailInvisible(c)
		}) == "" {
			if n.Data != "" {
				r.space = true
			}
			return
		}
		if pre {
			r.write(n.Data)
		} else {
			r.text(n.Data)
		}
		return
	}
	if n.Type != html.ElementNode && n.Type != html.DocumentNode || mailHidden(n) {
		return
	}
	gap := 0
	switch n.Data {
	case "br":
		r.line(min(2, r.breaks+1))
		return
	case "hr":
		r.line(2)
		return
	case "img":
		if alt := mailAttr(n, "alt"); alt != "" {
			r.space = true
			r.text(alt)
			r.space = true
		}
		return
	case "p", "h1", "h2", "h3", "h4", "h5", "h6", "blockquote", "pre", "section", "article":
		gap = 2
	case "div", "ul", "ol", "li", "table", "tr", "header", "footer", "address", "dl", "dt", "dd":
		gap = 1
	}
	if n.Data == "p" && n.Parent != nil && n.Parent.Data == "li" {
		if n.PrevSibling != nil && n.PrevSibling.Type == html.ElementNode {
			r.line(1)
		}
		gap = 0
	}
	r.line(gap)
	start := r.b.Len()
	number := 1
	if n.Data == "ol" {
		if v, e := strconv.Atoi(mailAttr(n, "start")); e == nil {
			number = v
		}
	}
	if n.Data == "table" {
		old := r.layout
		defer func() { r.layout = old }()
		role := strings.ToLower(mailAttr(n, "role"))
		r.layout = role == "presentation" || role == "none" || r.inCell
		if r.inCell {
			r.cell = false
		}
	}
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.ElementNode && child.Data == "li" {
			if mailHidden(child) {
				continue
			}
			r.line(1)
			if n.Data == "ol" {
				r.write(strconv.Itoa(number) + ".")
				number++
			} else {
				r.write("•")
			}
			r.space = true
			for item := child.FirstChild; item != nil; item = item.NextSibling {
				r.walk(item, pre)
			}
			r.line(1)
			continue
		}
		if child.Type == html.ElementNode && (child.Data == "th" || child.Data == "td") {
			if mailHidden(child) {
				continue
			}
			// Delay a column separator until the cell emits visible content.
			// Layout tables stack their cells like blocks, including nested tables.
			previous, inCell := r.cell, r.inCell
			if r.b.Len() > start {
				if r.layout {
					r.line(1)
				} else {
					r.cell = true
				}
			}
			r.inCell = true
			r.walk(child, pre)
			r.cell, r.inCell = previous, inCell
			continue
		}
		r.walk(child, pre || n.Data == "pre")
	}
	r.line(gap)
}

func plain(s string) string {
	if s == "" {
		return ""
	}
	raw, cut := mailInput(s)
	root, err := html.Parse(strings.NewReader(raw))
	if err != nil {
		return ""
	}
	var r mailRenderer
	r.walk(root, false)
	result, _ := cleanMailText(r.b.String())
	return mailLimit(result, cut || r.b.Len() > mailRuneLimit*4)
}
