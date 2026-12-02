package httpapi

import (
	"context"
	"net/url"

	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/vks"
)

func (s *Server) calendarVideoMeetingBase(ctx context.Context, organizer *storage.User) *url.URL {
	if s.meetings == nil || !organizer.Enabled || organizer.AuthSource == "resource" {
		return nil
	}
	policy, err := s.vksPolicies().Resolve(ctx, vks.Scope{TenantID: organizer.TenantID, DomainID: organizer.DomainID})
	if err != nil || policy.Provider != vks.ProviderSFU || !s.vksAvailable(policy) {
		return nil
	}
	link, err := url.Parse(s.cfgLive().HTTP.PublicURL)
	if err != nil || link.Scheme != "https" || link.Hostname() == "" || link.User != nil {
		return nil
	}
	return link
}

func calendarVideoMeetingLink(base *url.URL, room string) string {
	link := url.URL{Scheme: base.Scheme, Host: base.Host, Path: "/"}
	link.RawQuery = url.Values{"app": {"vks"}, "room": {room}}.Encode()
	return link.String()
}
