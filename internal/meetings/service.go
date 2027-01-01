package meetings

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/meetingmedia"
	"github.com/tayga/tms/internal/storage"
)

const (
	Capacity     = meetingmedia.StageSize
	MaxOfferSize = meetingmedia.MaxOfferSize
	roomLease    = 2 * time.Hour // rolling lease, renewed by successful media heartbeats
	roomIdle     = 5 * time.Minute
	memberLease  = 30 * time.Second
)

var (
	ErrNotFound       = errors.New("meeting not found")
	ErrFull           = errors.New("meeting is full")
	ErrLimit          = errors.New("meeting limit reached")
	ErrConflict       = errors.New("meeting session already active")
	ErrInvalid        = errors.New("invalid meeting request")
	ErrUnavailable    = errors.New("meeting service unavailable")
	ErrGuestAdmission = errors.New("guest admission required")
	ErrLobbyDecided   = errors.New("guest admission was already decided")
	ErrLobbyExpired   = errors.New("guest admission request expired")
)

type Account struct {
	TenantID, UserID, Name, Email string
	GuestInvite                   string
}

type CreateOptions struct {
	Title    string   `json:"title"`
	Webinar  bool     `json:"webinar"`
	Speakers []string `json:"speakers"`
}

// An empty effect is the default for new rooms and older snapshots.
// "off" is an explicit organizer command, distinct from a regular heartbeat.
func validEffect(effect string) bool {
	switch effect {
	case "", "off", "winter", "spring", "summer", "autumn":
		return true
	}
	return false
}

type Room struct {
	Effect         string    `json:"effect,omitempty"`
	ID             string    `json:"id"`
	Title          string    `json:"title"`
	Expires        time.Time `json:"expires_at"`
	ElapsedSeconds int64     `json:"elapsed_seconds"`
	Participants   int       `json:"participants"`
	Capacity       int       `json:"capacity"`
	StageSize      int       `json:"stage_size"`
	Webinar        bool      `json:"webinar"`
}

type MediaState struct {
	Mic    bool `json:"mic"`
	Camera bool `json:"camera"`
	Screen bool `json:"screen"`
}

type Participant struct {
	AudioChannels *meetingmedia.AudioChannels `json:"audio_channels,omitempty"`
	ID            string                      `json:"id"`
	Name          string                      `json:"name"`
	Slot          int                         `json:"slot"`
	Guest         bool                        `json:"guest,omitempty"`
	MediaState
}

type ICEServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username"`
	Credential string   `json:"credential"`
}

type Join struct {
	Session           string      `json:"session"`
	Slot              int         `json:"slot"`
	Room              Room        `json:"room"`
	ICEServers        []ICEServer `json:"ice_servers,omitempty"`
	CanModerateGuests bool        `json:"can_moderate_guests,omitempty"`
}

type State struct {
	CanManageEffects   bool           `json:"can_manage_effects,omitempty"`
	Recording          bool           `json:"recording,omitempty"`
	RecordingAutomatic bool           `json:"recording_automatic,omitempty"`
	RecordingSpeech    bool           `json:"recording_speech,omitempty"`
	RecordingPart      int            `json:"recording_part,omitempty"`
	CanRecord          bool           `json:"can_record,omitempty"`
	RecordingID        string         `json:"recording_id,omitempty"`
	RecordingStatus    string         `json:"recording_status,omitempty"`
	CanManageAudio     bool           `json:"can_manage_audio,omitempty"`
	ActiveSpeaker      string         `json:"active_speaker,omitempty"`
	Reconnect          bool           `json:"reconnect,omitempty"`
	ICEServers         []ICEServer    `json:"ice_servers,omitempty"`
	Room               Room           `json:"room"`
	Participants       []Participant  `json:"participants"`
	WaitingGuests      []WaitingGuest `json:"waiting_guests,omitempty"`
}

