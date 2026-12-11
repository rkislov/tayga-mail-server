package auth

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"path/filepath"
	"testing"

	ldap "github.com/go-ldap/ldap/v3"
	"github.com/tayga/tms/internal/avatar"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

func TestLDAPProfileAvatarRefreshAndOverride(t *testing.T) {
	ctx := context.Background()
	store, err := storage.Open(ctx, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "avatars.db")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	user := &storage.User{ID: storage.NewID(), Email: "person@example.com", AuthSource: "ldap", Enabled: true}
	d := NewDirectory(store, config.LDAPConfig{})
	picture := func(c color.RGBA) []byte {
		t.Helper()
		img := image.NewRGBA(image.Rect(0, 0, 1, 1))
		img.SetRGBA(0, 0, c)
		var raw bytes.Buffer
		if err := png.Encode(&raw, img); err != nil {
			t.Fatal(err)
		}
		return raw.Bytes()
	}
	assertPhoto := func(want avatar.Image) {
		t.Helper()
		got, err := avatar.Get(ctx, store, user.ID)
		if err != nil || got != want {
			t.Fatalf("effective avatar: hash %q, want %q (%v)", got.Hash, want.Hash, err)
		}
	}
	first := picture(color.RGBA{R: 142, A: 255})
	second := picture(color.RGBA{G: 155, A: 255})
	attrs := map[string][]string{"THUMBNAILPHOTO": {string(first)}, "jpegPhoto": {string(second)}}
	person := &ldapPerson{Email: user.Email, Photos: ldapProfilePhotos(ldap.NewEntry("cn=person,dc=example,dc=com", attrs))}
	d.syncProfilePhoto(ctx, "other.example", user, person)
	assertPhoto(avatar.Image{})
	d.syncProfilePhoto(ctx, "example.com", user, person)
	initial, err := avatar.Normalize(first)
	if err != nil {
		t.Fatal(err)
	}
	assertPhoto(initial)

	custom, err := avatar.Normalize(picture(color.RGBA{B: 177, A: 255}))
	if err != nil {
		t.Fatal(err)
	}
	if err := avatar.Save(ctx, store, user.ID, custom); err != nil {
		t.Fatal(err)
	}
	// A broken thumbnail can still fall back to another LDAP photo attribute.
	person.Photos = [][]byte{[]byte("malformed"), second}
	d.syncProfilePhoto(ctx, "example.com", user, person)
	assertPhoto(custom)
	if err := avatar.Save(ctx, store, user.ID, avatar.Image{}); err != nil {
		t.Fatal(err)
	}
	updated, err := avatar.Normalize(second)
	if err != nil {
		t.Fatal(err)
	}
	assertPhoto(updated)
	person.Photos = nil
	d.syncProfilePhoto(ctx, "example.com", user, person)
	assertPhoto(avatar.Image{})
}
