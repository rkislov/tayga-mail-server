package httpapi

import (
	"context"
	"net/url"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/vks"
)

func (s *Server) mattermostChannelCallsAllowed(ctx context.Context, u *storage.User) (bool, error) {
	policy, err := s.vksPolicies().Resolve(ctx, vks.Scope{TenantID: u.TenantID, DomainID: u.DomainID})
	return s.vksAvailable(policy), err
}

func (s *Server) startMattermostChannelCall(ctx context.Context, u *storage.User, channelID string) (string, error) {
	cfg := s.cfgLive()
	policy, err := s.vksPolicies().Resolve(ctx, vks.Scope{TenantID: u.TenantID, DomainID: u.DomainID})
	if err != nil {
		return "", err
	}
	if !s.vksAvailable(policy) {
		return "", chat.ErrForbidden
	}
	if policy.Provider == vks.ProviderJitsi {
		meetURL, err := url.Parse(cfg.VKS.PublicURL)
		if err != nil || meetURL.Scheme != "https" || meetURL.Hostname() == "" || cfg.VKS.KeyID == "" {
			return "", chat.ErrInvalid
		}
		if _, err := vks.LoadSigningKey(cfg.VKS.SigningKeyFile); err != nil {
			return "", err
		}
	}
	link, err := url.Parse(cfg.HTTP.PublicURL)
	if err != nil || link.Scheme != "https" || link.Hostname() == "" {
		return "", chat.ErrInvalid
	}
	meeting, err := (vks.Meetings{Store: s.store, Policy: policy}).CreateForChannel(ctx, u, channelID)
	if err != nil {
		return "", err
	}
	link.Path = "/"
	link.RawPath = ""
	link.Fragment = ""
	link.RawQuery = url.Values{"app": {"vks"}, "room": {meeting.Room}, "join": {"1"}}.Encode()
	return link.String(), nil
}

func (s *Server) allowsVKSMeeting(ctx context.Context, meeting vks.Meeting, u *storage.User) bool {
	return s.vksMeetingProvider(ctx, meeting, u) != ""
}

func (s *Server) vksMeetingProvider(ctx context.Context, meeting vks.Meeting, u *storage.User) vks.Provider {
	if !(vks.Meetings{Store: s.store}).CanJoin(ctx, meeting, u) {
		return ""
	}
	policy, err := s.vksPolicies().Resolve(ctx, vks.Scope{TenantID: meeting.TenantID, DomainID: meeting.DomainID})
	if err != nil || !s.vksAvailable(policy) {
		return ""
	}
	if policy.Provider == vks.ProviderSFU && meeting.Backend() == vks.ProviderGomon && gomonScope(s.cfgLive().VKS.Gomon, meeting.TenantID, meeting.DomainID) {
		return vks.ProviderGomon
	}
	if policy.Provider == vks.ProviderSFU && meeting.Backend() == vks.ProviderJitsi {
		return vks.ProviderSFU
	}
	if policy.Provider != meeting.Backend() || meeting.Backend() == vks.ProviderKontur && policy.KonturURL != meeting.KonturURL {
		return ""
	}
	return policy.Provider
}
