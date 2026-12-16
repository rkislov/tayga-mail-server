// SPDX-License-Identifier: Apache-2.0
package outlookchat

import (
	"context"
	"strings"

	"github.com/tayga/tms/internal/mmsettings"
	"github.com/tayga/tms/internal/storage"
)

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

// DirectoryChatPeers returns eligible peers after the caller has checked GAL visibility. Personal address books are never
// matched by email. A missing policy or directory read hides the optional link.
func DirectoryChatPeers(ctx context.Context, store storage.Driver, viewer *storage.User, users []*storage.User, enabled bool) map[string]bool {
	if !enabled || viewer == nil || !viewer.Enabled || viewer.ID == "" || viewer.DomainID == "" || viewer.TenantID == "" {
		return nil
	}
	policy := mmsettings.Service{Store: store, Defaults: mmsettings.Defaults{Enabled: true}}
	resolved, err := policy.Resolve(ctx, mmsettings.Scope{TenantID: viewer.TenantID, DomainID: viewer.DomainID})
	if err != nil || !resolved.Enabled {
		return nil
	}
	classes := galServiceClasses{Driver: store}
	peers := make(map[string]bool)
	allowed := false
	for _, peer := range users {
		if peer == nil || !peer.Enabled || peer.ID == "" || peer.TenantID != viewer.TenantID || peer.DomainID != viewer.DomainID {
			continue
		}
		switch peer.AuthSource {
		case "local", "ldap", "oidc":
		default:
			continue
		}
		if peer.ServiceClassID != "" && classes.classes == nil {
			list, err := store.ListServiceClasses(ctx, viewer.TenantID)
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
		if !strings.EqualFold(peer.Email, viewer.Email) {
			peers[peer.ID] = true
		}
	}
	if !allowed {
		return nil
	}
	return peers
}
