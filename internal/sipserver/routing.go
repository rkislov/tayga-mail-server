package sipserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/migrate"
	"github.com/tayga/tms/internal/storage"
)

var ErrSIPRoutingInvalid = errors.New("invalid SIP routing configuration")

type RoutingPlan struct {
	Revision int64                `json:"revision"`
	Source   string               `json:"source,omitempty"`
	Trunks   []RoutingTrunk       `json:"trunks"`
	Dialplan []config.SIPDialRule `json:"dialplan"`
	Voice    VoiceConfig          `json:"voice"`
}

type RoutingTrunk struct {
	config.SIPTrunkConfig
	Password    *string `json:"password,omitempty"`
	PasswordSet bool    `json:"password_set,omitempty"`
}

type routingDocument struct {
	Trunks   []storedTrunk        `json:"trunks"`
	Dialplan []config.SIPDialRule `json:"dialplan"`
	Voice    VoiceConfig          `json:"voice"`
}

type storedTrunk struct {
	config.SIPTrunkConfig
	Secret []byte `json:"secret,omitempty"`
}

type routingSnapshot struct {
	records       []storage.SIPRoutingRecord
	trunks        []*trunk
	outboundRules map[string][]outboundRule
	voice         map[string]*tenantVoice
}

type routingManager struct {
	bootstrap config.SIPConfig
	key       []byte
	mu        sync.Mutex
	active    atomic.Pointer[routingSnapshot]
	trunks    map[registrarKey]*trunkObservation
}

type registrarKey struct {
	Tenant, Name, Peer, Domain, Contact, User, Password string
	Register                                            bool
}

func (t *trunk) observationKey() registrarKey {
	return registrarKey{t.tenantID, t.name, t.peer.String(), t.domain, t.dialogs.ContactHDR.Address.String(),
		t.credentials.Username, t.credentials.Password, t.register}
}

func (s *Server) document(row storage.SIPRoutingRecord) (routingDocument, error) {
	var doc routingDocument
	if row.Revision != 0 {
		if err := json.Unmarshal([]byte(row.Document), &doc); err != nil {
			return doc, err
		}
		return doc, nil
	}
	for _, spec := range s.routing.bootstrap.TrunkList() {
		if spec.Tenant == row.TenantName {
			doc.Trunks = append(doc.Trunks, storedTrunk{SIPTrunkConfig: spec})
		}
	}
	for _, rule := range s.routing.bootstrap.Dialplan {
		if rule.Tenant == row.TenantName {
			doc.Dialplan = append(doc.Dialplan, rule)
		}
	}
	return doc, nil
}

func (s *Server) GetRouting(ctx context.Context, tenantID string) (RoutingPlan, error) {
	rows, err := s.store.ListSIPRouting(ctx)
	if err != nil {
		return RoutingPlan{}, err
	}
	for _, r := range rows {
		if r.TenantID == tenantID {
			return s.routingView(r)
		}
	}
	return RoutingPlan{}, storage.ErrNotFound
}

func (s *Server) routingView(row storage.SIPRoutingRecord) (RoutingPlan, error) {
	doc, err := s.document(row)
	if err != nil {
		return RoutingPlan{}, err
	}
	view := RoutingPlan{Revision: row.Revision, Source: "database", Trunks: []RoutingTrunk{}, Dialplan: append([]config.SIPDialRule{}, doc.Dialplan...), Voice: doc.Voice}
	if row.Revision == 0 {
		view.Source = "bootstrap"
	}
	for _, item := range doc.Trunks {
		spec := item.SIPTrunkConfig
		if row.Revision == 0 && len(doc.Dialplan) == 0 {
			for _, prefix := range spec.OutboundPrefixes {
				view.Dialplan = append(view.Dialplan, config.SIPDialRule{Trunk: spec.Name, Prefix: prefix, Extensions: spec.OutboundExtensions})
			}
		}
		set := len(item.Secret) > 0 || spec.PasswordEnv != ""
		spec.PasswordEnv, spec.Tenant = "", ""
		spec.OutboundPrefixes, spec.OutboundExtensions = nil, nil
		view.Trunks = append(view.Trunks, RoutingTrunk{SIPTrunkConfig: spec, PasswordSet: set})
	}
	for i := range view.Dialplan {
		view.Dialplan[i].Tenant = ""
	}
	return view, nil
}

