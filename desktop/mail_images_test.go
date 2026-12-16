package main

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
)

func mailTestImage(t *testing.T, format string, w, h int) string {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	var err error
	switch format {
	case "jpeg":
		err = jpeg.Encode(&buf, img, nil)
	case "gif":
		err = gif.Encode(&buf, img, nil)
	default:
		err = png.Encode(&buf, img)
	}
	if err != nil {
		t.Fatal(err)
	}
	return `<img src="data:image/` + format + ";base64," + base64.StdEncoding.EncodeToString(buf.Bytes()) + `">`
}

func TestEmbeddedMailImages(t *testing.T) {
	one := mailTestImage(t, "png", 8, 6)
	raw := one + mailTestImage(t, "jpeg", 9, 6) + mailTestImage(t, "gif", 10, 6) + one
	images := embeddedMailImages(raw)
	if len(images) != 3 {
		t.Fatalf("got %d distinct images", len(images))
	}
	for i, img := range images {
		if img.Bounds().Dx() != 8+i || img.Bounds().Dy() != 6 {
			t.Fatal(img.Bounds())
		}
	}
	if hasRemoteMailImages(raw) {
		t.Fatal("data URI reported as network image")
	}
}

func TestMailImageVisibility(t *testing.T) {
	picture := mailTestImage(t, "png", 8, 8)
	remote := `<IMG SRC="HTTPS://images.example.test/photo.png">`
	hidden := `<div hidden><div></div>` + picture + remote + `</div><span style="display: none !important">` + remote + `</span>
		<img width="1" src="https://example.test/seen"><img style="height:1px" src="http://example.test/seen">
		<img src="file:///not-an-image"><img src="cid:test"><img src="https://"><img src="data:image/svg+xml;base64,YQ==">` +
		mailTestImage(t, "png", 1, 1) + strings.Replace(picture, "png", "jpeg", 1)
	if hasRemoteMailImages(hidden) || len(embeddedMailImages(hidden+remote)) != 0 {
		t.Fatal("hidden, unsupported, mismatched or pixel image accepted")
	}
	if !hasRemoteMailImages(hidden+remote) || !hasRemoteMailImages(`<img src="http://example.test/p">`) {
		t.Fatal("missed visible HTTP(S) image")
	}
}

func TestEmbeddedMailImageBudgets(t *testing.T) {
	small := mailTestImage(t, "png", 8, 8)
	broken := `<img src="data:image/png;base64,!!!!">`
	if len(embeddedMailImages(strings.Repeat(broken, 12)+small)) != 0 {
		t.Fatal("failed attempts must consume the budget")
	}
	if len(embeddedMailImages(mailTestImage(t, "png", 4097, 2)+mailTestImage(t, "png", 2501, 1000))) != 0 {
		t.Fatal("oversized raster accepted")
	}
	if got := embeddedMailImages(mailTestImage(t, "png", 2000, 1000) + mailTestImage(t, "png", 1000, 2000) + small); len(got) != 2 {
		t.Fatalf("pixel budget allowed %d images", len(got))
	}
}
