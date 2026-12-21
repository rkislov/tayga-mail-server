package httpapi

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/emersion/go-ical"
	"github.com/emersion/go-webdav/caldav"
	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/migrate"
	"github.com/tayga/tms/internal/storage"
	"golang.org/x/oauth2"
)

const subscriptionPrefix = "calendar.subscription."
const subscriptionLimit = 20 << 20

type calendarSource struct {
	URL        string `json:"url"`
	Kind       string `json:"kind"`
	Username   string `json:"username"`
	Password   string `json:"password"`
	Auth       string `json:"auth,omitempty"`
	Collection string `json:"collection,omitempty"`
	Provider   string `json:"provider,omitempty"`
	bearer     string
	sources    map[*ical.Calendar]remoteReference
}
type calendarConnection struct {
	calendarSource
	Token      *oauth2.Token              `json:"oauth_token,omitempty"`
	Binding    string                     `json:"binding,omitempty"`
	References map[string]remoteReference `json:"references,omitempty"`
}
type calendarSubscription struct {
	ID        string           `json:"id"`
	UserID    string           `json:"user_id"`
	Name      string           `json:"display_name"`
	Secret    string           `json:"secret,omitempty"`
	Kind      string           `json:"kind"`
	Updated   time.Time        `json:"updated_at"`
	Attempt   time.Time        `json:"attempt_at"`
	Error     string           `json:"error,omitempty"`
	Events    []map[string]any `json:"events"`
	Writable  bool             `json:"writable,omitempty"`
	BusyUntil time.Time        `json:"busy_until,omitempty"`
}

// Credentials and private feed URLs are encrypted at rest, never returned by the API.
func (s *Server) subscriptionCipher() (cipher.AEAD, error) {
	key, err := migrate.ResolveKey(s.cfg.Server.SecretsKey, filepath.Dir(s.cfg.Mailstore.Root))
	if err != nil {
		return nil, err
	}
	keySum := sha256.Sum256(append(key, []byte("calendar-subscriptions-v1")...))
	block, err := aes.NewCipher(keySum[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
func (s *Server) subscriptionSources(ctx context.Context, user string) ([]calendarSubscription, error) {
	settings, err := s.store.ListSettings(ctx)
	if err != nil {
		return nil, err
	}
	out := []calendarSubscription{}
	for key, value := range settings {
		if !strings.HasPrefix(key, subscriptionPrefix) || value == "" {
			continue
		}
		var sub calendarSubscription
		if json.Unmarshal([]byte(value), &sub) == nil && (user == "" || sub.UserID == user) {
			out = append(out, sub)
		}
	}
	return out, nil
}
func (s *Server) saveSubscription(ctx context.Context, sub calendarSubscription) error {
	b, err := json.Marshal(sub)
	if err != nil {
		return err
	}
	return s.store.PutSetting(ctx, subscriptionPrefix+sub.ID, string(b))
}

// Resolve and pin a public IP on every connection; redirects cannot forward secrets.
func subscriptionClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, errors.New("cannot resolve calendar host")
		}
		if len(ips) == 0 {
			return nil, errors.New("calendar host has no addresses")
		}
		for _, ip := range ips {
			if !publicCalendarIP(ip.IP) {
				return nil, errors.New("calendar host must use public addresses")
			}
		}
		return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
	}
	return &http.Client{Transport: limitedCalendarTransport{transport}, Timeout: 45 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		return errors.New("use the final calendar URL; redirects are not followed")
	}}
}
func publicCalendarIP(ip net.IP) bool {
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsUnspecified() && !(ip.To4() != nil && ip.To4()[0] == 100 && ip.To4()[1] >= 64 && ip.To4()[1] <= 127)
}

type limitedCalendarTransport struct{ base *http.Transport }

func (t limitedCalendarTransport) CloseIdleConnections() { t.base.CloseIdleConnections() }

