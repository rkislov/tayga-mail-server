package main

import (
	"fmt"
	"strings"
	"testing"
)

func samplePDF() []byte {
	var b strings.Builder
	b.WriteString("%PDF-1.4\n")
	offsets := []int{}
	stream := "0 0 1 rg 0 0 200 300 re f\n"
	for i, text := range []string{"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>", "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 300] /Resources << >> /Contents 5 0 R >>", "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 300 200] /Resources << >> >>", fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(stream), stream)} {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, text)
	}
	xref := b.Len()
	b.WriteString("xref\n0 6\n0000000000 65535 f \n")
	for _, offset := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref)
	return []byte(b.String())
}
func TestFilePreview(t *testing.T) {
	for i := range 2 {
		page, err := previewPage(t.Context(), "План.PDF", samplePDF(), i)
		if err != nil {
			t.Fatal(err)
		}
		bounds := page.pic.Bounds()
		if page.count != 2 || (bounds.Dx() > bounds.Dy()) != (i == 1) {
			t.Fatal(page.count, bounds)
		}
		r, _, blue, _ := page.pic.At(50, 50).RGBA()
		if i == 0 && (r > 500 || blue < 61000) {
			t.Fatal("missing content")
		}
	}
	for _, name := range []string{"bad.pdf", "bad.png", "bad.svg"} {
		if _, err := previewPage(t.Context(), name, []byte("not an image"), 0); err == nil {
			t.Fatal(name)
		}
	}
	for _, name := range []string{"tayga.png", "forest.jpg"} {
		if pic, e := previewPage(t.Context(), name, asset(name).Content(), 0); e != nil || pic.count != 1 {
			t.Fatal(name, e)
		}
	}
}