type meetingRoom struct {
	effect                       string
	record                       recordingState
	restores                     []restorePart
	recordBusy                   bool
	shards                       []*mediaNode
	id, title, tenant, owner     string
	expires, emptySince, started time.Time
	members                      map[string]*member
	byUser                       map[string]*member
	lobby                        map[string]*lobbyEntry
	speakers                     map[string]int
	banned                       map[string]string // user or guest identity to removed session
	slots                        [meetingmedia.MaxStageSize]*member
	mediaSlots                   int
	ready                        int
	stage                        *mediaNode
	reserved                     bool
	webinar                      bool
}

type mediaNode struct {
	client                   meetingmedia.Client
	capacity, used, reserved int
	unavailableUntil         time.Time
	onUnavailable            func(time.Time)
}

type member struct {
	channels           *meetingmedia.AudioChannels
	windows            int
	id, user, name     string
	slot               int
	expires            time.Time
	cancel             context.CancelFunc
	ctx                context.Context
	node               *mediaNode
	negotiating, ready bool
	reconnect          bool
	guestInvite        string
	joinKey            string // digest of a caller-supplied idempotency key
	state              MediaState
}

type Service struct {
	nodesPerRoom     int
	recordingEnabled bool
	autoRecord       bool
	// Set only on a command-scoped cluster instance.
	joinKey      string
	ended        bool
	beforeJoin   func(bool) error
	relocating   bool
	afterCommit  []func()
	mediaErr     error
	mu           sync.Mutex
	rooms        map[string]*meetingRoom
	nodes        []*mediaNode
	roomCapacity int
	http         *http.Client
	turnURLs     []string
	turnSecret   []byte
	ctx          context.Context
	cancel       context.CancelFunc
	done         chan struct{}
}

func Start(ctx context.Context, cfg config.MeetingsConfig) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	token := os.Getenv(cfg.MediaTokenEnv)
	if len(token) < 32 || len(token) > 256 {
		return nil, fmt.Errorf("meetings media variable %s must contain a 32–256 byte token", cfg.MediaTokenEnv)
	}
	var turnSecret []byte
	if cfg.TURNSecretEnv != "" {
		turnSecret = []byte(os.Getenv(cfg.TURNSecretEnv))
		if len(turnSecret) == 0 {
			return nil, fmt.Errorf("meetings TURN variable %s is empty", cfg.TURNSecretEnv)
		}
	}
	client, err := meetingmedia.HTTPClient(cfg.MediaCAFile)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	s := &Service{rooms: make(map[string]*meetingRoom), http: client, turnURLs: slices.Clone(cfg.TURNURLs),
		nodesPerRoom: cfg.NodesPerRoom, recordingEnabled: cfg.Recording, autoRecord: cfg.AutoRecord, turnSecret: turnSecret, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	for _, node := range cfg.Nodes {
		s.roomCapacity = max(s.roomCapacity, min(Capacity, node.Capacity))
		s.nodes = append(s.nodes, &mediaNode{client: meetingmedia.Client{Origin: node.URL, Token: token, HTTP: client}, capacity: node.Capacity})
	}
	if cfg.RoomCapacity != 0 {
		s.roomCapacity = cfg.RoomCapacity
	}
	go s.maintain()
	return s, nil
}

func (s *Service) Close() { s.cancel(); <-s.done }

func (s *Service) Create(account Account, input CreateOptions) (Room, error) {
	return s.create(account, storage.NewID(), input)
}

// EnsureRoom restores media state on demand for an already authorized VKS room.
func (s *Service) EnsureRoom(owner Account, id string, input CreateOptions) (Room, error) {
	return s.create(owner, id, input)
}

