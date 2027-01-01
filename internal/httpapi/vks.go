package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tayga/tms/internal/cluster"
	meetingservice "github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/mmsettings"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/vks"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"time"
)

func (s *Server) vksPolicies() vks.Policies {
	c := s.cfgLive().VKS
	// Keep the native SDP wire identifier for previous desktop and mobile
	// clients. "gomon" on an individual meeting identifies the web handoff.
	if c.Provider == "gomon" {
		c.Provider = string(vks.ProviderSFU)
	}
	return vks.Policies{Store: s.store, Defaults: vks.Effective{Enabled: c.Enabled, Provider: vks.Provider(c.Provider), STUNURLs: c.STUNURLs, TURNURLs: c.TURNURLs}}
}

func (s *Server) jitsiConfigured() bool {
	config := s.cfgLive().VKS
	return config.Enabled && config.PublicURL != "" && config.SigningKeyFile != ""
}

func (s *Server) vksAvailable(policy vks.Effective) bool {
	if !policy.Enabled {
		return false
	}
	switch policy.Provider {
	case vks.ProviderJitsi:
		return s.jitsiConfigured()
	case vks.ProviderSFU:
		return s.meetings != nil || s.cfgLive().Cluster.MeetingRouting
	case vks.ProviderKontur:
		_, err := vks.KonturSpace(policy.KonturURL)
		return err == nil
	default:
		return false
	}
}

