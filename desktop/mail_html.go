package main

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/jpeg"
	"image/png"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/idna"
)

// Build a fresh document. No sender-provided markup, event handler, stylesheet,
// base, resource hint or arbitrary attribute is copied into the output.
func mailHTML(raw string, pictures map[string]string) string {
	if len(raw) == 0 || len(raw) > 2<<20 || strings.Count(raw, "<") > 48000 {
		return ""
	}
	root, err := html.Parse(strings.NewReader(raw))
	if err != nil {
		return ""
	}
	doc := mailPage{pictures: pictures, pixels: 4_000_000, images: 6, nodes: 32000}
	if !doc.render(root, 0, false) || doc.nodes < 0 || doc.Len() > 17<<20 {
		return ""
	}
	sources := "data:"
	return `<!doctype html><html><head><meta charset="utf-8">
<meta http-equiv="x-dns-prefetch-control" content="off">
<meta name="referrer" content="no-referrer">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'none'; style-src 'unsafe-inline'; img-src ` + sources + `; font-src 'none'; connect-src 'none'; media-src 'none'; object-src 'none'; frame-src 'none'; base-uri 'none'; form-action 'none'">
<meta name="viewport" content="width=device-width,initial-scale=1">
<style>
*{box-sizing:border-box;max-width:100%!important;min-width:0!important}
html,body{margin:0;padding:0;background:#fff;color:#17233a;overflow-wrap:anywhere;-webkit-text-size-adjust:100%}
body{font:15px/1.5 -apple-system,BlinkMacSystemFont,sans-serif;padding:12px}
table{width:100%;table-layout:fixed;border-collapse:collapse;border-spacing:0}
td,th{vertical-align:top;word-break:normal;overflow-wrap:anywhere}
img{height:auto!important;vertical-align:middle;object-fit:contain}
a{color:#006e57;text-decoration:underline}
p{margin:.5em 0}blockquote{margin:8px 0;border-left:3px solid #cbd5e1;padding-left:12px}
pre{white-space:pre-wrap;overflow-wrap:anywhere}
.img-alt{display:inline-block;font:13px/1.35 -apple-system,sans-serif;padding:3px 7px;border-radius:6px;color:#475569;background:#f1f5f9}
@media(max-width:550px){td,th,div{padding-inline:3px!important;margin-inline:0!important}}
</style></head><body>` + doc.String() + "</body></html>"
}

type mailPage struct {
	bytes.Buffer
	pictures              map[string]string
	pixels, images, nodes int
}

