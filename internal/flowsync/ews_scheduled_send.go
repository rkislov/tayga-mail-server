// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

func ewsDeferredSendProperties(nodes []*protocolNode) (time.Time, []byte, error) {
	properties := map[string]string{}
	var send, delivery time.Time
	for _, property := range nodes {
		if property.Name.Local != "ExtendedProperty" {
			continue
		}
		field := property.child("ExtendedFieldURI")
		tag, ok := ewsNumericPropertyTag(nodeAttr(field, "PropertyTag"))
		if !ok || (tag != 0x3fef && tag != 0x000f) {
			continue
		}
		value, err := time.Parse(time.RFC3339Nano, property.value("Value"))
		if err != nil || nodeAttr(field, "PropertyType") != "SystemTime" {
			return time.Time{}, nil, fmt.Errorf("invalid deferred send time")
		}
		properties[extendedKey(field)] = metadataXML(property)
		if tag == 0x3fef {
			send = value
		} else {
			delivery = value
		}
	}
	if send.IsZero() {
		send = delivery
	}
	if len(properties) == 0 {
		return send, nil, nil
	}
	pending, err := json.Marshal(properties)
	return send, pending, err
}

func (h *ewsHandler) ewsDraftSendTime(ctx context.Context, id string) (time.Time, error) {
	raw, err := h.store.EWSMailMetadata(ctx, id)
	if err != nil {
		return time.Time{}, err
	}
	properties := map[string]string{}
	if err = json.Unmarshal([]byte(raw), &properties); err != nil {
		return time.Time{}, err
	}
	var nodes []*protocolNode
	for key, value := range properties {
		if !strings.HasPrefix(key, "extended:") {
			continue
		}
		doc, err := parseProtocolXML([]byte(value))
		if err != nil {
			return time.Time{}, err
		}
		if property := doc.find("ExtendedProperty"); property != nil {
			nodes = append(nodes, property)
		}
	}
	at, _, err := ewsDeferredSendProperties(nodes)
	return at, err
}