func (s *Service) create(account Account, id string, input CreateOptions) (Room, error) {
	title := strings.TrimSpace(input.Title)
	if title == "" || !utf8.ValidString(title) || len(title) > 240 || strings.ContainsFunc(title, unicode.IsControl) ||
		len(input.Speakers) > meetingmedia.WebinarStageSize-1 || (!input.Webinar && len(input.Speakers) > 0) {
		return Room{}, ErrInvalid
	}
	speakers := make(map[string]int, len(input.Speakers))
	for _, email := range input.Speakers {
		email = strings.ToLower(strings.TrimSpace(email))
		parsed, err := mail.ParseAddress(email)
		if err != nil || parsed.Address != email || email == strings.ToLower(account.Email) {
			return Room{}, ErrInvalid
		}
		if _, ok := speakers[email]; ok {
			return Room{}, ErrInvalid
		}
		speakers[email] = 1 + len(speakers)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return Room{}, ErrUnavailable
	}
	if existing := s.rooms[id]; existing != nil {
		if existing.tenant != account.TenantID || existing.owner != account.UserID {
			return Room{}, ErrNotFound
		}
		if time.Now().Before(existing.expires) {
			return existing.view(), nil
		}
		for _, member := range existing.members {
			s.detach(existing, member, time.Now())
		}
		delete(s.rooms, id)
	}
	if len(s.rooms) >= 1024 {
		return Room{}, ErrLimit
	}
	own, tenant := 0, 0
	for _, room := range s.rooms {
		if room.tenant == account.TenantID {
			tenant++
			if room.owner == account.UserID {
				own++
			}
		}
	}
	if own >= 4 || tenant >= 256 {
		return Room{}, ErrLimit
	}
	mediaSlots := s.roomCapacity
	if input.Webinar {
		mediaSlots = meetingmedia.WebinarStageSize
	}
	now := time.Now()
	room := &meetingRoom{id: id, title: title, tenant: account.TenantID, owner: account.UserID, mediaSlots: mediaSlots,
		expires: now.Add(roomLease), emptySince: now, members: make(map[string]*member), byUser: make(map[string]*member), webinar: input.Webinar, speakers: speakers}
	s.rooms[room.id] = room
	return room.view(), nil
}

func (s *Service) List(account Account) []Room {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	result := []Room{}
	for _, r := range s.rooms {
		if r.tenant == account.TenantID && r.owner == account.UserID && now.Before(r.expires) {
			result = append(result, r.view())
		}
	}
	slices.SortFunc(result, func(a, b Room) int { return b.Expires.Compare(a.Expires) })
	return result
}

// HasRoom also counts expired rooms until the service has detached their
// members and released the corresponding media reservations.
func (s *Service) HasRoom(tenant, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rooms[id]
	return r != nil && r.tenant == tenant
}

func (s *Service) Room(account Account, id string) (Room, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.room(account, id)
	if r == nil {
		return Room{}, ErrNotFound
	}
	return r.view(), nil
}