func (s *Server) handleVKS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	pinRoom, exchange := pinCatalogRoom(r)
	if exchange {
		s.exchangeGuestPIN(w, r, pinRoom)
		return
	}
	if r.URL.Path == gomonCheckPath {
		s.gomonCheck(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, recordingsPrefix) {
		s.handleMeetingArchive(w, r)
		return
	}
	cfg := s.cfgLive().VKS
	if strings.HasPrefix(r.URL.Path, "/.well-known/vks/keys/") {
		if !cfg.Enabled {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(405)
			return
		}
		if strings.TrimPrefix(r.URL.Path, "/.well-known/vks/keys/") != vks.KeyFilename(cfg.KeyID) {
			http.NotFound(w, r)
			return
		}
		key, err := vks.LoadSigningKey(cfg.SigningKeyFile)
		if err != nil {
			writeJSON(w, 503, map[string]string{"error": "signing key unavailable"})
			return
		}
		data, err := vks.PublicKeyPEM(key)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		w.Header().Set("Content-Type", "application/x-pem-file")
		w.Write(data)
		return
	}
	meetings := vks.Meetings{Store: s.store}
	if r.URL.Path == "/api/v1/vks/branding" {
		if r.Method != http.MethodGet {
			w.WriteHeader(405)
			return
		}
		meeting, err := meetings.Get(r.Context(), r.URL.Query().Get("conferenceFqn"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		policy, err := s.vksPolicies().Resolve(r.Context(), vks.Scope{TenantID: meeting.TenantID, DomainID: meeting.DomainID})
		if err != nil || meeting.Backend() != vks.ProviderJitsi || policy.Provider != vks.ProviderJitsi || !s.vksAvailable(policy) {
			http.NotFound(w, r)
			return
		}
		brand, err := s.readBranding(r.Context(), "branding.domains."+meeting.DomainID)
		if err == nil && !brand.Enabled {
			brand, err = s.readBranding(r.Context(), "branding.tenants."+meeting.TenantID)
		}
		if err != nil {
			w.WriteHeader(503)
			return
		}
		if r.Header.Get("Origin") == cfg.PublicURL {
			w.Header().Set("Access-Control-Allow-Origin", cfg.PublicURL)
			w.Header().Set("Vary", "Origin")
		}
		out := map[string]any{"logoClickUrl": s.cfgLive().HTTP.PublicURL}
		if brand.Enabled {
			out["logoImageUrl"] = brand.Image
		}
		writeJSON(w, 200, out)
		return
	}
	session, err := s.userFromBearer(r)
	if err != nil {
		writeJSON(w, 401, map[string]string{"error": "unauthorized"})
		return
	}
	user, err := s.store.GetUserByID(r.Context(), session.ID)
	if err != nil || !user.Enabled || user.AuthSource == "resource" {
		w.WriteHeader(401)
		return
	}
	policy, err := s.vksPolicies().Resolve(r.Context(), vks.Scope{TenantID: user.TenantID, DomainID: user.DomainID})
	if err != nil || !s.vksAvailable(policy) {
		writeJSON(w, 403, map[string]string{"error": "conferencing disabled for this domain"})
		return
	}
	if roomPath, ok := strings.CutPrefix(r.URL.Path, "/api/v1/vks/sfu/"); ok {
		if s.meetings == nil {
			http.NotFound(w, r)
			return
		}
		s.handleVKSSFU(w, r, user, policy, roomPath)
		return
	}
	meetings.Policy = policy
	if pinRoom != "" {
		s.changeGuestPIN(w, r, user, meetings, pinRoom)
		return
	}
	pilot := cfg.Gomon.AllowNew && policy.Provider == vks.ProviderSFU && gomonScope(cfg.Gomon, user.TenantID, user.DomainID)
	switch r.URL.Path {
	case "/api/v1/vks/ice":
		if policy.Provider != vks.ProviderJitsi {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(405)
			return
		}
		credentials, e := s.vksICE(policy, user.TenantID, user.DomainID, user.ID)
		if e != nil {
			writeJSON(w, 503, map[string]string{"error": "invalid ICE service configuration"})
			return
		}
		writeJSON(w, 200, credentials)
	case "/api/v1/vks/meetings":
		if r.Method == http.MethodGet {
			settings, e := s.store.ListSettings(r.Context())
			if e != nil {
				w.WriteHeader(500)
				return
			}
			items := []vksRoomCard{}
			canInvite := s.calendarVideoMeetingBase(r.Context(), user) != nil
			now := time.Now()
			for k, raw := range settings {
				if strings.HasPrefix(k, "vks.meeting:") {
					var m vks.Meeting
					if json.Unmarshal([]byte(raw), &m) == nil && s.allowsVKSMeeting(r.Context(), m, user) {
						card := vksRoomCard{Meeting: m}
						if id, valid := calendarMeetingID(m.Room); valid && s.meetings != nil && m.Backend() == vks.ProviderSFU {
							live, _ := s.meetings.Room(meetingservice.Account{TenantID: user.TenantID, UserID: user.ID}, id)
							card.Live = live.Participants > 0
						}
						if canInvite && m.SupportsGuestPIN() && m.OwnerID == user.ID && k == "vks.meeting:"+m.Room {
							card.PINAvailable = true
							card.PINExpiresAt, card.PINDirect, card.EmailExpiresAt = vks.GuestLinkInfo(raw, now)
						}
						items = append(items, card)
					}
				}
			}
			rooms, err := s.store.ListCalendarVideoMeetings(r.Context(), user)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			for _, room := range rooms {
				m, err := meetings.CalendarMeeting(r.Context(), room)
				if err == nil && s.allowsVKSMeeting(r.Context(), m, user) {
					items = append(items, vksRoomCard{Meeting: m})
				}
			}
			writeJSON(w, 200, map[string]any{
				"meetings":              items,
				"provider":              policy.Provider,
				"media_transport":       cfg.Provider,
				"guest_invitations":     canInvite,
				"guest_pin_available":   canInvite,
				"gomon_available":       pilot,
				"gomon_default_for_web": pilot && cfg.Gomon.DefaultForWeb,
				"gomon_capacity":        cfg.Gomon.Capacity(),
				"gomon_sso":             cfg.Gomon.SSO && policy.Provider == vks.ProviderSFU && gomonScope(cfg.Gomon, user.TenantID, user.DomainID),
			})
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(405)
			return
		}
		var req struct {
			Title         string   `json:"title"`
			Participants  []string `json:"participants"`
			InviteByEmail bool     `json:"invite_by_email"`
			Webinar       bool     `json:"webinar"`
			Gomon         bool     `json:"gomon"`
		}
		if !decodeVKS(w, r, &req) {
			return
		}
		if route, ok := cluster.RequestRoute(r.Context()); ok && route.Account == cluster.MeetingCatalogKey {
			meetings.CreateKey = r.Header.Get("Idempotency-Key")
			if len(meetings.CreateKey) > 128 || len(r.Header.Values("Idempotency-Key")) > 1 {
				writeJSON(w, 400, map[string]string{"error": "invalid idempotency key"})
				return
			}
		}
		if req.Gomon {
			if !pilot {
				writeJSON(w, 403, map[string]string{"error": "gomon_disabled"})
				return
			}
			if req.Webinar || len(req.Participants) >= cfg.Gomon.Capacity() || len(req.Title) > 120 {
				writeJSON(w, 400, map[string]string{"error": fmt.Sprintf("Gomon поддерживает до %d участников и название до 120 байт, без вебинара", cfg.Gomon.Capacity())})
				return
			}
			meetings.Policy.Provider = vks.ProviderGomon
		}
		if req.InviteByEmail && meetings.Policy.Provider == vks.ProviderSFU {
			base := s.calendarVideoMeetingBase(r.Context(), user)
			if base != nil {
				meetings.GuestLink = func(room string) (string, string) {
					record := storage.CalendarVideoMeeting{Room: room}
					link := setCalendarGuestLink(base, &record, true)
					return link, record.GuestTokenHash
				}
			}
		}
		meeting, e := meetings.CreateWithWebinar(r.Context(), user, req.Title, req.Participants, req.Webinar)
		if errors.Is(e, vks.ErrInvitationUnavailable) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": e.Error()})
			return
		}
		if errors.Is(e, vks.ErrMeetingCreateConflict) {
			writeJSON(w, 409, map[string]string{"error": "meeting_create_conflict"})
			return
		}
		if e != nil {
			writeJSON(w, 400, map[string]string{"error": e.Error()})
			return
		}
		writeJSON(w, 201, meeting)
	default:
		room, ok := strings.CutPrefix(r.URL.Path, "/api/v1/vks/join/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(405)
			return
		}
		meeting, e := meetings.Get(r.Context(), room)
		provider := s.vksMeetingProvider(r.Context(), meeting, user)
		if e != nil || provider == "" {
			http.NotFound(w, r)
			return
		}
		if provider == vks.ProviderGomon {
			link, status := s.gomonJoin(r, cfg.Gomon, meeting, user.ID)
			if status != 200 {
				msg := "Сервис Gomon недоступен. Повторите вход позже."
				if status == 403 {
					msg = "Проверьте привязку участников к учётным записям Gomon."
				}
				if status == 409 {
					msg = "Состав встречи Gomon изменился. Обратитесь к администратору."
				}
				writeJSON(w, status, map[string]string{"error": msg})
				return
			}
			writeJSON(w, 200, map[string]any{"provider": provider, "room": room, "join_url": link})
			return
		}
		if provider == vks.ProviderSFU {
			writeJSON(w, 200, map[string]any{"provider": provider, "room": room})
			return
		}
		if meeting.Backend() == vks.ProviderKontur {
			space, e := vks.KonturSpace(meeting.KonturURL)
			if e != nil {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, 200, map[string]any{"provider": vks.ProviderKontur, "room": room, "join_url": space + "/" + meeting.Room})
			return
		}
		key, e := vks.LoadSigningKey(cfg.SigningKeyFile)
		if e != nil {
			writeJSON(w, 503, map[string]string{"error": "signing key unavailable"})
			return
		}
		host, e := url.Parse(cfg.PublicURL)
		if e != nil || host.Scheme != "https" || host.Host == "" {
			w.WriteHeader(503)
			return
		}
		token, e := meetings.JoinToken(r.Context(), key, cfg.KeyID, host.Hostname(), meeting, user, time.Now())
		if e != nil {
			w.WriteHeader(403)
			return
		}
		brand, e := s.readBranding(r.Context(), "branding.domains."+user.DomainID)
		if e == nil && !brand.Enabled {
			brand, e = s.readBranding(r.Context(), "branding.tenants."+user.TenantID)
		}
		if e != nil {
			w.WriteHeader(503)
			return
		}
		if !brand.Enabled {
			brand = brandingConfig{}
		}
		writeJSON(w, 200, map[string]any{"provider": vks.ProviderJitsi, "room": room, "public_url": cfg.PublicURL, "jwt": token, "expires_at": time.Now().Add(30 * time.Minute).Unix(), "branding": brand})
	}
}
func decodeVKS(w http.ResponseWriter, r *http.Request, value any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	d.DisallowUnknownFields()
	if d.Decode(value) != nil || d.Decode(&struct{}{}) != io.EOF {
		writeJSON(w, 400, map[string]string{"error": "invalid request"})
		return false
	}
	return true
}
func (s *Server) handleVKSSettings(w http.ResponseWriter, r *http.Request) {
	admin, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	scope := vks.Scope{TenantID: r.URL.Query().Get("tenant_id"), DomainID: r.URL.Query().Get("domain_id")}
	if !s.canManageMattermostScope(r, admin, mmsettings.Scope{TenantID: scope.TenantID, DomainID: scope.DomainID}) {
		w.WriteHeader(403)
		return
	}
	policies := s.vksPolicies()
	if policies.Validate(r.Context(), scope) != nil {
		w.WriteHeader(400)
		return
	}
	if r.Method == http.MethodPut {
		var value vks.Policy
		if !decodeVKS(w, r, &value) {
			return
		}
		if value.Provider != nil && *value.Provider == vks.ProviderJitsi && !s.jitsiConfigured() {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Jitsi is not configured"})
			return
		}
		if err := policies.Save(r.Context(), scope, value); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	} else if r.Method != http.MethodGet {
		w.WriteHeader(405)
		return
	}
	value, err := policies.Read(r.Context(), scope)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	effective, err := policies.Resolve(r.Context(), scope)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	hostEnabled := s.cfgLive().VKS.Enabled
	writeJSON(w, 200, map[string]any{"scope": scope, "overrides": value, "effective": effective, "host_enabled": hostEnabled,
		"available": s.vksAvailable(effective), "jitsi_configured": s.jitsiConfigured()})
}

// Native Jitsi's nginx listens only on loopback. TMS retains ports 80/443 and
// routes the configured meeting hostname, including BOSH and WebSocket upgrades.
func (s *Server) withVKSProxy(next http.Handler) http.Handler {
	cfg := s.cfgLive().VKS
	if !cfg.Enabled || cfg.PublicURL == "" || cfg.Upstream == "" {
		return next
	}
	public, e := url.Parse(cfg.PublicURL)
	if e != nil || public.Host == "" {
		return next
	}
	upstream, e := url.Parse(cfg.Upstream)
	if e != nil || upstream.Scheme != "http" || (upstream.Hostname() != "127.0.0.1" && upstream.Hostname() != "::1") {
		return next
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	original := proxy.Director
	proxy.Director = func(r *http.Request) {
		original(r)
		r.Host = public.Host
		r.Header.Set("X-Forwarded-Proto", "https")
		r.Header.Set("X-Forwarded-Host", public.Host)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Host, public.Host) {
			if strings.HasPrefix(path.Clean(r.URL.Path), "/conference-request/") {
				if r.URL.Path != "/conference-request/v1" || r.Method != http.MethodPost {
					http.NotFound(w, r)
					return
				}
				key, e := vks.LoadSigningKey(cfg.SigningKeyFile)
				if e != nil {
					w.WriteHeader(503)
					return
				}
				authorization := r.Header.Get("Authorization")
				token, ok := strings.CutPrefix(authorization, "Bearer ")
				if !ok {
					w.WriteHeader(401)
					return
				}
				room, userID, e := vks.VerifyJoinToken(&key.PublicKey, cfg.KeyID, public.Hostname(), token, time.Now())
				if e != nil {
					w.WriteHeader(401)
					return
				}
				meeting, e := (vks.Meetings{Store: s.store}).Get(r.Context(), room)
				if e != nil || meeting.Backend() != vks.ProviderJitsi {
					w.WriteHeader(403)
					return
				}
				user, e := s.store.GetUserByID(r.Context(), userID)
				if e != nil || s.vksMeetingProvider(r.Context(), meeting, user) != vks.ProviderJitsi {
					w.WriteHeader(403)
					return
				}
				policy, e := s.vksPolicies().Resolve(r.Context(), vks.Scope{TenantID: user.TenantID, DomainID: user.DomainID})
				if e != nil || policy.Provider != vks.ProviderJitsi || !s.vksAvailable(policy) {
					w.WriteHeader(403)
					return
				}
				raw, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
				if e != nil {
					w.WriteHeader(400)
					return
				}
				var req struct {
					Room string `json:"room"`
				}
				if json.Unmarshal(raw, &req) != nil || req.Room != room+"@conference."+public.Hostname() {
					w.WriteHeader(403)
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(raw))
			}
			proxy.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