func (s *Server) PutRouting(ctx context.Context, tenantID string, plan RoutingPlan) (RoutingPlan, error) {
	s.routing.mu.Lock()
	defer s.routing.mu.Unlock()
	var next *routingSnapshot
	rows, err := s.store.ChangeSIPRouting(ctx, tenantID, plan.Revision, func(items []storage.SIPRoutingRecord) (string, error) {
		for i, row := range items {
			if row.TenantID != tenantID {
				continue
			}
			doc, err := s.updatedRouting(row, plan)
			if err != nil {
				return "", err
			}
			raw, err := json.Marshal(doc)
			if err != nil {
				return "", err
			}
			proposed := slices.Clone(items)
			proposed[i].Document, proposed[i].Revision = string(raw), row.Revision+1
			next, err = s.compileRouting(proposed)
			if err != nil {
				return "", fmt.Errorf("%w: %v", ErrSIPRoutingInvalid, err)
			}
			return string(raw), nil
		}
		return "", storage.ErrNotFound
	})
	if err != nil {
		return RoutingPlan{}, err
	}
	s.publishRouting(next)
	for _, r := range rows {
		if r.TenantID == tenantID {
			return s.routingView(r)
		}
	}
	return RoutingPlan{}, storage.ErrNotFound
}

func (s *Server) updatedRouting(row storage.SIPRoutingRecord, plan RoutingPlan) (routingDocument, error) {
	old, err := s.document(row)
	if err != nil {
		return routingDocument{}, err
	}
	byName := make(map[string]storedTrunk, len(old.Trunks))
	for _, t := range old.Trunks {
		byName[t.Name] = t
	}
	doc := routingDocument{Trunks: []storedTrunk{}, Dialplan: slices.Clone(plan.Dialplan), Voice: plan.Voice}
	for _, input := range plan.Trunks {
		spec := input.SIPTrunkConfig
		if spec.PasswordEnv != "" {
			return doc, fmt.Errorf("%w: supply trunk passwords directly", ErrSIPRoutingInvalid)
		}
		spec.Tenant, spec.OutboundPrefixes, spec.OutboundExtensions = row.TenantName, nil, nil
		item := storedTrunk{SIPTrunkConfig: spec}
		previous := byName[spec.Name]
		if input.Password != nil && *input.Password != "" {
			if len(*input.Password) > 1024 || spec.Username == "" {
				return doc, fmt.Errorf("%w: a trunk password requires a username", ErrSIPRoutingInvalid)
			}
			item.Secret, err = migrate.SealScopedSecret(s.routing.key, secretScope(row.TenantID, spec.Name), *input.Password)
			if err != nil {
				return doc, err
			}
		} else if input.Password == nil && spec.Username != "" && sameCredentialTarget(previous.SIPTrunkConfig, spec) {
			item.PasswordEnv, item.Secret = previous.PasswordEnv, previous.Secret
		}
		doc.Trunks = append(doc.Trunks, item)
	}
	for i := range doc.Dialplan {
		doc.Dialplan[i].Tenant = row.TenantName
	}
	return doc, nil
}

func sameCredentialTarget(a, b config.SIPTrunkConfig) bool {
	return a.Name == b.Name && a.Peer == b.Peer && a.Domain == b.Domain && a.Username == b.Username
}

func secretScope(id, name string) string { return "tayga-sip-trunk-v1\x00" + id + "\x00" + name }

