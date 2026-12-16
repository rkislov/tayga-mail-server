package main

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/url"
	"strings"

	"golang.org/x/image/webp"
	"golang.org/x/net/html"
)

// Scan a bounded prefix without building a second DOM. Only a hidden subtree's
// matching end tag can resume image collection. Void tags have no subtree.
func scanMailImages(raw string, visit func(string) bool) {
	z := html.NewTokenizer(strings.NewReader(raw[:min(len(raw), 6<<20)]))
	z.SetMaxBuf(1536 << 10)
	hidden, depth := "", 0
	for range 32_768 {
		kind := z.Next()
		switch kind {
		case html.ErrorToken:
			return
		case html.EndTagToken:
			if depth != 0 {
				if name, _ := z.TagName(); string(name) == hidden {
					depth--
				}
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, more := z.TagName()
			tag := string(name)
			if depth != 0 {
				if kind == html.StartTagToken && tag == hidden {
					depth++
				}
				continue
			}
			n := html.Node{Type: html.ElementNode, Data: tag}
			for more {
				if len(n.Attr) >= 64 {
					return
				}
				key, value, next := z.TagAttr()
				n.Attr = append(n.Attr, html.Attribute{Key: string(key), Val: string(value)})
				more = next
			}
			if mailHidden(&n) {
				switch tag {
				case "area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "param", "source", "track", "wbr":
				default:
					if kind == html.StartTagToken {
						hidden, depth = tag, 1
					}
				}
			} else if tag == "img" && visit(mailAttr(&n, "src")) {
				return
			}
		}
	}
}

func hasRemoteMailImages(raw string) bool {
	found := false
	scanMailImages(raw, func(src string) bool {
		if len(src) <= 8192 {
			u, err := url.Parse(src)
			found = err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != ""
		}
		return found
	})
	return found
}

const mailPhotoPixels = 2_500_000

func embeddedMailImages(raw string) []image.Image {
	var images []image.Image
	// Charge malformed payloads too. Limit encoded bytes before base64 decoding,
	// then reserve pixels before allocating the raster (up to 8 bytes/pixel).
	attempts, encoded, pixels := 12, 4<<20, 4_000_000
	seen := make(map[string]bool)
	scanMailImages(raw, func(src string) bool {
		header, body, ok := strings.Cut(src, ",")
		if !ok || len(header) > 32 {
			return false
		}
		var config func(io.Reader) (image.Config, error)
		var decode func(io.Reader) (image.Image, error)
		switch strings.ToLower(header) {
		case "data:image/png;base64":
			config, decode = png.DecodeConfig, png.Decode
		case "data:image/jpeg;base64":
			config, decode = jpeg.DecodeConfig, jpeg.Decode
		case "data:image/webp;base64":
			config, decode = webp.DecodeConfig, webp.Decode
		case "data:image/gif;base64":
			config, decode = gif.DecodeConfig, gif.Decode // first frame only
		default:
			return false
		}
		if attempts == 0 || len(body) > encoded {
			return true
		}
		attempts--
		encoded -= len(body)
		if len(body) > base64.StdEncoding.EncodedLen(1<<20) || seen[body] {
			return false
		}
		seen[body] = true
		data, err := base64.StdEncoding.DecodeString(body)
		if err != nil || len(data) > 1<<20 {
			return false
		}
		cfg, err := config(bytes.NewReader(data))
		if err != nil || cfg.Width <= 1 || cfg.Height <= 1 || cfg.Width > 4096 || cfg.Height > 4096 {
			return false
		}
		size := cfg.Width * cfg.Height
		if size > min(pixels, mailPhotoPixels) {
			return false
		}
		pixels -= size
		img, err := decode(bytes.NewReader(data))
		if err == nil && img.Bounds().Dx() > 1 && img.Bounds().Dy() > 1 {
			images = append(images, img)
		}
		return len(images) >= 6 || pixels == 0 || attempts == 0
	})
	return images
}
