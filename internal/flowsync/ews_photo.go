package flowsync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tayga/tms/internal/avatar"
	"github.com/tayga/tms/internal/storage"
)

func exchangePhotoSize(code string) int {
	width, height, ok := strings.Cut(strings.TrimPrefix(strings.ToLower(code), "hr"), "x")
	if !strings.HasPrefix(strings.ToLower(code), "hr") || !ok || width != height {
		return 0
	}
	size, _ := strconv.Atoi(width)
	switch size {
	case 48, 64, 96, 120, 240, 360, 432, 504, 648:
		return size
	default:
		return 0
	}
}

func exchangeThumbnail(ctx context.Context, store storage.Driver, userID string) []byte {
	photo, err := avatar.Get(ctx, store, userID)
	if err != nil || photo.Data == "" {
		return nil
	}
	raw, err := photo.JPEG(96)
	if err != nil {
		return nil
	}
	return raw
}

func (h *ewsHandler) userPhoto(ctx context.Context, viewer *storage.User, email string) (avatar.Image, error) {
	target, err := h.store.ResolveRecipient(ctx, email)
	if errors.Is(err, storage.ErrNotFound) || errors.Is(err, storage.ErrNoRecipients) {
		return avatar.Image{}, nil
	}
	if err != nil {
		return avatar.Image{}, err
	}
	if !mapiVisibleDirectoryUser(viewer, target) {
		return avatar.Image{}, nil
	}
	if target.ID != viewer.ID {
		enabled, err := h.galEnabled(ctx, viewer)
		if err != nil || !enabled {
			return avatar.Image{}, err
		}
	}
	return avatar.Get(ctx, h.store, target.ID)
}

func (h *ewsHandler) getUserPhotoEWS(ctx context.Context, viewer *storage.User, request *protocolNode) (string, error) {
	email := strings.TrimSpace(request.value("Email"))
	size := exchangePhotoSize(request.value("SizeRequested"))
	if email == "" || size == 0 {
		return ewsDirectResponse("GetUserPhoto", "ErrorInvalidRequest", "Email and a supported photo size are required", ""), nil
	}
	photo, err := h.userPhoto(ctx, viewer, email)
	if err != nil {
		return "", err
	}
	if photo.Data == "" {
		return ewsDirectResponse("GetUserPhoto", "ErrorFileNotFound", "User photo not found", ""), nil
	}
	raw, err := photo.JPEG(size)
	if err != nil {
		return "", err
	}
	payload := "<m:HasChanged>true</m:HasChanged><m:PictureData>" + base64.StdEncoding.EncodeToString(raw) + "</m:PictureData>"
	return ewsDirectResponse("GetUserPhoto", "NoError", "", payload), nil
}

func (h *ewsHandler) serveUserPhoto(w http.ResponseWriter, r *http.Request) {
	if t := traceRequest(r); t != nil {
		t.Command = "GetUserPhoto"
	}
	viewer, ok := userFrom(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Allow", "GET, HEAD")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	email := strings.TrimSpace(r.URL.Query().Get("email"))
	size := exchangePhotoSize(r.URL.Query().Get("size"))
	if email == "" || size == 0 {
		http.Error(w, "email and a supported photo size are required", http.StatusBadRequest)
		return
	}
	photo, err := h.userPhoto(r.Context(), viewer, email)
	if err != nil {
		http.Error(w, "cannot load user photo", http.StatusInternalServerError)
		return
	}
	if photo.Data == "" {
		http.NotFound(w, r)
		return
	}
	raw, err := photo.JPEG(size)
	if err != nil {
		http.Error(w, "cannot encode user photo", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(raw)))
	http.ServeContent(w, r, "photo.jpg", time.Time{}, bytes.NewReader(raw))
}