func (t limitedCalendarTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" {
		return nil, errors.New("HTTPS is required")
	}
	resp, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, errors.New("calendar connection failed")
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, subscriptionLimit+1))
	if err != nil {
		return nil, err
	}
	if len(b) > subscriptionLimit {
		return nil, errors.New("calendar response exceeds 20 MiB")
	}
	resp.Body = io.NopCloser(bytes.NewReader(b))
	return resp, nil
}
func validateCalendarSource(src *calendarSource) error {
	src.URL = strings.TrimSpace(src.URL)
	src.Username = strings.TrimSpace(src.Username)
	if src.Kind == "ical" && strings.HasPrefix(src.URL, "webcal://") {
		src.URL = "https://" + strings.TrimPrefix(src.URL, "webcal://")
	}
	u, err := url.Parse(src.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return errors.New("specify an HTTPS calendar URL without embedded credentials")
	}
	if src.Auth != "" && src.Auth != "basic" && src.Auth != "oauth2" && !(src.Kind == "exchange" && src.Auth == "ntlm") {
		return errors.New("invalid calendar authentication method")
	}
	if len(src.Collection) > 4096 || strings.ContainsAny(src.Collection, "\r\n\x00") || strings.ContainsAny(src.Username, ":\r\n") || (src.Password != "" && src.Username == "") {
		return errors.New("invalid calendar connection settings")
	}
	if src.Auth == "oauth2" && (src.Provider == "" || src.Kind == "ical" || src.Username != "" || src.Password != "") {
		return errCalendarLogin
	}
	switch src.Kind {
	case "graph":
		if src.Auth != "oauth2" || src.URL != graphBase || !validGraphID(src.Collection) && src.Collection != "" {
			return errCalendarLogin
		}
	case "ical":
		if src.Collection != "" {
			return errors.New("feed does not support collections")
		}
	case "caldav":
		if src.Collection != "" && !validDAVPath(src.Collection) {
			return errors.New("invalid CalDAV collection")
		}
		if u.RawQuery != "" {
			return errors.New("use a CalDAV endpoint without a query string")
		}
		if u.Path == "" {
			u.Path = "/"
		}
		src.URL = u.String()
	case "exchange":
		if src.Auth != "oauth2" && (src.Username == "" || src.Password == "") {
			return errors.New("Exchange requires a login and password")
		}
		if u.RawQuery != "" {
			return errors.New("use the Exchange EWS endpoint without a query string")
		}
		if u.Path == "" || u.Path == "/" {
			u.Path = "/EWS/Exchange.asmx"
		}
		src.URL = u.String()
	default:
		return errors.New("choose iCalendar, CalDAV or Exchange")
	}
	return nil
}
func subscriptionEvents(id string, calendars []*ical.Calendar) ([]map[string]any, error) {
	return subscriptionEventsAt(id, calendars, time.Now().UTC())
}
func subscriptionEventsAt(id string, calendars []*ical.Calendar, now time.Time) ([]map[string]any, error) {
	return mappedCalendarEvents(id, calendars, now, nil)
}
func mappedCalendarEvents(id string, calendars []*ical.Calendar, now time.Time, conn *calendarConnection) ([]map[string]any, error) {
	overrides := map[string]bool{}
	for _, calendar := range calendars {
		if _, err := calutil.NormalizeSchedulingCalendar(calendar); err != nil {
			return nil, errors.New("invalid scheduling data in external calendar")
		}
		for _, event := range calendar.Events() {
			if p := event.Props.Get("RECURRENCE-ID"); p != nil {
				uid, _ := event.Props.Text(ical.PropUID)
				at, err := p.DateTime(time.UTC)
				if err != nil {
					return nil, errors.New("invalid recurrence exception")
				}
				overrides[uid+"\x00"+at.UTC().Format(time.RFC3339)] = true
			}
		}
	}

	events := []map[string]any{}
	seen := map[string]bool{}
	for _, calendar := range calendars {
		for _, event := range calendar.Events() {
			uid, _ := event.Props.Text(ical.PropUID)
			if uid == "" {
				return nil, errors.New("event without UID")
			}
			recurrence := ""
			if p := event.Props.Get("RECURRENCE-ID"); p != nil {
				at, err := p.DateTime(time.UTC)
				if err != nil {
					return nil, errors.New("invalid recurrence exception")
				}
				recurrence = at.UTC().Format(time.RFC3339)
			}
			identity := uid + "\x00" + recurrence
			if seen[identity] {
				continue
			}
			seen[identity] = true
			one := ical.NewCalendar()
			one.Props = calendar.Props
			for _, child := range calendar.Children {
				if child.Name == "VTIMEZONE" {
					one.Children = append(one.Children, child)
				}
			}
			one.Children = append(one.Children, event.Component)
			var b bytes.Buffer
			if err := ical.NewEncoder(&b).Encode(one); err != nil {
				return nil, err
			}
			parsed, err := calutil.ParseICS(b.String())
			if err != nil {
				return nil, err
			}

			if strings.EqualFold(parsed.Status, "CANCELLED") {
				continue
			}
			add := func(key string, ev calutil.ParseResult) error {
				hash := sha256.Sum256([]byte(key))
				o := &storage.CalendarObject{ID: id + "-" + hex.EncodeToString(hash[:12]), CalendarID: id, UID: uid}
				item := eventToJSON(o, ev)
				if conn != nil {
					ref, ok := conn.sources[calendar]
					if ok {
						if conn.Kind == "caldav" && key != uid+"\x00" {
							ref.Instance = strings.TrimPrefix(key, uid+"\x00")
							if ev.AllDay {
								ref.Instance = ref.Instance[:10]
							}
						}
						if ref.Instance != "" {
							item["remote_occurrence"] = true
						}
						ref.UID = uid
						ref.Version = ref.validator(o.ID)
						if ref.Version != "" && !ref.Locked {
							item["etag"] = ref.Version
							conn.References[o.ID] = ref
						}
					}
				}
				events = append(events, item)
				if len(events) > 10000 {
					return errors.New("calendar exceeds 10000 events")
				}
				return nil
			}
			if recurrence == "" && event.Props.Get("RRULE") != nil {
				set, err := event.RecurrenceSet(time.UTC)
				if err != nil || set == nil || parsed.Start == nil {
					return nil, errors.New("unsupported recurrence or timezone")
				}
				from, to := now.AddDate(-1, 0, 0), now.AddDate(2, 0, 0)
				next := set.Iterator()
				duration := time.Duration(0)
				if parsed.End != nil {
					duration = parsed.End.Sub(*parsed.Start)
				}
				for count := 0; ; count++ {
					if count >= 100000 {
						return nil, errors.New("recurrence expansion limit exceeded")
					}
					at, ok := next()
					if !ok || at.After(to) {
						break
					}
					if at.Before(from) {
						continue
					}
					key := uid + "\x00" + at.UTC().Format(time.RFC3339)
					if overrides[key] {
						continue
					}
					instance := parsed
					instance.Start = &at
					if parsed.End != nil {
						end := at.Add(duration)
						instance.End = &end
					}
					if err := add(key, instance); err != nil {
						return nil, err
					}
				}
			} else if err := add(identity, parsed); err != nil {
				return nil, err
			}

		}
	}
	return events, nil
}
func fetchSubscriptionCalendars(ctx context.Context, src calendarSource, client *http.Client) ([]*ical.Calendar, error) {
	if src.Kind == "graph" {
		return graphEvents(ctx, src, client, time.Now().UTC())
	}
	if src.Kind == "exchange" {
		return (&exchangeReader{src: src, client: client}).events(ctx, time.Now())
	}
	calendars := []*ical.Calendar{}
	if src.Kind == "ical" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.URL, nil)
		if err != nil {
			return nil, err
		}
		if src.Username != "" {
			req.SetBasicAuth(src.Username, src.Password)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, errors.New("cannot download calendar (check URL, TLS and access)")
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("source HTTP status %d", resp.StatusCode)
		}
		calendar, err := ical.NewDecoder(resp.Body).Decode()
		if err != nil {
			return nil, errors.New("invalid iCalendar response")
		}
		calendars = append(calendars, calendar)
	} else {
		u, err := url.Parse(src.URL)
		if err != nil {
			return nil, errors.New("invalid CalDAV URL")
		}
		cli, err := caldav.NewClient(&calendarDAVClient{client: client, src: src, base: u}, src.URL)
		if err != nil {
			return nil, err
		}
		path := u.Path
		if src.Collection != "" {
			path = src.Collection
		}
		objects, err := cli.QueryCalendar(ctx, path, &caldav.CalendarQuery{CompRequest: caldav.CalendarCompRequest{Name: "VCALENDAR", AllProps: true, AllComps: true}, CompFilter: caldav.CompFilter{Name: "VCALENDAR", Comps: []caldav.CompFilter{{Name: "VEVENT"}}}})
		if err != nil {
			return nil, errors.New("CalDAV query failed; specify the calendar collection URL and check credentials")
		}
		total := 0
		for _, o := range objects {
			if o.Data != nil {
				var b bytes.Buffer
				if err := ical.NewEncoder(&b).Encode(o.Data); err != nil {
					return nil, errors.New("invalid calendar data from CalDAV server")
				}
				total += b.Len()
				if total > subscriptionLimit {
					return nil, errors.New("calendar exceeds 20 MiB")
				}
				if src.sources != nil {
					ref := remoteReference{ID: o.Path, Tag: o.ETag}
					if !davMember(path, o.Path) {
						ref.Locked = true
					}
					for _, e := range o.Data.Events() {
						if len(e.Props.Values("ATTENDEE")) > 0 || e.Props.Get("ORGANIZER") != nil {
							ref.Locked = true
						}
					}
					src.sources[o.Data] = ref
				}
				calendars = append(calendars, o.Data)
			}
		}
	}
	return calendars, nil
}
func (s *Server) sealConnection(sub *calendarSubscription, c calendarConnection) error {
	aead, err := s.subscriptionCipher()
	if err != nil {
		return err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return err
	}
	plain, err := json.Marshal(c)
	if err != nil {
		return err
	}
	sub.Secret = base64.StdEncoding.EncodeToString(aead.Seal(nonce, nonce, plain, []byte(sub.UserID)))
	return nil
}
func (s *Server) openConnection(sub *calendarSubscription) (c calendarConnection, err error) {
	invalid := errors.New("invalid calendar connection")
	aead, err := s.subscriptionCipher()
	if err != nil {
		return c, invalid
	}
	sealed, err := base64.StdEncoding.DecodeString(sub.Secret)
	if err != nil || len(sealed) < aead.NonceSize() {
		return c, invalid
	}
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], []byte(sub.UserID))
	if err != nil || json.Unmarshal(plain, &c) != nil || c.Kind != sub.Kind || validateCalendarSource(&c.calendarSource) != nil {
		return c, invalid
	}
	return c, nil
}
func (s *Server) syncSubscription(ctx context.Context, sub *calendarSubscription) {
	sub.Error = ""
	if err := s.transferCalendar(ctx, sub, nil); err != nil {
		sub.Error = err.Error()
	}
}
func (s *Server) transferCalendar(ctx context.Context, sub *calendarSubscription, change *calendarChange) error {
	sub.Attempt = time.Now().UTC()
	c, err := s.openConnection(sub)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	client := s.newCalendarClient(c.calendarSource)
	defer client.CloseIdleConnections()
	if err = s.refreshCalendarGrant(ctx, &c, client); err != nil {
		return err
	}
	// Keep a rotated refresh token even if the subsequent fetch fails.
	if c.Token != nil {
		if err = s.sealConnection(sub, c); err != nil {
			return errCalendarLogin
		}
	}
	if change != nil {
		if err = change.apply(ctx, c, client); err != nil {
			return err
		}
		change.sent = true
	}
	c.sources = map[*ical.Calendar]remoteReference{}
	calendars, err := fetchSubscriptionCalendars(ctx, c.calendarSource, client)
	if err != nil {
		return err
	}
	c.References = map[string]remoteReference{}
	events, err := mappedCalendarEvents(sub.ID, calendars, time.Now().UTC(), &c)
	if err != nil {
		return errors.New("cannot read external calendar events")
	}
	if err = s.sealConnection(sub, c); err != nil {
		return errors.New("cannot protect calendar settings")
	}
	sub.Events = events
	sub.Updated = time.Now().UTC()
	return nil
}

