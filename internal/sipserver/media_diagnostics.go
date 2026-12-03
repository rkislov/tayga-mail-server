package sipserver

import (
	"sync/atomic"

	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtcp"
)

type MediaDiagnostic struct {
	Side    string          `json:"side"`
	Packets uint64          `json:"rtp_packets"`
	RTCP    *RTCPDiagnostic `json:"rtcp,omitempty"`
}

type RTCPDiagnostic struct {
	LossPercent float64 `json:"loss_percent"`
	Jitter      uint32  `json:"jitter_rtp_units"`
}

type diagnosticMedia struct {
	legs [2]mediaObservation
}

type mediaObservation struct {
	packets atomic.Uint64
	report  atomic.Pointer[RTCPDiagnostic]
}

func traceMedia(tx sip.ServerTransaction, relay *mediaRelay) {
	if t, ok := tx.(*diagnosticTransaction); ok {
		t.owner.mu.Lock()
		defer t.owner.mu.Unlock()
		if t.call.media != nil {
			return
		}
		media := &diagnosticMedia{}
		for i := range relay.ends {
			for j := range relay.ends[i].streams {
				relay.ends[i].streams[j].diagnostics.Store(&media.legs[i])
			}
		}
		t.call.media = media
	}
}

func (m *diagnosticMedia) snapshot() []MediaDiagnostic {
	if m == nil {
		return nil
	}
	sides := [2]string{"caller", "destination"}
	metrics := make([]MediaDiagnostic, len(m.legs))
	for i := range m.legs {
		metrics[i] = MediaDiagnostic{Side: sides[i], Packets: m.legs[i].packets.Load(), RTCP: m.legs[i].report.Load()}
	}
	return metrics
}

func (m *mediaObservation) receive(packet []byte, isRTP bool) {
	if isRTP {
		m.packets.Add(1)
		return
	}
	packets, err := rtcp.Unmarshal(packet)
	if err != nil {
		return
	}
	for _, control := range packets {
		var reports []rtcp.ReceptionReport
		switch p := control.(type) {
		case *rtcp.ReceiverReport:
			reports = p.Reports
		case *rtcp.SenderReport:
			reports = p.Reports
		}
		if len(reports) > 0 {
			m.report.Store(&RTCPDiagnostic{LossPercent: float64(reports[0].FractionLost) * 100 / 256, Jitter: reports[0].Jitter})
			return
		}
	}
}
