package sipserver

import (
	"context"
	"errors"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/storage"
)

var ErrTrunkProbeBusy = errors.New("SIP trunk was checked recently")

type TrunkDiagnostic struct {
	Name            string      `json:"name"`
	DomainID        string      `json:"domain_id,omitempty"`
	DomainName      string      `json:"domain_name,omitempty"`
	Peer            string      `json:"peer"`
	Registers       bool        `json:"registers"`
	Registration    *trunkCheck `json:"registration,omitempty"`
	RegisteredUntil *time.Time  `json:"registered_until,omitempty"`
	Probe           *trunkCheck `json:"probe,omitempty"`
}

type trunkCheck struct {
	At         time.Time `json:"at"`
	Status     int       `json:"sip_status,omitempty"`
	Problem    string    `json:"problem,omitempty"`
	DurationMS int64     `json:"duration_ms"`
}

type trunkObservation struct {
	cancel          context.CancelFunc
	probeStarted    time.Time
	probing         bool
	probe           *trunkCheck
	registration    *trunkCheck
	registeredUntil *time.Time
}

// trunkDiagnostic is called under the server lock.
func (s *Server) trunkDiagnostic(t *trunk) TrunkDiagnostic {
	row := TrunkDiagnostic{Name: t.name, DomainID: t.domainID, DomainName: t.domainName, Peer: t.peer.String(), Registers: t.register}
	if observation := s.routing.trunks[t.observationKey()]; observation != nil {
		row.Probe, row.Registration = observation.probe, observation.registration
		row.RegisteredUntil = observation.registeredUntil
	}
	return row
}

func (s *Server) ProbeTrunk(ctx context.Context, tenantID, name string) (TrunkDiagnostic, error) {
	return s.ProbeDomainTrunk(ctx, tenantID, "", name)
}

func (s *Server) ProbeDomainTrunk(ctx context.Context, tenantID, domainID, name string) (TrunkDiagnostic, error) {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return TrunkDiagnostic{}, context.Canceled
	}
	var selected *trunk
	for _, trunk := range s.routing.active.Load().trunks {
		if trunk.name == name && trunk.tenantID == tenantID && trunk.domainID == domainID {
			selected = trunk
			break
		}
	}
	if selected == nil {
		s.mu.Unlock()
		return TrunkDiagnostic{}, storage.ErrNotFound
	}
	key := selected.observationKey()
	observation := s.routing.trunks[key]
	if observation == nil || observation.probing || time.Since(observation.probeStarted) < 10*time.Second {
		s.mu.Unlock()
		return TrunkDiagnostic{}, ErrTrunkProbeBusy
	}
	started := time.Now()
	observation.probeStarted, observation.probing = started, true
	s.handlers.Add(1)
	s.mu.Unlock()
	defer s.handlers.Done()

	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	req := sip.NewRequest(sip.OPTIONS, selected.remoteURI(""))
	req.AppendHeader(sip.HeaderClone(&selected.dialogs.ContactHDR))
	req.SetDestination(selected.peer.String())
	res, err := selected.dialogs.Client.Do(probeCtx, req)
	check := &trunkCheck{At: time.Now(), DurationMS: time.Since(started).Milliseconds()}
	switch {
	case err != nil || res == nil:
		check.Problem = "no_response"
	case !selected.accepts(res.Source()):
		check.Problem = "unexpected_source"
	default:
		check.Status = res.StatusCode
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	observation.probing = false
	if ctx.Err() == nil {
		observation.probe = check
	}
	if s.routing.trunks[key] != observation {
		return TrunkDiagnostic{}, storage.ErrNotFound
	}
	return s.trunkDiagnostic(selected), nil
}