func (s *Service) Join(account Account, id string) (Join, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return Join{}, ErrUnavailable
	}
	r := s.room(account, id)
	if r == nil {
		return Join{}, ErrNotFound
	}
	if r.banned[account.UserID] != "" {
		return Join{}, ErrNotFound
	}
	if old := r.byUser[account.UserID]; old != nil {
		if s.joinKey != "" && old.joinKey == s.joinKey && old.guestInvite == account.GuestInvite && time.Now().Before(old.expires) {
			return Join{Session: old.id, Slot: old.slot, Room: r.view(), ICEServers: s.iceServers(r, old)}, nil
		}
		return Join{}, ErrConflict
	}
	if account.GuestInvite != "" {
		entry := r.guestEntry(account, time.Now())
		if entry == nil || entry.status != LobbyAdmitted {
			return Join{}, ErrGuestAdmission
		}
		account.Name = entry.Name
	}
	if len(r.members) >= r.capacity() {
		return Join{}, ErrFull
	}
	slot := -1
	if r.webinar {
		if r.owner == account.UserID {
			slot = 0
		} else if speaker, ok := r.speakers[strings.ToLower(account.Email)]; ok {
			slot = speaker
		}
	} else {
		for i, occupant := range r.slots[:r.mediaSlots] {
			if occupant == nil {
				slot = i
				break
			}
		}
	}
	if slot >= 0 && r.slots[slot] != nil {
		return Join{}, ErrConflict
	}
	if s.beforeJoin != nil {
		if err := s.beforeJoin(r.webinar); err != nil {
			return Join{}, err
		}
		if !r.reserved {
			r.stage = nil
		}
	}
	reserve := r.stageSize()
	if !r.webinar && r.mediaSlots > meetingmedia.StageSize && !r.reserved && s.nodesPerRoom > 1 {
		if err := s.reserveShards(r); err != nil {
			return Join{}, err
		}
	}
	if r.stage == nil {
		stage := s.selectNode(reserve)
		if stage == nil {
			return Join{}, ErrLimit
		}
		r.stage = stage
	}
	newReservation := !r.reserved
	if newReservation {
		if r.stage.used+r.stage.reserved+reserve > r.stage.capacity || time.Now().Before(r.stage.unavailableUntil) {
			return Join{}, ErrLimit
		}
		r.stage.reserved += reserve
		r.reserved = true
	}
	node := r.nodeForSlot(slot)
	if slot < 0 {
		node = s.selectNode(1)
		if node == nil {
			if newReservation {
				r.stage.reserved -= reserve
				r.reserved = false
			}
			return Join{}, ErrLimit
		}
		node.used++
	}
	ctx, cancel := context.WithCancel(s.ctx)
	p := &member{id: storage.NewID(), user: account.UserID, name: account.Name, guestInvite: account.GuestInvite, slot: slot, expires: time.Now().Add(memberLease), ctx: ctx, cancel: cancel, node: node}
	p.joinKey = s.joinKey
	r.members[p.id], r.byUser[p.user] = p, p
	if account.GuestInvite != "" {
		delete(r.lobby, account.UserID)
	}
	if slot >= 0 {
		r.slots[slot] = p
	}
	return Join{Session: p.id, Slot: slot, Room: r.view(), ICEServers: s.iceServers(r, p)}, nil
}

func (s *Service) selectNode(cost int) *mediaNode {
	var best *mediaNode
	for _, n := range s.nodes {
		load := n.used + n.reserved
		if load+cost > n.capacity || time.Now().Before(n.unavailableUntil) {
			continue
		}
		if best == nil || load*best.capacity < (best.used+best.reserved)*n.capacity {
			best = n
		}
	}
	return best
}

func (s *Service) Negotiate(ctx context.Context, account Account, id, session, offer string) (string, error) {
	return s.NegotiateWindows(ctx, account, id, session, offer, 0)
}

