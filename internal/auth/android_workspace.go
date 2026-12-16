package auth

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/tayga/tms/internal/storage"
)

const AndroidDeviceCookie = "__Host-tayga-android"
const androidCheckInValidity = 45 * time.Second

var AndroidCredentialPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

type androidDeviceContext struct{}

// AndroidWorkspace restores the device scope from the app's origin-bound cookie.
// Tokens issued in this context cannot be used without the same active device.
func AndroidWorkspace(store storage.Driver, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if androidDeviceFromContext(r.Context()) != nil {
			next.ServeHTTP(w, r)
			return
		}
		cookie, err := r.Cookie(AndroidDeviceCookie)
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if !AndroidCredentialPattern.MatchString(cookie.Value) {
			http.Error(w, "Android workspace unavailable", http.StatusForbidden)
			return
		}
		device, err := store.AndroidDeviceByCredential(r.Context(), cookie.Value)
		if err != nil && !errors.Is(err, storage.ErrNotFound) {
			http.Error(w, "Android workspace unavailable", http.StatusServiceUnavailable)
			return
		}
		if err != nil || !androidDeviceActive(device) {
			http.Error(w, "Android workspace locked", http.StatusForbidden)
			return
		}
		ctx := context.WithValue(r.Context(), androidDeviceContext{}, device)
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
			strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			defer cancel()
			go monitorAndroidStream(ctx, cancel, store, cookie.Value)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func AndroidDeviceID(ctx context.Context) string {
	if device := androidDeviceFromContext(ctx); device != nil {
		return device.ID
	}
	return ""
}

func androidDeviceFromContext(ctx context.Context) *storage.AndroidDevice {
	d, _ := ctx.Value(androidDeviceContext{}).(*storage.AndroidDevice)
	return d
}

// TokenMatchesAndroidDevice checks the device and account bound to a token.
// Call it on every request, including requests using an existing adapter session.
func TokenMatchesAndroidDevice(ctx context.Context, token *storage.OAuthToken) bool {
	device := androidDeviceFromContext(ctx)
	if device == nil {
		return !token.AndroidDeviceID.Valid
	}
	return token.AndroidDeviceID.Valid && token.AndroidDeviceID.String == device.ID && token.UserID == device.UserID
}

func androidDeviceActive(device *storage.AndroidDevice) bool {
	return device.Status == "active" && time.Since(time.Unix(device.LastSeen, 0)) <= androidCheckInValidity
}

func monitorAndroidStream(ctx context.Context, cancel context.CancelFunc, store storage.Driver, credential string) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			queryCtx, stop := context.WithTimeout(ctx, 3*time.Second)
			device, err := store.AndroidDeviceByCredential(queryCtx, credential)
			if err == nil && androidDeviceActive(device) {
				var user *storage.User
				user, err = store.GetUserByID(queryCtx, device.UserID)
				if err == nil && user.Enabled {
					stop()
					continue
				}
			}
			stop()
			cancel()
			return
		}
	}
}