func (s *Server) refreshSubscription(ctx context.Context, sub *calendarSubscription) (bool, error) {
	return s.updateConnection(ctx, sub, nil)
}

// Acquire by conditional write before rotating credentials or mutating a
// remote resource. A concurrent disconnect always wins over a late result.
func (s *Server) updateConnection(ctx context.Context, sub *calendarSubscription, change *calendarChange) (bool, error) {
	key := subscriptionPrefix + sub.ID
	raw, ok, err := s.store.GetSetting(ctx, key)
	if !ok || err != nil || raw == "" {
		return false, err
	}
	var head calendarSubscription
	if json.Unmarshal([]byte(raw), &head) != nil || head.UserID != sub.UserID || head.BusyUntil.After(time.Now()) || !head.Attempt.Equal(sub.Attempt) {
		return false, nil
	}
	if change != nil && change.Access == nil && (!head.Writable || head.Kind == "ical") {
		return true, errCalendarReadOnly
	}
	head.BusyUntil = time.Now().UTC().Add(2 * time.Minute)
	lease, err := json.Marshal(head)
	if err != nil {
		return false, err
	}
	if ok, err = s.store.CompareAndSwapSetting(ctx, key, raw, string(lease)); err != nil || !ok {
		return false, err
	}
	*sub = head
	if change != nil && change.Access != nil {
		sub.Writable = *change.Access
		sub.Attempt = time.Now().UTC()
	} else {
		err = s.transferCalendar(ctx, sub, change)
		if err == nil {
			sub.Error = ""
		} else if change == nil || change.sent || errors.Is(err, errCalendarLogin) {
			sub.Error = err.Error()
		}
	}
	sub.BusyUntil = time.Time{}
	b, e := json.Marshal(sub)
	if e != nil {
		return false, e
	}
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	ok, e = s.store.CompareAndSwapSetting(save, key, string(lease), string(b))
	if e != nil || !ok {
		return false, e
	}
	if change != nil && !change.sent {
		return true, err
	}
	return true, nil
}