func (d *mailPage) render(n *html.Node, depth int, pre bool) bool {
	d.nodes--
	if d.nodes < 0 || depth > 128 || d.Len() > 17<<20 {
		d.nodes = -1
		return false
	}
	if n.Type == html.TextNode {
		text, _ := cleanMailText(n.Data)
		if text == "" {
			if n.Data != "" {
				d.WriteByte(' ')
			}
			return false
		}
		if !pre {
			first, _ := utf8.DecodeRuneInString(n.Data)
			last, _ := utf8.DecodeLastRuneInString(n.Data)
			if unicode.IsSpace(first) {
				d.WriteByte(' ')
			}
			d.WriteString(html.EscapeString(text))
			if unicode.IsSpace(last) {
				d.WriteByte(' ')
			}
		} else {
			if strings.TrimSpace(n.Data) == text {
				text = n.Data
			}
			d.WriteString(html.EscapeString(text))
		}
		return true
	}
	if n.Type != html.DocumentNode && n.Type != html.ElementNode || n.Namespace != "" || mailHidden(n) {
		return false
	}
	tag := n.Data
	switch tag {
	case "form", "fieldset", "math", "link", "meta", "base", "source", "track", "map", "area", "noscript", "applet", "frameset", "frame":
		return false
	case "img":
		return d.picture(n)
	case "br", "wbr", "hr":
		d.WriteString("<" + tag + ">")
		return false
	case "a", "b", "strong", "i", "em", "u", "s", "del", "sub", "sup", "small", "mark", "span", "div", "p", "pre", "code", "blockquote", "ul", "ol", "li", "dl", "dt", "dd", "h1", "h2", "h3", "h4", "h5", "h6", "header", "footer", "address", "section", "article", "table", "thead", "tbody", "tfoot", "tr", "td", "th", "caption", "center":
	case "font":
		tag = "span"
	default:
		tag = "" // Preserve text of otherwise unknown wrappers.
	}
	start := d.Len()
	if tag != "" {
		d.WriteString("<" + tag)
		if tag == "a" {
			if href := mailAttr(n, "href"); mailHTTPS(href) {
				d.attr("href", href)
				d.attr("rel", "noreferrer noopener nofollow")
			}
		}
		if tag == "td" || tag == "th" {
			for _, key := range []string{"colspan", "rowspan"} {
				if v, e := strconv.Atoi(mailAttr(n, key)); e == nil && v > 1 && v <= 32 {
					d.attr(key, strconv.Itoa(v))
				}
			}
		}
		if dir := mailAttr(n, "dir"); dir == "rtl" || dir == "ltr" || dir == "auto" {
			d.attr("dir", dir)
		}
		if style := mailInline(n); style != "" {
			d.attr("style", style)
		}
		d.WriteByte('>')
	}
	visible := false
	for child := n.FirstChild; child != nil && d.nodes >= 0; child = child.NextSibling {
		if d.render(child, depth+1, pre || tag == "pre") {
			visible = true
		}
	}
	if !visible {
		// Discard empty table rows, spacer cells and wrappers left by blocked images.
		d.Truncate(start)
		return false
	}
	if tag != "" {
		d.WriteString("</" + tag + ">")
	}
	return true
}

func (d *mailPage) attr(key, value string) {
	d.WriteString(" " + key + "=\"" + html.EscapeString(value) + "\"")
}

var (
	mailColor      = regexp.MustCompile(`^(?:#[0-9a-f]{3,8}|[a-z]{3,24}|rgba?\([0-9.% ,]{5,48}\))$`)
	mailLength     = regexp.MustCompile(`^(?:0|[0-9]{1,2}(?:\.[0-9]{1,2})?(?:px|pt)|[0-3](?:\.[0-9]{1,2})?(?:em|rem))$`)
	mailBorder     = regexp.MustCompile(`^[0-9]px (?:solid|dashed|dotted) (?:#[0-9a-f]{3,8}|[a-z]{3,24})$`)
	mailLineHeight = regexp.MustCompile(`^[12](?:\.[0-9]{1,2})?$`)
)

func mailCSSValue(key, value string) bool {
	switch key {
	case "color", "background-color", "border-color":
		return mailColor.MatchString(value)
	case "font-weight":
		return value == "bold" || value == "normal" || len(value) == 3 && value[0] >= '1' && value[0] <= '9' && value[1:] == "00"
	case "font-style":
		return value == "italic" || value == "normal"
	case "text-align":
		return value == "left" || value == "right" || value == "center" || value == "justify"
	case "vertical-align":
		return value == "top" || value == "middle" || value == "bottom" || value == "baseline"
	case "text-decoration":
		return value == "underline" || value == "line-through"
	case "line-height":
		return mailLineHeight.MatchString(value) || mailLength.MatchString(value) && value != "0"
	case "font-size":
		return mailLength.MatchString(value) && value != "0"
	case "border", "border-top", "border-bottom", "border-left", "border-right":
		return mailBorder.MatchString(value)
	case "padding", "padding-left", "padding-right", "padding-top", "padding-bottom", "margin", "margin-top", "margin-bottom", "margin-left", "margin-right", "border-radius":
		values := strings.Fields(value)
		if len(values) < 1 || len(values) > 4 {
			return false
		}
		for _, v := range values {
			if !mailLength.MatchString(v) {
				return false
			}
		}
		return true
	}
	return false
}

