// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"html"
	"net/mail"
	"net/url"
	"regexp"
	"strings"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/mmsettings"
	"github.com/tayga/tms/internal/outlookchat"
	"github.com/tayga/tms/internal/storage"
)

var galChatAddress = regexp.MustCompile(`^[^@\s]+@[a-zA-Z0-9.-]+$`)

// Only a configured HTTPS origin may lead from a mailbox to the web client.
// In particular, never infer an origin from the EWS request or from a vCard.
func (h *ewsHandler) contactChatURL(email, account string) string {
	if !h.mattermostEnabled || strings.EqualFold(email, account) {
		return ""
	}
	origin := outlookchat.Origin(h.publicURL)
	if origin == "" {
		return ""
	}
	for _, value := range []string{email, account} {
		if len(value) > 254 || !galChatAddress.MatchString(value) {
			return ""
		}
		address, err := mail.ParseAddress(value)
		if err != nil || address.Address != value || address.Name != "" {
			return ""
		}
	}
	_, domain, _ := strings.Cut(email, "@")
	_, accountDomain, _ := strings.Cut(account, "@")
	if !strings.EqualFold(domain, accountDomain) {
		return ""
	}
	// The web client must match the signed-in mailbox before opening a DM.
	// Encode each address independently and escape the resulting URL only at XML output.
	return origin + "/#chat?peer=" + url.QueryEscape(email) + "&account=" + url.QueryEscape(account)
}

// Use the same class policy as the Mattermost API, with a single tenant-wide
// read even when the directory contains many different classes.
type galServiceClasses struct {
	storage.Driver
	classes map[string]*storage.ServiceClass
}

func (s galServiceClasses) GetServiceClass(_ context.Context, id string) (*storage.ServiceClass, error) {
	if class := s.classes[id]; class != nil {
		return class, nil
	}
	return nil, storage.ErrNotFound
}

// Call only after checking GAL visibility. Personal address books are never
// matched by email. A missing policy or directory read hides the optional link.
func (h *ewsHandler) contactChatLinks(ctx context.Context, viewer *storage.User, users []*storage.User) map[string]string {
	if !h.mattermostEnabled || !viewer.Enabled || viewer.ID == "" || viewer.DomainID == "" || viewer.TenantID == "" || h.publicURL == "" {
		return nil
	}
	policy := mmsettings.Service{Store: h.store, Defaults: mmsettings.Defaults{Enabled: true}}
	resolved, err := policy.Resolve(ctx, mmsettings.Scope{TenantID: viewer.TenantID, DomainID: viewer.DomainID})
	if err != nil || !resolved.Enabled {
		return nil
	}
	classes := galServiceClasses{Driver: h.store}
	links := make(map[string]string)
	allowed := false
	for _, peer := range users {
		if !peer.Enabled || peer.ID == "" || peer.TenantID != viewer.TenantID || peer.DomainID != viewer.DomainID {
			continue
		}
		switch peer.AuthSource {
		case "local", "ldap", "oidc":
		default:
			continue
		}
		if peer.ServiceClassID != "" && classes.classes == nil {
			list, err := h.store.ListServiceClasses(ctx, viewer.TenantID)
			if err != nil {
				return nil
			}
			classes.classes = make(map[string]*storage.ServiceClass, len(list))
			for _, class := range list {
				classes.classes[class.ID] = class
			}
		}
		if !storage.ServiceAllowed(ctx, classes, peer, "mattermost") {
			continue
		}
		// The authenticated user can be older than a long-lived streaming
		// subscription. Check the current directory record for both parties.
		if peer.ID == viewer.ID {
			allowed = strings.EqualFold(peer.Email, viewer.Email)
			continue
		}
		if link := h.contactChatURL(peer.Email, viewer.Email); link != "" {
			// Do not open an old directory link with a new owner of the same address.
			links[peer.ID] = link + "&peer_id=" + chat.ID(peer.ID) + "&account_id=" + chat.ID(viewer.ID)
		}
	}
	if !allowed {
		return nil
	}
	return links
}

func chatHomePageXML(link string) string {
	if link == "" {
		return ""
	}
	return "<t:BusinessHomePage>" + xmlEscape(link) + "</t:BusinessHomePage>"
}

// Some Outlook contact views hide BusinessHomePage or strip formatting from
// notes. Keep the complete URL as the visible text of the link in both cases.
func chatContactBodyXML(link string, plain bool) string {
	if link == "" {
		return ""
	}
	if plain {
		return "<t:Body BodyType=\"Text\">Mattermost\n" + xmlEscape(link) + "</t:Body>"
	}
	// Only the server-generated chat URL enters this fixed HTML fragment.
	// Escape for the HTML document first, then for its enclosing SOAP value.
	safeLink := html.EscapeString(link)
	body := `<html><body>Mattermost<br/><a href="` + safeLink + `">` + safeLink + `</a></body></html>`
	return `<t:Body BodyType="HTML">` + xmlEscape(body) + "</t:Body>"
}