func (s *Server) compileRouting(rows []storage.SIPRoutingRecord) (*routingSnapshot, error) {
	next := &routingSnapshot{records: rows, voice: make(map[string]*tenantVoice)}
	effective := config.SIPConfig{Enabled: true, Listen: s.addr.String()}
	var inputs []storedTrunk
	owners := make(map[string]string, len(rows))
	for _, row := range rows {
		owners[row.TenantName] = row.TenantID
		doc, err := s.document(row)
		if err != nil {
			return nil, err
		}
		var voice *tenantVoice
		if current := s.routing.active.Load(); current != nil {
			voice = current.voice[row.TenantID]
		}
		if voice == nil || !reflect.DeepEqual(voice.config, doc.Voice) {
			voice, err = compileVoice(doc.Voice)
			if err != nil {
				return nil, fmt.Errorf("organization %s: %w", row.TenantName, err)
			}
		}
		if !s.addr.Addr().Is4() && (voice.recording || voice.voicemail || len(voice.menus) > 0 || len(voice.queues) > 0) {
			return nil, fmt.Errorf("SIP voice services require an IPv4 listener")
		}
		next.voice[row.TenantID] = voice
		for _, item := range doc.Trunks {
			item.Tenant = row.TenantName
			item.HasPassword = len(item.Secret) > 0
			inputs = append(inputs, item)
			effective.Trunks = append(effective.Trunks, item.SIPTrunkConfig)
		}
		for _, queue := range doc.Voice.Queues {
			if c := queue.Callback; c != nil && c.Trunk != "" &&
				!slices.ContainsFunc(doc.Trunks, func(t storedTrunk) bool { return t.Name == c.Trunk && t.CallerID != "" }) {
				return nil, fmt.Errorf("organization %s: callback for SIP queue %s requires a trunk with a caller ID", row.TenantName, queue.Extension)
			}
		}
		for _, rule := range doc.Dialplan {
			rule.Tenant = row.TenantName
			effective.Dialplan = append(effective.Dialplan, rule)
		}
	}
	if err := effective.Validate(); err != nil {
		return nil, err
	}
	for _, item := range inputs {
		var password string
		var err error
		tenantID := owners[item.Tenant]
		if len(item.Secret) > 0 {
			password, err = migrate.OpenScopedSecret(s.routing.key, secretScope(tenantID, item.Name), item.Secret)
			if err != nil {
				return nil, fmt.Errorf("trunk %s/%s password could not be decrypted", item.Tenant, item.Name)
			}
		}
		t, err := s.openTrunk(item.SIPTrunkConfig, tenantID, password)
		if err != nil {
			return nil, err
		}
		next.trunks = append(next.trunks, t)
	}
	next.loadDialplan(effective.Dialplan)
	return next, nil
}

func (s *Server) publishRouting(next *routingSnapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return
	}
	workers := make(map[registrarKey]*trunkObservation)
	for _, t := range next.trunks {
		key := t.observationKey()
		if worker, ok := s.routing.trunks[key]; ok {
			workers[key] = worker
			continue
		}
		worker := &trunkObservation{}
		workers[key] = worker
		if t.register {
			ctx, cancel := context.WithCancel(s.ctx)
			worker.cancel = cancel
			s.handlers.Go(func() { s.refreshTrunkRegistration(ctx, t, worker) })
		}
	}
	for key, worker := range s.routing.trunks {
		if _, active := workers[key]; !active && worker.cancel != nil {
			worker.cancel()
		}
	}
	s.routing.trunks = workers
	s.routing.active.Store(next)
}

func (s *Server) watchRouting() {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.routing.mu.Lock()
			ctx, cancel := context.WithTimeout(s.ctx, 2*time.Second)
			rows, err := s.store.ListSIPRouting(ctx)
			cancel()
			if err == nil && !slices.Equal(rows, s.routing.active.Load().records) {
				var state *routingSnapshot
				state, err = s.compileRouting(rows)
				if err == nil {
					s.publishRouting(state)
				}
			}
			if err != nil && s.ctx.Err() == nil {
				s.log.Warn("SIP routing refresh failed", "error", err)
			}
			s.routing.mu.Unlock()
		}
	}
}