func (s *Service) NegotiateWindows(ctx context.Context, account Account, id, session, offer string, windows int) (string, error) {
	if len(offer) == 0 || len(offer) > MaxOfferSize {
		return "", ErrInvalid
	}
	s.mu.Lock()
	r := s.room(account, id)
	p := r.member(account, session)
	if p == nil {
		s.mu.Unlock()
		return "", ErrNotFound
	}
	if !meetingmedia.ValidVideoWindows(r.mediaSlots, windows) {
		s.mu.Unlock()
		return "", ErrInvalid
	}
	if p.negotiating || p.ready {
		s.mu.Unlock()
		return "", ErrConflict
	}
	p.negotiating = true
	upstream := ""
	if p.slot < 0 && p.node != r.stage {
		upstream = r.stage.client.Origin
	}
	origin := p.node
	mediaClient := origin.client.WithAudio(p.channels)
	request := meetingmedia.Offer{SpeakerName: p.name, SDP: offer, Slot: p.slot, StageSize: r.mediaSlots, Upstream: upstream, VideoWindows: windows}
	if b := r.bridges(origin); b != nil {
		request.BridgeOrigin, request.Bridges = b.BridgeOrigin, b.Bridges
	}
	nodes := slices.Clone(s.nodes)
	retrying := p.reconnect
	s.mu.Unlock()
	setup, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stop := context.AfterFunc(p.ctx, cancel)
	defer stop()
	answer, err := mediaClient.Connect(setup, id, session, request)
	var spare map[*mediaNode]int
	if retrying && errors.Is(err, meetingmedia.ErrUnavailable) && ctx.Err() == nil {
		spare = probeReplacements(ctx, nodes, origin)
	}
	s.mu.Lock()
	if r.members[p.id] != p {
		s.mu.Unlock()
		return "", ErrNotFound
	}
	if spare != nil {
		p.negotiating = false
		e := s.relocate(ctx, r, origin, spare)
		s.mu.Unlock()
		if e != nil {
			return "", e
		}
		// The next client attempt reuses the same session on the new node.
		return "", ErrUnavailable
	}
	if s.beforeJoin != nil && errors.Is(err, meetingmedia.ErrGeneration) {
		// Never detach or send a compensating DELETE on behalf of an
		// unacknowledged incarnation. Roll back the command instead.
		s.mediaErr = err
		s.mu.Unlock()
		return "", ErrUnavailable
	}
	if err == nil && setup.Err() == nil && r.members[p.id] == p && time.Now().Before(r.expires) {
		p.windows = windows
		p.negotiating, p.ready, p.reconnect, p.expires = false, true, false, time.Now().Add(memberLease)
		r.ready++
		if r.started.IsZero() {
			r.started = time.Now()
		}
		r.renew(time.Now())
		// Commit the policy decision with the offer. An existing intent (including
		// an explicit stop) must never be replaced by a repeat offer.
		if s.recordingEnabled && s.autoRecord && r.record.ID == "" && r.organizer(p) {
			r.record = newRecording(p.id, "grid", "combined", true)
		}
		s.mu.Unlock()
		return answer, nil
	}
	if errors.Is(err, meetingmedia.ErrUnavailable) && setup.Err() == nil {
		p.node.unavailableUntil = time.Now().Add(5 * time.Second)
		if p.node.onUnavailable != nil {
			p.node.onUnavailable(p.node.unavailableUntil)
		}
	}
	if p.reconnect && time.Now().Before(p.expires) {
		p.negotiating = false
		s.mu.Unlock()
		// A lost answer may have left a live peer. Keep the reservation,
		// but dispose of the abandoned negotiation before the next offer.
		if !errors.Is(err, meetingmedia.ErrInvalid) {
			s.release(id, p)
		}
		if errors.Is(err, meetingmedia.ErrInvalid) {
			return "", ErrInvalid
		}
		return "", ErrUnavailable
	}
	s.detach(r, p, time.Now())
	s.mu.Unlock()
	s.release(r.id, p)
	if errors.Is(err, meetingmedia.ErrInvalid) {
		return "", ErrInvalid
	}
	if errors.Is(err, meetingmedia.ErrCapacity) {
		return "", ErrLimit
	}
	if errors.Is(err, meetingmedia.ErrConflict) {
		return "", ErrConflict
	}
	return "", ErrUnavailable
}

func (s *Service) State(ctx context.Context, account Account, id, session string, input MediaState) (State, error) {
	return s.Sync(ctx, account, id, session, StateRequest{MediaState: input})
}

type AudioAssignment struct {
	Target string  `json:"target"`
	Send   *uint16 `json:"send"`
	Listen *uint16 `json:"listen"`
}

type StateRequest struct {
	Effect          string           `json:"effect,omitempty"`
	RecordingAction string           `json:"recording_action,omitempty"`
	RecordingLayout string           `json:"recording_layout,omitempty"`
	RecordingScreen string           `json:"recording_screen,omitempty"`
	AudioAssignment *AudioAssignment `json:"audio_assignment,omitempty"`
	MediaState
	Subscriptions SubscriptionSlots `json:"subscriptions,omitzero"`
	Restart       bool              `json:"restart,omitempty"`
}

