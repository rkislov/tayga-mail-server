package mattermost

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"net/http"
	"strings"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/storage"
)

//go:embed desktop_products.js
var desktopProductsBundle []byte

//go:embed channel_web.js
var channelWebBundle []byte

//go:embed desktopicons/*.png
var desktopProductIcons embed.FS

const channelWebPluginID = "tms-channel-tools"

const desktopProductPrefix = "tms-desktop-"
const desktopProductToken = "TMSDESKTOPPRODUCT"
const desktopProductCSRF = "TMSDESKTOPCSRF"

var desktopProductKinds = [...]string{"agents", "playbooks", "boards"}

func desktopProductManifests() []*model.Manifest {
	manifests := make([]*model.Manifest, 0, len(desktopProductKinds)+1)
	for _, kind := range desktopProductKinds {
		id := desktopProductPrefix + kind
		manifests = append(manifests, &model.Manifest{
			Id: id, Name: "Tayga " + kind, Version: "1.2.2",
			Webapp: &model.ManifestWebapp{BundlePath: "/static/plugins/" + id + "/main.js"},
		})
	}
	return append(manifests, &model.Manifest{
		Id: channelWebPluginID, Name: "Tayga channel tools", Version: "1.0.0",
		Webapp: &model.ManifestWebapp{BundlePath: "/static/plugins/" + channelWebPluginID + "/main.js"},
	})
}

func desktopProductAsset(id, name string) ([]byte, string) {
	if id == channelWebPluginID && name == "main.js" {
		return channelWebBundle, "application/javascript; charset=utf-8"
	}
	for _, kind := range desktopProductKinds {
		if id != desktopProductPrefix+kind {
			continue
		}
		switch name {
		case "main.js":
			return desktopProductsBundle, "application/javascript; charset=utf-8"
		case "icon.png":
			icon, _ := desktopProductIcons.ReadFile("desktopicons/" + kind + ".png")
			return icon, "image/png"
		}
	}
	return nil, ""
}

func (s *API) launchDesktopProduct(w http.ResponseWriter, r *http.Request, u *storage.User, token string) {
	if r.Method != http.MethodPost {
		wrongMethod(w)
		return
	}
	if u.AuthSource == "bot" || u.AuthSource == "federated" {
		s.failure(w, chat.ErrForbidden)
		return
	}
	var choice struct {
		Kind string `json:"kind"`
	}
	if !decode(w, r, &choice) {
		return
	}
	pluginID := ""
	switch choice.Kind {
	case "boards":
		pluginID = "focalboard"
	case "playbooks":
		pluginID = "playbooks"
	default:
		s.failure(w, chat.ErrInvalid)
		return
	}
	rt, err := s.pluginRuntimeForScope(r.Context(), userScope(u))
	if err != nil {
		fail(w, 503, "tms.products.unavailable", "Product is unavailable for this domain")
		return
	}
	available := false
	for _, manifest := range rt.Webapp() {
		if manifest.Id == pluginID {
			available = true
			break
		}
	}
	if !available {
		fail(w, 404, "tms.products.unavailable", "Product is unavailable for this domain")
		return
	}
	var entropy [32]byte
	if _, err = rand.Read(entropy[:]); err != nil {
		s.failure(w, err)
		return
	}
	base := "/mm/" + chat.ID(userScope(u).Key())
	for name, value := range map[string]string{desktopProductToken: token, desktopProductCSRF: hex.EncodeToString(entropy[:])} {
		http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: base + "/", HttpOnly: name == desktopProductToken, Secure: r.TLS != nil || strings.HasPrefix(s.siteURL, "https://"), SameSite: http.SameSiteStrictMode})
	}
	write(w, 200, map[string]string{"url": base + "/" + choice.Kind + "?desktop=1"})
}

// The desktop capability is scoped to plugin routes and never exposed in the
// page or accepted as the browser's primary session. Explicit CSRF proof also
// prevents a stale Tayga Mail bearer header from selecting the wrong account.
func desktopProductBearer(r *http.Request) (string, bool) {
	header := r.Header.Get("X-TMS-Desktop-CSRF")
	if header == "" {
		return "", false
	}
	csrf, err := r.Cookie(desktopProductCSRF)
	if err != nil || !sameOrigin(r) || subtle.ConstantTimeCompare([]byte(header), []byte(csrf.Value)) != 1 {
		return "", true
	}
	token, err := r.Cookie(desktopProductToken)
	if err != nil {
		return "", true
	}
	return token.Value, true
}

func (s *API) desktopSpaces(w http.ResponseWriter, r *http.Request, u *storage.User) {
	if r.Method != http.MethodGet {
		wrongMethod(w)
		return
	}
	spaces, err := s.store.ListFileSpaces(r.Context(), u.ID)
	if err != nil {
		s.failure(w, err)
		return
	}
	out := []map[string]string{}
	for _, space := range spaces {
		if space.TenantID == u.TenantID && (space.Rights == "write" || space.Rights == "manage") {
			out = append(out, map[string]string{"id": space.ID, "name": space.Name})
		}
	}
	write(w, 200, out)
}
