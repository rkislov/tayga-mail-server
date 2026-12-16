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

func (h *ewsHandler) contactChatLinks(ctx context.Context, viewer *storage.User, users []*storage.User) map[string]string {
	if h.publicURL == "" {
		return nil
	}
	peers := outlookchat.DirectoryChatPeers(ctx, h.store, viewer, users, h.mattermostEnabled)
	if len(peers) == 0 {
		return nil
	}
	links := make(map[string]string, len(peers))
	for _, peer := range users {
		if peer == nil || !peers[peer.ID] {
			continue
		}
		if link := h.contactChatURL(peer.Email, viewer.Email); link != "" {
			// Do not open an old directory link with a new owner of the same address.
			links[peer.ID] = link + "&peer_id=" + chat.ID(peer.ID) + "&account_id=" + chat.ID(viewer.ID)
		}
	}
	return links
}

func chatHomePageXML(link string) string {
	if link == "" {
		return ""
	}
	return "<t:BusinessHomePage>" + xmlEscape(link) + "</t:BusinessHomePage>"
}

func chatContactBodyXML(link string, plain bool) string {
	return directoryContactBodyXML(link, "", plain)
}

// Outlook may strip formatting from notes. Keep the complete URL visible in
// each case and escape links for HTML before escaping the outer SOAP value.
func directoryContactBodyXML(chat, organization string, plain bool) string {
	var lines []string
	for _, link := range []struct{ label, url string }{
		{"Mattermost", chat}, {"Оргструктура", organization},
	} {
		if link.url == "" {
			continue
		}
		value := link.url
		if !plain {
			safe := html.EscapeString(link.url)
			value = `<a href="` + safe + `">` + safe + `</a>`
		}
		lines = append(lines, link.label, value)
	}
	if len(lines) == 0 {
		return ""
	}
	if plain {
		return `<t:Body BodyType="Text">` + xmlEscape(strings.Join(lines, "\n")) + "</t:Body>"
	}
	body := `<html><body>` + strings.Join(lines, "<br/>") + `</body></html>`
	return `<t:Body BodyType="HTML">` + xmlEscape(body) + "</t:Body>"
}
