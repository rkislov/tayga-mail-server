package sipserver

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/tayga/tms/internal/storage"
)

type PickupGroup struct {
	Name    string   `json:"name"`
	Members []string `json:"members"`
}

type PickupGroupsView struct {
	Revision int64         `json:"revision"`
	Groups   []PickupGroup `json:"groups"`
	Lines    []PickupLine  `json:"lines"`
}

type PickupLine struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Extension string `json:"extension"`
}

func (s *Server) GetPickupGroups(ctx context.Context, tenantID string) (PickupGroupsView, error) {
	row, err := s.routingRecord(ctx, tenantID, "")
	if err != nil {
		return PickupGroupsView{}, err
	}
	doc, err := s.document(row)
	if err != nil {
		return PickupGroupsView{}, err
	}
	lines, err := s.store.ListSIPExtensions(ctx, tenantID)
	if err != nil {
		return PickupGroupsView{}, err
	}
	return pickupGroupsView(row.Revision, doc.PickupGroups, lines), nil
}

func (s *Server) PutPickupGroups(ctx context.Context, tenantID string, revision int64, groups []PickupGroup) (PickupGroupsView, error) {
	lines, err := s.store.ListSIPExtensions(ctx, tenantID)
	if err != nil {
		return PickupGroupsView{}, err
	}
	known := make(map[string]bool, len(lines))
	for _, line := range lines {
		known[line.UserID] = true
	}
	if len(groups) > 100 {
		return PickupGroupsView{}, fmt.Errorf("%w: at most 100 call pickup groups are supported", ErrSIPRoutingInvalid)
	}
	names := make(map[string]bool, len(groups))
	for i := range groups {
		group := &groups[i]
		group.Name = strings.TrimSpace(group.Name)
		name := strings.ToLower(group.Name)
		if name == "" || utf8.RuneCountInString(name) > 80 || strings.ContainsFunc(name, unicode.IsControl) || names[name] {
			return PickupGroupsView{}, fmt.Errorf("%w: use unique call pickup group names of 1 to 80 characters", ErrSIPRoutingInvalid)
		}
		names[name] = true
		if len(group.Members) < 2 || len(group.Members) > 1000 {
			return PickupGroupsView{}, fmt.Errorf("%w: a call pickup group requires 2 to 1000 extensions", ErrSIPRoutingInvalid)
		}
		members := make(map[string]bool, len(group.Members))
		for _, userID := range group.Members {
			if !known[userID] || members[userID] {
				return PickupGroupsView{}, fmt.Errorf("%w: call pickup group members must be distinct extensions of this organization", ErrSIPRoutingInvalid)
			}
			members[userID] = true
		}
	}
	row, err := s.changeRouting(ctx, routingScope{tenantID: tenantID}, revision, func(row storage.SIPRoutingRecord) (routingDocument, error) {
		doc, err := s.document(row)
		doc.PickupGroups = groups
		return doc, err
	})
	if err != nil {
		return PickupGroupsView{}, err
	}
	return pickupGroupsView(row.Revision, groups, lines), nil
}

func pickupGroupsView(revision int64, groups []PickupGroup, directory []storage.SIPDirectoryEntry) PickupGroupsView {
	view := PickupGroupsView{Revision: revision, Groups: append([]PickupGroup{}, groups...), Lines: make([]PickupLine, 0, len(directory))}
	for _, entry := range directory {
		name := entry.Name
		if name == "" {
			name = entry.Email
		}
		view.Lines = append(view.Lines, PickupLine{ID: entry.UserID, Name: name, Extension: entry.Extension})
	}
	return view
}

func sharePickupGroup(groups map[string][]int, first, second string) bool {
	for _, group := range groups[first] {
		if slices.Contains(groups[second], group) {
			return true
		}
	}
	return false
}
