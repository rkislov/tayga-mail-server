// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"slices"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

// Call after checking GAL access. Paths are keyed by user ID or group:<id>
// just like the GAL cards. Only public group names are projected.
// A user's direct memberships determine the paths; parent groups supply
// context, without implying any reporting relationship between people.
func ewsOrgDepartmentPaths(viewer *storage.User, users []*storage.User, groups []*storage.DirectoryGroup) map[string][]string {
	if viewer == nil || !viewer.Enabled || viewer.DomainID == "" || viewer.TenantID == "" || len(groups) == 0 {
		return nil
	}
	visible := make(map[string]bool, len(users))
	for _, peer := range users {
		if mapiVisibleDirectoryUser(viewer, peer) && peer.ID != "" {
			visible[peer.ID] = true
		}
	}
	byID := make(map[string]*storage.DirectoryGroup, len(groups))
	for _, group := range groups {
		if group != nil && group.DomainID == viewer.DomainID && group.ID != "" && strings.TrimSpace(group.Name) != "" {
			byID[group.ID] = group
		}
	}
	paths := make(map[string][]string)
groupsLoop:
	for _, group := range byID {
		var names []string
		for id := group.ID; id != ""; {
			parent := byID[id]
			// A valid tree has at most 32 levels. Drop incomplete or cyclic
			// paths instead of publishing a partial hierarchy.
			if parent == nil || len(names) >= 32 {
				continue groupsLoop
			}
			names = append(names, strings.TrimSpace(parent.Name))
			id = parent.ParentID
		}
		slices.Reverse(names)
		path := strings.Join(names, " / ")
		paths["group:"+group.ID] = []string{path}
		for _, id := range group.MemberIDs {
			if visible[id] {
				paths[id] = append(paths[id], path)
			}
		}
	}
	for id, memberPaths := range paths {
		slices.Sort(memberPaths)
		paths[id] = slices.Compact(memberPaths)
	}
	return paths
}
