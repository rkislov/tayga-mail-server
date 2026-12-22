package sipserver

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
)

type sipResolver interface {
	LookupSRV(context.Context, string, string, string) (string, []*net.SRV, error)
	LookupNetIP(context.Context, string, string) ([]netip.Addr, error)
}

// Inbound peers and REGISTER stay pinned. Only the outbound INVITE follows
// SRV. Trust is configured independently of DNS, including for Digest.
func (t *trunk) outbound(ctx context.Context, resolver sipResolver) []*trunk {
	if t.srvDomain == "" {
		return []*trunk{t}
	}
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	_, rr, err := resolver.LookupSRV(ctx, "sip", "udp", t.srvDomain+".")
	if err != nil {
		return nil
	}
	// net.Resolver already randomizes equal priorities by weight. Keep that
	// order while sorting any custom resolver's priorities.
	slices.SortStableFunc(rr, func(a, b *net.SRV) int { return int(a.Priority) - int(b.Priority) })
	var out []*trunk
	seen := map[netip.AddrPort]bool{}
	for _, r := range rr[:min(len(rr), 16)] {
		if ctx.Err() != nil {
			break
		}
		if r.Port == 0 || r.Target == "." || r.Target == "" {
			continue
		}
		ips, e := resolver.LookupNetIP(ctx, "ip4", strings.TrimSuffix(r.Target, ".")+".")
		if e != nil {
			continue
		}
		for _, ip := range ips {
			ip = ip.Unmap()
			if !t.srvAllowed[ip] {
				continue
			}
			addr := netip.AddrPortFrom(ip, r.Port)
			if addr == t.advertise || addr == t.local || seen[addr] {
				continue
			}
			seen[addr] = true
			route := *t
			route.peer = addr
			if t.srvAutoMedia {
				route.mediaNets = []netip.Prefix{netip.PrefixFrom(ip, 32)}
			}
			out = append(out, &route)
			if len(out) == 4 {
				return out
			}
		}
	}
	return out
}

// Only the explicit list on this trunk is followed. Backup lists are not
// recursive, and must never cross the validated tenant/domain boundary.
func (t *trunk) destinations(ctx context.Context, number string) []callPeer {
	var peers []callPeer
	for _, candidate := range append([]*trunk{t}, t.backups...) {
		for _, resolved := range candidate.outbound(ctx, candidate.resolver) {
			uri := resolved.remoteURI(number)
			peers = append(peers, callPeer{uri: uri, identity: uri, source: resolved.peer.String(), carrier: true, transport: resolved.transport, trunk: resolved})
		}
	}
	return peers
}

var errNoTrunkResponse = errors.New("SIP trunk did not respond")

// A silent UDP peer ordinarily holds the INVITE transaction until Timer B.
// Only shorten this wait when another route exists and nothing has arrived.
// After a provisional response normal SIP cancellation rules apply.
func waitOutbound(ctx context.Context, out *sipgo.DialogClientSession, opts sipgo.AnswerOptions, hasBackup bool) error {
	if !hasBackup {
		return out.WaitAnswer(ctx, opts)
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(3*time.Second, func() { cancel(sipgo.WaitAnswerForceCancelErr) })
	defer timer.Stop()
	observe := opts.OnResponse
	opts.OnResponse = func(res *sip.Response) error {
		timer.Stop()
		return observe(res)
	}
	err := out.WaitAnswer(ctx, opts)
	if err != nil && out.InviteResponse == nil && context.Cause(ctx) == sipgo.WaitAnswerForceCancelErr {
		return errNoTrunkResponse
	}
	return err
}

func trunkUnavailable(err error) bool {
	var rejection *sipgo.ErrDialogResponse
	if errors.As(err, &rejection) {
		switch rejection.Res.StatusCode {
		case 408, 500, 502, 503, 504:
			return true
		}
		return false
	}
	return errors.Is(err, errNoTrunkResponse) || errors.Is(err, sip.ErrTransactionTimeout) || errors.Is(err, sip.ErrTransactionTransport)
}