func (s *Service) Sync(ctx context.Context, account Account, id, session string, input StateRequest) (State, error) {
	s.mu.Lock()
	r := s.room(account, id)
	p := r.member(account, session)
	if p == nil || !p.ready && !p.reconnect {
		s.mu.Unlock()
		return State{}, ErrNotFound
	}
	// Webinar organizers can record their stage. Audio-channel assignment
	// remains specific to ordinary meetings, including for the organizer.
	organizer := r.organizer(p)
	canManageAudio := organizer && !r.webinar
	if input.Effect != "" && (!organizer || !p.ready || p.reconnect || input.Restart || !validEffect(input.Effect)) {
		s.mu.Unlock()
		return State{}, ErrInvalid
	}
	previousRecord := r.record
	rec, action, recErr := s.recordRequest(r, p, organizer, input)
	if recErr != nil {
		s.mu.Unlock()
		return State{}, recErr
	}
	if a := input.AudioAssignment; a != nil {
		if !canManageAudio || input.Restart || a.Send == nil || a.Listen == nil || *a.Send > meetingmedia.AllChannels || *a.Listen > meetingmedia.AllChannels ||
			a.Target != "*" && (r.members[a.Target] == nil || !r.members[a.Target].ready) {
			s.mu.Unlock()
			return State{}, ErrInvalid
		}
	}
	var body any
	if input.Subscriptions != nil {
		if r.mediaSlots <= meetingmedia.StageSize || len(input.Subscriptions) > max(p.windows, meetingmedia.SubscriptionSize) {
			s.mu.Unlock()
			return State{}, ErrInvalid
		}
		for i, slot := range input.Subscriptions {
			if slot < 0 || slot >= r.mediaSlots || slot == p.slot || slices.Contains(input.Subscriptions[:i], slot) {
				s.mu.Unlock()
				return State{}, ErrInvalid
			}
		}
		body = meetingmedia.Subscriptions{Slots: input.Subscriptions}
	}
	if p.reconnect {
		s.retryStandalone(r, time.Now())
		reply := s.reconnectState(r, p)
		s.mu.Unlock()
		return reply, nil
	}
	if action != "" {
		if r.recordBusy {
			s.mu.Unlock()
			return State{}, ErrUnavailable
		}
		r.recordBusy = true
		// A coincident outage must not turn an explicit stop into a new part.
		if action == "stop" {
			r.record = rec
			previousRecord = rec
		}
	}
	node := p.node
	mediaClient := node.client.WithAudio(p.channels).WithBridges(r.bridges(node))
	nodes := slices.Clone(s.nodes)
	s.mu.Unlock()
	call, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	var speaker string
	var err error
	if input.Restart {
		err = node.client.Call(call, http.MethodDelete, id+"/peers/"+session, nil, nil)
	} else {
		speaker, err = mediaClient.Refresh(call, id, session, body)
	}
	uncertain := false
	if err == nil && action != "" {
		rec, uncertain = rec.issue(ctx, node.client, id, action, meetingmedia.ArchiveScope(r.tenant, r.owner, id))
	}
	var spare map[*mediaNode]int
	if errors.Is(err, meetingmedia.ErrUnavailable) && ctx.Err() == nil {
		spare = probeReplacements(ctx, nodes, node)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A standalone room is authoritative as soon as the locked transition
	// completes. Cluster rooms dispatch only from the commit hook.
	if s.beforeJoin == nil && s.rooms[id] == r {
		defer func() { s.retryStandalone(r, time.Now()) }()
	}
	if action != "" {
		r.recordBusy = false
		// Preserve the intent even if the caller went away after the SFU accepted it.
		if err == nil && previousRecord == r.record && r.member(account, session) == p && !p.reconnect && s.rooms[id] == r {
			r.record = rec
		}
	}
	if ctx.Err() != nil {
		return State{}, ctx.Err()
	}
	current := r.member(account, session)
	if current == nil || s.rooms[id] != r {
		return State{}, ErrNotFound
	}
	if current != p || p.reconnect {
		if current.reconnect {
			return s.reconnectState(r, current), nil
		}
		return State{}, ErrUnavailable
	}
	if s.beforeJoin != nil && errors.Is(err, meetingmedia.ErrGeneration) {
		s.mediaErr = err
		return State{}, ErrUnavailable
	}
	if errors.Is(err, meetingmedia.ErrNotFound) || input.Restart && err == nil {
		r.resumeRecording(p.id, s.recordingEnabled && input.RecordingAction != "stop")
		p.ready, p.reconnect = false, true
		r.ready--
		return s.reconnectState(r, p), nil
	}
	if spare != nil {
		if e := s.relocate(ctx, r, node, spare); e != nil {
			return State{}, e
		}
		return s.reconnectState(r, r.members[session]), nil
	}
	if err != nil {
		return State{}, ErrUnavailable
	}
	// State polling can be much faster than the peer lease. Persist a lease
	// renewal at most once per 5s, but never defer actual media state changes.
	if s.beforeJoin == nil || time.Until(p.expires) <= memberLease-5*time.Second {
		p.expires = time.Now().Add(memberLease)
		r.renew(time.Now())
	}
	if p.slot >= 0 {
		p.state = input.MediaState
	}
	// Store the assignment in the same transaction as the state command.
	// The next lease update (or a new offer after failover) applies it at
	// the media node. Never accept channel masks directly from a listener.
	if a := input.AudioAssignment; a != nil {
		channels := &meetingmedia.AudioChannels{Send: *a.Send, Listen: *a.Listen}
		if a.Target == "*" {
			for _, member := range r.members {
				if member.ready {
					member.channels = channels
				}
			}
		} else if target := r.members[a.Target]; target != nil && target.ready {
			target.channels = channels
		} else {
			return State{}, ErrNotFound
		}
	}
	if input.Effect != "" {
		r.effect = input.Effect
	}
	result := State{Room: r.view(), Participants: []Participant{}, CanManageAudio: canManageAudio, Recording: r.record.Status == "recording", RecordingPart: r.record.Part, RecordingAutomatic: r.record.Automatic, RecordingSpeech: r.record.Speech}
	if organizer {
		result.CanManageEffects = true
		result.CanRecord = s.recordingEnabled
		result.RecordingID, result.RecordingStatus = r.record.ID, r.record.Status
		if uncertain {
			result.RecordingStatus = "unavailable"
		}
	}
	if account.UserID == r.owner {
		result.WaitingGuests = r.waitingGuests(time.Now())
	}
	for _, other := range r.slots[:r.mediaSlots] {
		if other != nil && other.ready {
			if other.id == speaker && other.state.Mic && other.channels.Effective().Send&p.channels.Effective().Listen != 0 {
				result.ActiveSpeaker = speaker
			}
			entry := Participant{ID: other.id, Name: other.name, Slot: other.slot, Guest: other.guestInvite != "", MediaState: other.state}
			if canManageAudio {
				audio := other.channels.Effective()
				entry.AudioChannels = &audio
			}
			result.Participants = append(result.Participants, entry)
		}
	}
	return result, nil
}

func (s *Service) Leave(account Account, id, session string) error {
	s.mu.Lock()
	r := s.room(account, id)
	p := r.member(account, session)
	if p == nil {
		s.mu.Unlock()
		return ErrNotFound
	}
	s.detach(r, p, time.Now())
	s.mu.Unlock()
	if s.beforeJoin != nil {
		s.afterCommit = append(s.afterCommit, func() { s.release(r.id, p) })
	} else {
		s.release(r.id, p)
	}
	return nil
}

// RevokeGuests clears requests and disconnects participants using one invitation.
func (s *Service) RevokeGuests(tenantID, roomID, invite string) {
	if invite == "" {
		return
	}
	s.mu.Lock()
	var removed []*member
	if room := s.rooms[roomID]; room != nil && room.tenant == tenantID {
		for id, entry := range room.lobby {
			if entry.invite == invite {
				delete(room.lobby, id)
			}
		}
		for _, p := range room.members {
			if p.guestInvite == invite {
				s.detach(room, p, time.Now())
				removed = append(removed, p)
			}
		}
	}
	s.mu.Unlock()
	for _, p := range removed {
		if s.beforeJoin != nil {
			s.afterCommit = append(s.afterCommit, func() { s.release(roomID, p) })
		} else {
			go s.release(roomID, p)
		}
	}
}

// These lookups and detach require the service lock.
func (s *Service) room(account Account, id string) *meetingRoom {
	if room := s.rooms[id]; room != nil && room.tenant == account.TenantID && time.Now().Before(room.expires) {
		return room
	}
	return nil
}

func (r *meetingRoom) member(account Account, id string) *member {
	if r != nil {
		if p := r.members[id]; p != nil && p.user == account.UserID && time.Now().Before(p.expires) {
			return p
		}
	}
	return nil
}

// CanDial requires a live, negotiated organizer session. A link or a guest
// invitation alone cannot initiate trunk calls.
func (s *Service) CanDial(account Account, room, session string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.room(account, room)
	p := r.member(account, session)
	return p != nil && p.ready && !p.reconnect && r.organizer(p)
}

func (r *meetingRoom) organizer(p *member) bool {
	return p != nil && p.user == r.owner && p.guestInvite == "" && p.slot >= 0
}

func (r *meetingRoom) capacity() int {
	if r.webinar {
		return meetingmedia.MaxAudience
	}
	return r.mediaSlots
}

func (r *meetingRoom) stageSize() int {
	if r.webinar {
		return len(r.speakers) + 1
	}
	return r.mediaSlots
}

// Do not keep an abandoned room alive via previews or lobby polling.
func (r *meetingRoom) renew(now time.Time) {
	if r.expires.Sub(now) <= roomLease/2 && now.Before(r.expires) {
		r.expires = now.Add(roomLease)
	}
}

func (r *meetingRoom) view() Room {
	var elapsed int64
	if !r.started.IsZero() {
		elapsed = max(0, int64(time.Since(r.started)/time.Second))
	}
	return Room{Effect: r.effect, ElapsedSeconds: elapsed, ID: r.id, Title: r.title, Expires: r.expires, Participants: r.ready, Capacity: r.capacity(), StageSize: r.mediaSlots, Webinar: r.webinar}
}

func (s *Service) iceServers(r *meetingRoom, p *member) []ICEServer {
	if len(s.turnURLs) == 0 {
		return nil
	}
	username := strconv.FormatInt(r.expires.Unix(), 10) + ":" + p.id
	mac := hmac.New(sha1.New, s.turnSecret)
	mac.Write([]byte(username))
	return []ICEServer{{URLs: slices.Clone(s.turnURLs), Username: username, Credential: base64.StdEncoding.EncodeToString(mac.Sum(nil))}}
}

func (s *Service) detach(r *meetingRoom, p *member, now time.Time) {
	if r.members[p.id] != p {
		return
	}
	r.interruptRecording(p.id)
	delete(r.members, p.id)
	delete(r.byUser, p.user)
	if p.ready {
		r.ready--
	}
	if p.slot >= 0 {
		r.slots[p.slot] = nil
	} else {
		p.node.used--
	}
	if len(r.members) == 0 {
		r.emptySince = now
		r.started = time.Time{}
		r.effect = ""
		if r.reserved {
			if len(r.shards) > 0 {
				for i, n := range r.shards {
					n.reserved -= r.shardSize(i)
				}
				r.shards = nil
				r.stage = nil
			} else {
				r.stage.reserved -= r.stageSize()
			}
			r.reserved = false
		}
	}
	p.cancel()
}

func (s *Service) release(id string, p *member) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = p.node.client.Call(ctx, http.MethodDelete, id+"/peers/"+p.id, nil, nil)
}

func (s *Service) maintain() {
	defer close(s.done)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			s.reap(time.Now(), true)
			s.http.CloseIdleConnections()
			return
		case now := <-ticker.C:
			s.reap(now, false)
		}
	}
}

func (s *Service) reap(now time.Time, shutdown bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Media nodes expire peers independently when Tayga stops refreshing their leases.
	for id, r := range s.rooms {
		expired := shutdown || !now.Before(r.expires)
		for _, p := range r.members {
			if expired || !now.Before(p.expires) {
				s.detach(r, p, now)
			}
		}
		r.pruneLobby(now)
		if expired || len(r.members) == 0 && len(r.lobby) == 0 && !now.Before(r.emptySince.Add(roomIdle)) {
			delete(s.rooms, id)
		} else {
			s.retryStandalone(r, now)
		}
	}
}