func (s *Server) runCalendarSubscriptions(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		subs, err := s.subscriptionSources(ctx, "")
		if err == nil {
			for i := range subs {
				if ctx.Err() != nil {
					break
				}
				if time.Since(subs[i].Attempt) < 15*time.Minute {
					continue
				}
				if _, err := s.refreshSubscription(ctx, &subs[i]); err != nil {
					s.log.Warn("calendar subscription save failed", "id", subs[i].ID)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
func (s *Server) handleCalendarSubscriptions(w http.ResponseWriter, r *http.Request) {
	au, authErr := s.userFromBearer(r)
	if authErr != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	if r.Method == http.MethodGet {
		subs, err := s.subscriptionSources(r.Context(), au.ID)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "cannot load subscriptions"})
			return
		}
		out := []map[string]any{}
		for _, sub := range subs {
			out = append(out, map[string]any{"id": sub.ID, "display_name": sub.Name, "name": sub.Name, "external": true, "writable": sub.Writable && sub.Kind != "ical", "owned": false, "color": "#3b82f6", "kind": sub.Kind, "updated_at": sub.Updated, "error": sub.Error, "events": sub.Events})
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, map[string]any{"calendars": out, "oauth": s.calendarProviders()})
		return
	}
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	action := r.URL.Query().Get("action")
	if r.Method == http.MethodDelete || action == "refresh" || action == "access" {
		id := r.URL.Query().Get("id")
		raw, ok, err := s.store.GetSetting(r.Context(), subscriptionPrefix+id)
		if err != nil {
			w.WriteHeader(500)
			return
		}
		var sub calendarSubscription
		if !ok || json.Unmarshal([]byte(raw), &sub) != nil || sub.ID != id || sub.UserID != au.ID {
			w.WriteHeader(404)
			return
		}
		if r.Method == http.MethodDelete {
			if err = s.store.PutSetting(r.Context(), subscriptionPrefix+id, ""); err != nil {
				w.WriteHeader(500)
				return
			}
		} else {
			var change *calendarChange
			if action == "access" {
				var in struct {
					Writable *bool `json:"writable"`
				}
				if sub.Kind == "ical" || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in) != nil || in.Writable == nil {
					w.WriteHeader(400)
					return
				}
				change = &calendarChange{Access: in.Writable}
			}
			saved, err := s.updateConnection(r.Context(), &sub, change)
			if err != nil {
				w.WriteHeader(500)
				return
			}
			if !saved {
				w.WriteHeader(http.StatusConflict)
				return
			}
			if action == "refresh" && sub.Error != "" {
				writeJSON(w, 502, map[string]string{"error": sub.Error})
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if action != "" && action != "discover" {
		w.WriteHeader(400)
		return
	}
	var req struct {
		calendarSource
		Name     string `json:"display_name"`
		Flow     string `json:"flow"`
		Writable bool   `json:"writable"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid request"})
		return
	}
	conn := calendarConnection{calendarSource: req.calendarSource}
	if req.Auth == "oauth2" {
		var err error
		conn, err = s.grantCalendar(au.ID, req.Flow, req.calendarSource, action != "discover")
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		req.calendarSource = conn.calendarSource
	}
	if req.Writable && req.Kind == "ical" {
		w.WriteHeader(400)
		return
	}
	if err := validateCalendarSource(&req.calendarSource); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if action == "discover" {
		choices, err := s.discoverCalendars(r.Context(), req.calendarSource)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, map[string]any{"calendars": choices})
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 200 {
		writeJSON(w, 400, map[string]string{"error": "calendar name required (up to 200 characters)"})
		return
	}
	subs, err := s.subscriptionSources(r.Context(), au.ID)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	if len(subs) >= 20 {
		writeJSON(w, 400, map[string]string{"error": "maximum 20 subscriptions"})
		return
	}
	conn.calendarSource = req.calendarSource
	sub := calendarSubscription{ID: "external-" + storage.NewID(), UserID: au.ID, Kind: req.Kind, Name: req.Name, Writable: req.Writable}
	if err := s.sealConnection(&sub, conn); err != nil {
		w.WriteHeader(500)
		return
	}
	s.syncSubscription(r.Context(), &sub)
	if sub.Error != "" {
		writeJSON(w, 400, map[string]string{"error": sub.Error})
		return
	}
	s.calendarSubscriptionsMu.Lock()
	defer s.calendarSubscriptionsMu.Unlock()
	subs, err = s.subscriptionSources(r.Context(), au.ID)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	if len(subs) >= 20 {
		writeJSON(w, 400, map[string]string{"error": "maximum 20 subscriptions"})
		return
	}
	if err = s.saveSubscription(r.Context(), sub); err != nil {
		w.WriteHeader(500)
		return
	}
	writeJSON(w, 201, map[string]string{"id": sub.ID})
}
