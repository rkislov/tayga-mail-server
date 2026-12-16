package flowsync

import (
	"bytes"
	"testing"

	"github.com/tayga/tms/internal/outlookchat"
)

func TestChatManifestCompatibleWithFlowSync(t *testing.T) {
	xml := outlookchat.Manifest("https://mail.example.test:8443/")
	id, err := validateOutlookManifest(xml)
	if err != nil || id != outlookchat.ID || bytes.Contains(xml, []byte("{{")) ||
		!bytes.Contains(xml, []byte("<Permissions>ReadItem</Permissions>")) ||
		!bytes.Contains(xml, []byte("https://mail.example.test:8443/outlook/chat/panel")) {
		t.Fatalf("manifest incompatible with EWS: %q, %v", id, err)
	}
}
