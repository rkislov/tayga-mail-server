package frontend

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andybalholm/brotli"
)

// Only immutable, embedded files get variants. Never cache requests, templates
// with user data, or URL/query strings supplied by a client.
type representation struct {
	body []byte
	etag string
}

type variants map[string]func() (representation, error)

func encodedAssets(files fs.FS, index, mobile []byte) map[string]variants {
	assets := make(map[string]variants)
	add := func(url string, open func() ([]byte, error)) {
		assets[url] = variants{}
		for _, encoding := range []string{"br", "gzip"} {
			assets[url][encoding] = sync.OnceValues(func() (representation, error) {
				raw, err := open()
				if err != nil {
					return representation{}, err
				}
				var out bytes.Buffer
				var w io.WriteCloser
				if encoding == "br" {
					w = brotli.NewWriterLevel(&out, 5)
				} else {
					w = gzip.NewWriter(&out)
				}
				if _, err := w.Write(raw); err != nil {
					return representation{}, err
				}
				if err := w.Close(); err != nil {
					return representation{}, err
				}
				return representation{out.Bytes(), fmt.Sprintf(`"%x"`, sha256.Sum256(out.Bytes()))}, nil
			})
		}
	}
	add("/", func() ([]byte, error) { return index, nil })
	add("/mobile/", func() ([]byte, error) { return mobile, nil })
	// An unreadable asset is still handled by FileServer on the ordinary path.
	_ = fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Base(name) == "index.html" {
			return nil
		}
		switch path.Ext(name) {
		case ".css", ".js", ".mjs", ".svg", ".json", ".webmanifest", ".txt", ".html", ".xml", ".wasm":
			add("/"+name, func() ([]byte, error) { return fs.ReadFile(files, name) })
		}
		return nil
	})
	return assets
}

// Prefer Brotli on ties. The unencoded representation is the default fallback
// unless identity or the wildcard explicitly excludes it.
func selectEncoding(header string) string {
	q := map[string]float64{}
	for item := range strings.SplitSeq(header, ",") {
		name, params, _ := strings.Cut(item, ";")
		name = strings.ToLower(strings.TrimSpace(name))
		weight := 1.0
		if params != "" {
			key, value, _ := strings.Cut(params, "=")
			n, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			if !strings.EqualFold(strings.TrimSpace(key), "q") || err != nil || !(n >= 0 && n <= 1) {
				n = 0
			}
			weight = n
		}
		switch name {
		case "br", "gzip", "identity", "*":
			q[name] = weight
		}
	}
	best, quality := "", 0.0
	for _, name := range []string{"br", "gzip", "identity"} {
		weight, ok := q[name]
		if !ok {
			if name == "identity" {
				continue
			}
			weight = q["*"]
		}
		if weight > quality {
			best, quality = name, weight
		}
	}
	if best == "" {
		if identity, ok := q["identity"]; ok && identity == 0 {
			return ""
		}
		if wildcard, ok := q["*"]; ok && wildcard == 0 {
			return ""
		}
		return "identity"
	}
	return best
}

func (v variants) serve(w http.ResponseWriter, r *http.Request) bool {
	if v == nil || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}
	w.Header().Add("Vary", "Accept-Encoding")
	encoding := selectEncoding(strings.Join(r.Header.Values("Accept-Encoding"), ","))
	switch encoding {
	case "identity":
		return false
	case "":
		w.WriteHeader(http.StatusNotAcceptable)
		return true
	}
	repr, err := v[encoding]()
	if err != nil {
		return false
	}
	name := r.URL.Path
	if strings.HasSuffix(name, "/") {
		name += "index.html"
	}
	h := w.Header()
	if h.Get("Content-Type") == "" {
		h.Set("Content-Type", mime.TypeByExtension(path.Ext(name)))
	}
	h.Set("Content-Encoding", encoding)
	h.Set("ETag", repr.etag)
	if r.Header.Get("Range") == "" {
		h.Set("Content-Length", strconv.Itoa(len(repr.body)))
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(repr.body))
	return true
}
