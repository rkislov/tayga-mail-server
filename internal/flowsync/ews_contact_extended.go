// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"encoding/base64"
	"maps"
	"slices"
	"strings"
)

// Outlook for Mac sends a named property alongside indexed contact fields.
// Keep the two changes in the same card and under the same change key. These
// opaque properties never confer rights or replace built-in contact fields.
const (
	contactMetadataHead  = "X-TAYGA-EWS-CONTACT-METADATA"
	contactMetadataLimit = 64 << 10
	contactPropertyLimit = 32
)

type contactProperty struct {
	kind string
	xml  string // empty only for DeleteItemField
}

type contactProperties map[string]contactProperty

func contactNamedField(path *protocolNode) (string, string, bool) {
	id, kind, err := attachedExtendedIdentity(path)
	if err != nil || nodeAttr(path, "PropertyName") == "" ||
		strings.EqualFold(nodeAttr(path, "PropertySetId"), taygaPropertySet) ||
		strings.ContainsAny(kind+nodeAttr(path, "DistinguishedPropertySetId"), " \t\r\n") {
		return "", "", false
	}
	return id, kind, true
}

// A nil value is a deletion. Every set must match the selector, including
// the property set and type. Never accept numerical tags or Tayga raw data.
func (m contactProperties) record(path, value *protocolNode) bool {
	id, kind, ok := contactNamedField(path)
	if _, dup := m[id]; !ok || dup || len(m) >= contactPropertyLimit {
		return false
	}
	prop := contactProperty{kind: kind}
	if value != nil {
		if value.Name.Local != "ExtendedProperty" {
			return false
		}
		key, typ, valid := contactNamedField(value.child("ExtendedFieldURI"))
		if !valid || key != id || kind != typ {
			return false
		}
		if _, err := validateAttachedExtended(value); err != nil {
			return false
		}
		prop.xml = value.render()
		if len(prop.xml) > 16<<10 {
			return false
		}
	}
	m[id] = prop
	return true
}

// vCards can arrive via CardDAV. Parse and validate every property again
// before emitting any XML. Never interpolate untrusted card data into SOAP.
func readContactProperties(raw string) (contactProperties, bool) {
	props := make(contactProperties)
	if raw == "" {
		return props, true
	}
	if len(raw) > base64.StdEncoding.EncodedLen(contactMetadataLimit) {
		return nil, false
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(raw)
	if err != nil || len(decoded) > contactMetadataLimit {
		return nil, false
	}
	doc, err := parseProtocolXML(decoded)
	if err != nil || len(doc.Children) != 1 {
		return nil, false
	}
	root := doc.Children[0]
	if root.Name.Local != "Properties" || len(root.Attr) != 0 || strings.TrimSpace(root.Text) != "" {
		return nil, false
	}
	for _, prop := range root.Children {
		if !props.record(prop.child("ExtendedFieldURI"), prop) {
			return nil, false
		}
	}
	return props, true
}

func (m contactProperties) render() string {
	var b strings.Builder
	for _, id := range slices.Sorted(maps.Keys(m)) {
		b.WriteString(m[id].xml)
	}
	return b.String()
}

func (edits contactProperties) apply(raw, nl string) (string, bool) {
	props, ok := readContactProperties(raw)
	if !ok {
		return "", false
	}
	for id, p := range edits {
		if old, found := props[id]; found && old.kind != p.kind {
			return "", false
		}
		if p.xml == "" {
			delete(props, id)
		} else {
			props[id] = p
		}
	}
	if len(props) == 0 {
		return "", true
	}
	if len(props) > contactPropertyLimit {
		return "", false
	}
	data := "<Properties>" + props.render() + "</Properties>"
	if len(data) > contactMetadataLimit {
		return "", false
	}
	// Base64 is ASCII. Fold at 75 octets, counting the header and continuation space.
	encoded := base64.StdEncoding.EncodeToString([]byte(data))
	var result strings.Builder
	for width := 75 - len(contactMetadataHead) - 1; len(encoded) > width; width = 74 {
		result.WriteString(encoded[:width])
		result.WriteString(nl + " ")
		encoded = encoded[width:]
	}
	result.WriteString(encoded)
	return result.String(), true
}
