package sipserver

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"

	"github.com/emersion/go-vcard"
	"github.com/tayga/tms/internal/storage"
)

var ErrPhonebookFormat = errors.New("unsupported phonebook format")

func ExportPhonebook(ctx context.Context, store storage.Driver, tenantID, format string) ([]byte, error) {
	entries, err := store.ListSIPExtensions(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	var output bytes.Buffer
	if format == "" || format == "vcard" {
		encoder := vcard.NewEncoder(&output)
		for _, entry := range entries {
			card := vcard.Card{}
			card.SetValue(vcard.FieldVersion, "3.0")
			card.SetValue(vcard.FieldFormattedName, directoryName(entry))
			card.SetValue(vcard.FieldTelephone, entry.Extension)
			card.SetValue(vcard.FieldEmail, entry.Email)
			if err := encoder.Encode(card); err != nil {
				return nil, err
			}
		}
		return output.Bytes(), nil
	}
	output.WriteString(xml.Header)
	switch format {
	case "yealink":
		output.WriteString("<YealinkIPPhoneDirectory><Title>Tayga</Title>")
		for _, entry := range entries {
			fmt.Fprintf(&output, "<DirectoryEntry><Name>%s</Name><Telephone>%s</Telephone></DirectoryEntry>", xmlValue(directoryName(entry)), xmlValue(entry.Extension))
		}
		output.WriteString("</YealinkIPPhoneDirectory>")
	case "grandstream":
		output.WriteString("<AddressBook>")
		for _, entry := range entries {
			fmt.Fprintf(&output, "<Contact><FirstName>%s</FirstName><Phone type=\"Work\"><phonenumber>%s</phonenumber><accountindex>1</accountindex></Phone></Contact>", xmlValue(directoryName(entry)), xmlValue(entry.Extension))
		}
		output.WriteString("</AddressBook>")
	case "cisco-mpp":
		output.WriteString("<CiscoIPPhoneDirectory><Title>Tayga</Title>")
		for _, entry := range entries {
			fmt.Fprintf(&output, "<DirectoryEntry><Name>%s</Name><Telephone>%s</Telephone></DirectoryEntry>", xmlValue(directoryName(entry)), xmlValue(entry.Extension))
		}
		output.WriteString("</CiscoIPPhoneDirectory>")
	case "poly-uc":
		output.WriteString("<directory><item_list>")
		for _, entry := range entries {
			fmt.Fprintf(&output, "<item><fn>%s</fn><ct>%s</ct></item>", xmlValue(directoryName(entry)), xmlValue(entry.Extension))
		}
		output.WriteString("</item_list></directory>")
	default:
		return nil, ErrPhonebookFormat
	}
	return output.Bytes(), nil
}

func directoryName(entry storage.SIPDirectoryEntry) string {
	if name := cleanPhoneName(entry.Name); name != "" {
		return name
	}
	return cleanPhoneName(entry.Email)
}
