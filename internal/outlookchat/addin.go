// Package outlookchat provides the optional Outlook read-form command for
// choosing a colleague. Sending messages stays in the authenticated web client.
package outlookchat

import (
	"bytes"
	"context"
	"embed"
	"encoding/xml"
	"image"
	"image/png"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/tayga/tms/internal/frontend"
	"github.com/tayga/tms/internal/mmsettings"
	"github.com/tayga/tms/internal/storage"
	"golang.org/x/image/draw"
)

const ID = "67597d52-a970-4987-85d5-582a86476e68"

//go:embed manifest.xml
var manifest string

//go:embed panel.html panel.css panel.js
var assets embed.FS

func Manifest(publicURL string) []byte {
	origin := Origin(publicURL)
	if origin == "" {
		return nil
	}
	return []byte(strings.NewReplacer("{{ID}}", ID, "{{Origin}}", origin).Replace(manifest))
}

// MailboxManifest is shared by the profile and EWS. Previously installed
// copies must stop launching when access or the configured origin changes.
func MailboxManifest(ctx context.Context, store storage.Driver, u *storage.User, publicURL string, enabled bool) []byte {
	if !enabled || u == nil || !u.Enabled || u.TenantID == "" || u.DomainID == "" {
		return nil
	}
	switch u.AuthSource {
	case "local", "ldap", "oidc":
	default:
		return nil
	}
	policy := mmsettings.Service{Store: store, Defaults: mmsettings.Defaults{Enabled: true}}
	resolved, err := policy.Resolve(ctx, mmsettings.Scope{TenantID: u.TenantID, DomainID: u.DomainID})
	if err != nil || !resolved.Enabled || !storage.ServiceAllowed(ctx, store, u, "mattermost") {
		return nil
	}
	return Manifest(publicURL)
}

// MatchesInstallation accepts only exact bundled copies for the same origin.
// The first release used the command's 80px image for the 128px store icon.
// Its permissions, activation rules and destinations are unchanged.
func MatchesInstallation(raw, current []byte) bool {
	if len(current) == 0 || len(raw) == 0 {
		return false
	}
	if bytes.Equal(raw, current) {
		return true
	}
	previous := bytes.Replace(current, []byte("<Version>1.0.0.1</Version>"), []byte("<Version>1.0.0.0</Version>"), 1)
	previous = bytes.Replace(previous, []byte("/outlook/chat/icon-128.png"), []byte("/outlook/chat/icon-80.png"), 1)
	return bytes.Equal(raw, previous)
}

// Managed recognizes the exact bundled template, including installations
// made before a server URL change. The ID alone is not proof of ownership.
func Managed(raw []byte) bool {
	var doc struct {
		Support struct {
			URL string `xml:"DefaultValue,attr"`
		} `xml:"SupportUrl"`
	}
	if len(raw) == 0 || xml.Unmarshal(raw, &doc) != nil {
		return false
	}
	return MatchesInstallation(raw, Manifest(doc.Support.URL))
}

var icons = sync.OnceValue(func() map[string][]byte {
	files := make(map[string][]byte)
	icon, err := frontend.Dist.ReadFile("dist/mobile/icon-192.png")
	if err != nil {
		return files
	}
	im, err := png.Decode(bytes.NewReader(icon))
	if err != nil {
		return files
	}
	for _, size := range []int{16, 32, 64, 80, 128} {
		dst := image.NewRGBA(image.Rect(0, 0, size, size))
		draw.CatmullRom.Scale(dst, dst.Bounds(), im, im.Bounds(), draw.Src, nil)
		var b bytes.Buffer
		if png.Encode(&b, dst) == nil {
			files["icon-"+strconv.Itoa(size)+".png"] = b.Bytes()
		}
	}
	return files
})

// Serve only public add-in assets. This endpoint consumes no mailbox, login
// cookie or user-supplied server name. Restrict Office.js to this pane.
func Serve(w http.ResponseWriter, r *http.Request, publicURL string) {
	origin := Origin(publicURL)
	if origin == "" {
		http.NotFound(w, r)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/outlook/chat/")
	var content []byte
	var mime string
	switch name {
	case "manifest.xml":
		content = Manifest(origin)
		mime = "application/xml; charset=utf-8"
		w.Header().Set("Content-Disposition", `attachment; filename="tayga-chat.xml"`)
	case "panel":
		content, _ = assets.ReadFile("panel.html")
		mime = "text/html; charset=utf-8"
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self' https://officeapis.public.onecdn.static.microsoft; style-src 'self'; img-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'self' https://outlook.office.com https://outlook.office365.com https://outlook.cloud.microsoft")
	case "panel.css":
		content, _ = assets.ReadFile(name)
		mime = "text/css; charset=utf-8"
	case "panel.js":
		content, _ = assets.ReadFile(name)
		mime = "application/javascript; charset=utf-8"
	default:
		content = icons()[name]
		mime = "image/png"
	}
	if len(content) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	// Office requires cacheable command images. Only the public, fixed
	// images are shared. Do not cache the tenant's XML or pane assets.
	if mime == "image/png" {
		w.Header().Set("Cache-Control", "public, max-age=86400")
	} else {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Length", strconv.Itoa(len(content)))
	if r.Method != http.MethodHead {
		w.Write(content)
	}
}
