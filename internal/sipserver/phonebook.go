package sipserver

import (
	"context"
	"strings"
	"time"
	"unicode"

	"github.com/emersion/go-vcard"
	"github.com/tayga/tms/internal/storage"
)

func (s *Server) findExtension(ctx context.Context, tenantID, number string) (*storage.SIPExtension, error) {
	extension, err := s.store.FindSIPExtension(ctx, tenantID, number)
	if err != nil {
		return nil, err
	}
	if err := s.extensionAllowed(ctx, extension); err != nil {
		return nil, err
	}
	return extension, nil
}

func (s *Server) extensionAllowed(ctx context.Context, line *storage.SIPExtension) error {
	user, err := s.store.GetUserByID(ctx, line.UserID)
	if err != nil {
		return err
	}
	if user.TenantID != line.TenantID || !user.Enabled || user.AuthSource == "resource" || !storage.ServiceAllowed(ctx, s.store, user, "sip") {
		return storage.ErrNotFound
	}
	return nil
}

func (s *Server) phoneName(tenantID, viewerID, callerID, number string) string {
	ctx, cancel := context.WithTimeout(s.ctx, time.Second)
	defer cancel()
	if callerID != "" {
		user, err := s.store.GetUserByID(ctx, callerID)
		if err == nil && user.TenantID == tenantID {
			if name := cleanPhoneName(user.DisplayName); name != "" {
				return name
			}
			return cleanPhoneName(user.Email)
		}
		return ""
	}
	if validExtension(number) {
		if account, err := s.findExtension(ctx, tenantID, number); err == nil {
			return s.phoneName(tenantID, "", account.UserID, number)
		}
	}
	number = contactNumber(number)
	if viewerID == "" || number == "" {
		return ""
	}
	books, err := s.store.ListAddressBooks(ctx, viewerID)
	if err != nil {
		return ""
	}
	for _, book := range books {
		contacts, err := s.store.ListAddressObjects(ctx, book.ID)
		if err != nil {
			continue
		}
		for _, contact := range contacts {
			card, err := vcard.NewDecoder(strings.NewReader(contact.Data)).Decode()
			if err != nil {
				continue
			}
			for _, tel := range card.Values(vcard.FieldTelephone) {
				if contactNumber(tel) == number {
					return cleanPhoneName(card.Value(vcard.FieldFormattedName))
				}
			}
		}
	}
	return ""
}

func contactNumber(value string) string {
	value = strings.TrimPrefix(strings.TrimSpace(value), "tel:")
	var digits strings.Builder
	for _, r := range value {
		switch {
		case r >= '0' && r <= '9':
			digits.WriteRune(r)
		case r == '+' || r == '(' || r == ')' || r == '-' || unicode.IsSpace(r):
		default:
			return ""
		}
	}
	return digits.String()
}

func cleanPhoneName(value string) string {
	var name strings.Builder
	length := 0
	for _, r := range strings.TrimSpace(value) {
		if !unicode.IsControl(r) && r != '"' && r != '\\' {
			name.WriteRune(r)
			length++
			if length == 100 {
				break
			}
		}
	}
	return strings.TrimSpace(name.String())
}
