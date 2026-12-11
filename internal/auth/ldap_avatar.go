package auth

import (
	"context"
	"strings"

	ldap "github.com/go-ldap/ldap/v3"
	"github.com/tayga/tms/internal/avatar"
	"github.com/tayga/tms/internal/storage"
)

var ldapPhotoAttributes = [...]string{"thumbnailPhoto", "jpegPhoto"}

func ldapProfilePhotos(entry *ldap.Entry) [][]byte {
	var photos [][]byte
	for _, attribute := range ldapPhotoAttributes {
		photos = append(photos, entry.GetEqualFoldRawAttributeValues(attribute)...)
	}
	return photos
}

func (d *Directory) syncProfilePhoto(ctx context.Context, domain string, user *storage.User, person *ldapPerson) {
	if user.AuthSource == "resource" || !user.Enabled || !strings.EqualFold(user.Email, person.Email) {
		return
	}
	_, userDomain, _ := strings.Cut(user.Email, "@")
	if !strings.EqualFold(userDomain, domain) {
		return
	}
	for _, raw := range person.Photos {
		if len(raw) > avatar.MaxBytes {
			continue
		}
		if photo, err := avatar.Normalize(raw); err == nil {
			_ = avatar.SaveDirectory(ctx, d.Store, user.ID, photo)
			return
		}
	}
	if len(person.Photos) == 0 {
		_ = avatar.SaveDirectory(ctx, d.Store, user.ID, avatar.Image{})
	}
}
