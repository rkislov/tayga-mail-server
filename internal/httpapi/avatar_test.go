package httpapi

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/mattermost"
)

func TestLargeAvatarIsSharedWithMattermost(t *testing.T) {
	f := newFileFixture(t)
	source := image.NewRGBA(image.Rect(0, 0, 1024, 1024))
	random := rand.New(rand.NewSource(42))
	_, _ = random.Read(source.Pix)
	var input bytes.Buffer
	if err := png.Encode(&input, source); err != nil {
		t.Fatal(err)
	}
	if input.Len() <= 2<<20 {
		t.Fatalf("test image must exceed the old upload limit, got %d bytes", input.Len())
	}

	f.call(0, http.MethodPut, "/api/v1/me/avatar", input.String(), http.StatusOK)
	saved := f.call(0, http.MethodGet, "/api/v1/me/avatar", "", http.StatusOK).Body.Bytes()
	config, err := png.DecodeConfig(bytes.NewReader(saved))
	if err != nil || config.Width != 256 || config.Height != 256 {
		t.Fatalf("stored portrait size %dx%d: %v", config.Width, config.Height, err)
	}

	mm := mattermost.New(f.s.store, f.s.authn, f.s.log, f.s.cfg.HTTP.PublicURL)
	user := "/api/v4/users/" + chat.ID(f.users[0])
	callMM := func(path, etag string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+f.tokens[1])
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		res := httptest.NewRecorder()
		mm.ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("%s: expected %d, got %d: %s", path, status, res.Code, res.Body.String())
		}
		return res
	}
	var profile struct {
		LastPictureUpdate int64 `json:"last_picture_update"`
	}
	response := callMM(user, "", http.StatusOK)
	if err := json.Unmarshal(response.Body.Bytes(), &profile); err != nil || profile.LastPictureUpdate == 0 {
		t.Fatalf("Mattermost image version missing: %v", err)
	}
	photo := callMM(user+"/image", "", http.StatusOK)
	if !bytes.Equal(photo.Body.Bytes(), saved) || photo.Header().Get("ETag") == "" {
		t.Fatal("Mattermost must serve the saved Tayga portrait with a cache validator")
	}
	callMM(user+"/image", photo.Header().Get("ETag"), http.StatusNotModified)
	f.call(0, http.MethodDelete, "/api/v1/me/avatar", "", http.StatusOK)
	fallback := callMM(user+"/image", photo.Header().Get("ETag"), http.StatusOK)
	if bytes.Equal(fallback.Body.Bytes(), saved) {
		t.Fatal("removal must invalidate the previous avatar in Mattermost")
	}
}
