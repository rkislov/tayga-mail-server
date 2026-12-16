// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/base64"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

// MS-OXWSPERS 3.1.4.2 uses a standalone GetPersonaResponseMessage on
// success and failure. Its Persona is in messages, its fields in types.
func ewsPersonaError(code, message string) string {
	return `<m:GetPersonaResponseMessage` + ewsNamespaces + ` ResponseClass="Error"><m:MessageText>` + xmlEscape(message) +
		`</m:MessageText><m:ResponseCode>` + code + `</m:ResponseCode></m:GetPersonaResponseMessage>`
}

func (h *ewsHandler) getPersonaEWS(ctx context.Context, viewer *storage.User, doc *protocolNode) string {
	if doc.find("ExchangeImpersonation") != nil {
		return ewsPersonaError("ErrorAccessDenied", "Impersonation is unavailable")
	}
	req := doc.child("GetPersona")
	if body := doc.child("Envelope").child("Body"); body != nil {
		req = body.child("GetPersona")
	}
	if req == nil {
		return ewsPersonaError("ErrorInvalidRequest", "PersonaId or EmailAddress required")
	}
	var id, email string
	for _, field := range req.Children {
		if req.child(field.Name.Local) != field {
			return ewsPersonaError("ErrorInvalidRequest", "Duplicate argument")
		}
		switch field.Name.Local {
		case "PersonaId":
			id = nodeAttr(field, "Id")
			if len(field.Children) != 0 || strings.TrimSpace(field.Text) != "" || !validEWSPersonaID(id) {
				return ewsPersonaError("ErrorInvalidIdMalformed", "Invalid persona identifier")
			}
		case "EmailAddress":
			email = strings.TrimSpace(field.value("EmailAddress"))
			routing := strings.TrimSpace(field.value("RoutingType"))
			if email == "" || len(email) > 512 || field.child("ItemId") != nil ||
				(routing != "" && !strings.EqualFold(routing, "SMTP")) {
				return ewsPersonaError("ErrorInvalidRequest", "An SMTP address is required")
			}
		case "ParentFolderId":
			if !ewsPersonaDirectory(viewer, field) {
				return ewsPersonaError("ErrorAccessDenied", "Directory unavailable")
			}
		default:
			return ewsPersonaError("ErrorInvalidRequest", "Unsupported argument")
		}
	}
	if id == "" && email == "" {
		return ewsPersonaError("ErrorInvalidRequest", "PersonaId or EmailAddress required")
	}

	// An ID returned by FindPeople never grants access. Resolve it against
	// the viewer's current directory, without falling back to personal cards.
	entries, _, _, err := h.ewsDirectoryEntries(ctx, viewer, false)
	if err != nil {
		return ewsPersonaError("ErrorInternalServerError", "Directory unavailable")
	}
	for _, entry := range entries {
		if entry.email == "" || (email != "" && !strings.EqualFold(email, entry.email)) ||
			(id != "" && id != ewsPersonaID(viewer, entry)) {
			continue
		}
		if entry.name == "" {
			entry.name = entry.email
		}
		if trace := traceRequestFromContext(ctx); trace != nil {
			trace.ItemCount = 1
		}
		return `<m:GetPersonaResponseMessage` + ewsNamespaces + ` ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:Persona>` +
			ewsPersonaContents(viewer, entry) + `</m:Persona></m:GetPersonaResponseMessage>`
	}
	return ewsPersonaError("ErrorItemNotFound", "Persona unavailable")
}

func validEWSPersonaID(id string) bool {
	const prefix = "tayga-persona:"
	if len(id) != base64.StdEncoding.EncodedLen(len(prefix)+64) {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(id)
	hash, ok := strings.CutPrefix(string(raw), prefix)
	return err == nil && ok && len(hash) == 64 && strings.Trim(hash, "0123456789abcdef") == ""
}

func ewsPersonaDirectory(viewer *storage.User, parent *protocolNode) bool {
	if len(parent.Children) != 1 {
		return false
	}
	ref := parent.Children[0]
	id := nodeAttr(ref, "Id")
	if ref.Name.Local == "FolderId" {
		return id == galFolderID(viewer) && len(ref.Children) == 0
	}
	if ref.Name.Local != "DistinguishedFolderId" || !strings.EqualFold(id, "directory") {
		return false
	}
	return len(ref.Children) == 0 || len(ref.Children) == 1 && strings.EqualFold(ref.child("Mailbox").value("EmailAddress"), viewer.Email)
}