func mailInline(n *html.Node) string {
	var style strings.Builder
	add := func(key, val string) {
		if len(val) > 96 || style.Len() > 512 {
			return
		}
		val = strings.ToLower(strings.TrimSpace(val))
		if key == "background" {
			key = "background-color"
		}
		if mailCSSValue(key, val) {
			style.WriteString(key + ":" + val + ";")
		}
	}
	add("text-align", mailAttr(n, "align"))
	add("vertical-align", mailAttr(n, "valign"))
	add("background-color", mailAttr(n, "bgcolor"))
	add("color", mailAttr(n, "color"))
	if raw := mailAttr(n, "style"); len(raw) <= 4096 {
		for decl := range strings.SplitSeq(raw, ";") {
			if key, val, ok := strings.Cut(decl, ":"); ok {
				add(strings.ToLower(strings.TrimSpace(key)), val)
			}
		}
	}
	return style.String()
}

// Narrow the HTTPS rule for subresources. Reject single-label, private, numeric
// and local host spellings before asking the resolver. The dialer checks resolved IPs again.
func mailImageHTTPS(raw string) bool {
	if !mailHTTPS(raw) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		return addr.IsGlobalUnicast() && !addr.IsPrivate() && addr.Zone() == ""
	}
	name, err := idna.Lookup.ToASCII(host)
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	if err != nil || !strings.Contains(name, ".") || strings.HasSuffix(name, ".localhost") || strings.HasSuffix(name, ".local") || strings.HasSuffix(name, ".internal") {
		return false
	}
	tld := name[strings.LastIndexByte(name, '.')+1:]
	return len(tld) >= 2 && tld[0] >= 'a' && tld[0] <= 'z'
}

func (d *mailPage) picture(n *html.Node) bool {
	src := mailAttr(n, "src")
	var safe string
	if strings.HasPrefix(strings.ToLower(src[:min(5, len(src))]), "data:") {
		safe = d.inlineImage(src)
	} else if uri := d.pictures[src]; strings.HasPrefix(uri, "data:image/") && len(uri)+d.Len() < 16<<20 {
		safe = uri
	}
	alt := mailPreview(mailAttr(n, "alt"))
	if safe == "" {
		if alt == "" {
			return false
		}
		d.WriteString(`<span class="img-alt">` + html.EscapeString(alt) + "</span>")
		return true
	}
	d.WriteString("<img")
	d.attr("src", safe)
	d.attr("alt", alt)
	d.attr("referrerpolicy", "no-referrer")
	if width, e := strconv.Atoi(mailAttr(n, "width")); e == nil && width > 1 && width <= 2048 {
		d.attr("width", strconv.Itoa(width))
	}
	d.WriteByte('>')
	return true
}

// Decode and re-encode only bounded raster images. This strips metadata, extra
// GIF frames, appended data and format ambiguity before passing bytes to WebKit.
func (d *mailPage) inlineImage(src string) string {
	header, body, ok := strings.Cut(src, ",")
	if !ok || len(header) > 32 || len(body) > base64.StdEncoding.EncodedLen(1<<20) || d.images == 0 || d.pixels <= 0 {
		return ""
	}
	header = strings.ToLower(header)
	switch header {
	case "data:image/png;base64", "data:image/jpeg;base64", "data:image/gif;base64", "data:image/webp;base64":
	default:
		return ""
	}
	d.images--
	data, err := base64.StdEncoding.DecodeString(body)
	if err != nil || len(data) > 1<<20 {
		return ""
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || header != "data:image/"+format+";base64" || cfg.Width <= 1 || cfg.Height <= 1 || cfg.Width > 4096 || cfg.Height > 4096 || cfg.Width*cfg.Height > min(d.pixels, mailPhotoPixels) {
		return ""
	}
	d.pixels -= cfg.Width * cfg.Height
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil || img.Bounds().Dx() <= 1 || img.Bounds().Dy() <= 1 {
		return ""
	}
	var out bytes.Buffer
	if format == "jpeg" && cfg.Width*cfg.Height > 128_000 {
		if jpeg.Encode(&out, img, &jpeg.Options{Quality: 86}) != nil || out.Len() > 1<<20 {
			return ""
		}
		return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(out.Bytes())
	}
	if png.Encode(&out, img) != nil || out.Len() > 1<<20 {
		return ""
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(out.Bytes())
}
