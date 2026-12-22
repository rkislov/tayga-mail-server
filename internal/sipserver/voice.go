package sipserver

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/gotranspile/g722"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/tayga/tms/internal/storage"
	"github.com/zaf/g711"
)

type voiceSession struct {
	s             *Server
	in            *sipgo.DialogServerSession
	relay         *mediaRelay
	bridge        *bridge
	trace         sip.ServerTransaction
	ctx           context.Context
	cancel        context.CancelFunc
	digits        chan byte
	payload       uint8
	promptEncoder *g722.Encoder
	event         int
	ssrc          uint32
	seq           uint16
	timestamp     uint32
	dtmf          receivedDigit
	language      string
	callbackID    string
}

type receivedDigit struct {
	ssrc, timestamp uint32
	event           byte
	set             bool
}

func (s *Server) voiceRelay(req *sip.Request, provider *trunk, destination string) (*mediaRelay, error) {
	from, err := netip.ParseAddrPort(req.Source())
	if err != nil {
		return nil, err
	}
	dest, _ := netip.ParseAddrPort(destination)
	ports := &s.voicePorts
	adv := [2]netip.Addr{s.addr.Addr(), s.addr.Addr()}
	peers := [2]mediaPeer{{ip: from.Addr()}, {ip: dest.Addr()}}
	if provider != nil {
		ports = provider.ports
		adv[0], peers[0].networks = provider.mediaIP, provider.mediaNets
	}
	return ports.relay(adv, peers)
}

func (s *Server) voiceAnswer(req *sip.Request, tx sip.ServerTransaction, provider *trunk, existing *sipgo.DialogServerSession, relay *mediaRelay) (*voiceSession, error) {
	return s.voiceAnswerWithMedia(req, tx, provider, existing, relay, nil)
}

func (s *Server) voiceAnswerWithMedia(req *sip.Request, tx sip.ServerTransaction, provider *trunk, existing *sipgo.DialogServerSession, relay *mediaRelay, prepare func(*voiceSession)) (*voiceSession, error) {
	audio, err := readSIPAudio(req.Body())
	if err != nil {
		return nil, err
	}
	created := relay == nil
	if created {
		relay, err = s.voiceRelay(req, provider, "")
		if err != nil {
			return nil, err
		}
	}
	if created {
		relay.ends[0].setSecure(securePhone(req.Transport()))
	}
	if _, err = relay.rewrite(0, req.Body()); err != nil {
		if created {
			relay.close()
		}
		return nil, err
	}
	traceMedia(tx, relay)
	for i := range relay.ends[1].streams {
		relay.ends[1].streams[i].setRemote(netip.AddrPort{})
	}
	in := existing
	if in == nil {
		ua := s.phoneDialogs(req.Transport())
		if provider != nil {
			ua = &provider.dialogs
		}
		copyReq := req.Clone()
		for copyReq.RemoveHeader("Record-Route") {
		}
		copyReq.Contact().Address, _ = flowURI(copyReq.Contact().Address.User, req.Source(), req.Transport())
		in, err = ua.ReadInvite(dialogInvite(copyReq), tx)
		if err != nil {
			if created {
				relay.close()
			}
			return nil, err
		}
	}
	ctx, cancel := context.WithCancel(s.ctx)
	digits := make(chan byte, 8)
	bridge := &bridge{ended: make(chan bool, 1)}
	var seed [4]byte
	rand.Read(seed[:])
	v := &voiceSession{s: s, in: in, relay: relay, bridge: bridge, trace: tx, ctx: ctx, cancel: cancel, digits: digits, payload: audio.payload, event: telephoneEvent(req.Body()), ssrc: binary.LittleEndian.Uint32(seed[:])}
	s.mu.Lock()
	s.legs[in.ID] = callLeg{source: req.Source(), transport: req.Transport(), bridge: bridge, incoming: in, digits: digits}
	s.mu.Unlock()
	go func() {
		select {
		case <-bridge.ended:
			cancel()
		case <-ctx.Done():
		case <-in.Context().Done():
			cancel()
		}
	}()
	// The peer can send RTP as soon as it receives the media answer.
	v.listenForRTPDigits()
	if prepare != nil {
		prepare(v)
	}
	if err = in.RespondSDP(v.sdp(0, true)); err != nil {
		v.detach()
		if created {
			relay.close()
		}
		return nil, err
	}
	return v, nil
}

func (v *voiceSession) detach() {
	v.relay.ends[0].streams[0].tap.Store(nil)
	v.cancel()
	v.s.mu.Lock()
	delete(v.s.legs, v.in.ID)
	v.s.mu.Unlock()
	v.in.Close()
}

func (v *voiceSession) finish() {
	if v.s.ctx.Err() == nil && v.in.Context().Err() == nil {
		v.s.endLeg(v.in.Bye)
	}
	v.detach()
	if v.callbackID != "" {
		v.s.releaseCallback(v.callbackID)
	}
}

func telephoneEvent(body []byte) int {
	var sd sdp.SessionDescription
	if sd.Unmarshal(body) != nil {
		return -1
	}
	media, err := trunkAudio(&sd)
	if err != nil {
		return -1
	}
	for _, a := range media.Attributes {
		payload, codec, _ := strings.Cut(a.Value, " ")
		if a.Key == "rtpmap" && strings.HasPrefix(strings.ToLower(codec), "telephone-event/8000") {
			if n, err := strconv.Atoi(payload); err == nil && n >= 96 && n <= 127 {
				return n
			}
		}
	}
	return -1
}

func (v *voiceSession) sdp(side int, dtmf bool) []byte {
	event := -1
	if dtmf {
		event = v.event
	}
	return v.relay.voiceSDP(side, strconv.Itoa(int(v.payload)), event)
}

func (r *mediaRelay) voiceSDP(side int, format string, event int) []byte {
	end := &r.ends[side]
	port := end.streams[0].conn.LocalAddr().(*net.UDPAddr).Port
	attrs := ""
	if event >= 0 {
		format += " " + strconv.Itoa(event)
		attrs = fmt.Sprintf("a=rtpmap:%d telephone-event/8000\r\na=fmtp:%d 0-15\r\n", event, event)
	}
	protocol, security := end.securitySDP()
	if security != "" {
		attrs += "a=crypto:" + security + "\r\n"
	}
	return []byte(fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 %s\r\ns=Tayga\r\nc=IN IP4 %s\r\nt=0 0\r\nm=audio %d %s %s\r\na=sendrecv\r\n%s", end.advertise, end.advertise, port, protocol, format, attrs))
}

func (v *voiceSession) encodePrompt(data []byte) []byte {
	switch v.payload {
	case 9:
		if v.promptEncoder == nil {
			v.promptEncoder = g722.NewEncoder(g722.Rate64000, g722.FlagSampleRate8000)
		}
		samples := make([]int16, len(data)/2)
		for i := range samples {
			samples[i] = int16(binary.LittleEndian.Uint16(data[2*i:]))
		}
		b := make([]byte, len(samples))
		return b[:v.promptEncoder.Encode(b, samples)]
	case 8:
		return g711.EncodeAlaw(data)
	default:
		return g711.EncodeUlaw(data)
	}
}
func (v *voiceSession) play(ctx context.Context, pcm []byte) {
	media := &v.relay.ends[0].streams[0]
	timer := time.NewTicker(20 * time.Millisecond)
	defer timer.Stop()
	for offset := 0; offset < len(pcm); offset += 320 {
		if ctx.Err() != nil {
			return
		}
		data := pcm[offset:min(offset+320, len(pcm))]
		payload := v.encodePrompt(data)
		pkt := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: v.payload, SequenceNumber: v.seq, Timestamp: v.timestamp, SSRC: v.ssrc}, Payload: payload}
		v.seq++
		v.timestamp += uint32(len(payload))
		if wire, err := pkt.Marshal(); err == nil {
			media.send(wire, true)
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}

func tone(hz float64, milliseconds int) []byte {
	pcm := make([]byte, 16*milliseconds)
	for i := 0; i < len(pcm)/2; i++ {
		binary.LittleEndian.PutUint16(pcm[2*i:], uint16(int16(3500*math.Sin(float64(i)*2*math.Pi*hz/8000))))
	}
	return pcm
}

func (s *Server) findVoiceRoute(req *sip.Request, tx sip.ServerTransaction, tenantID, callerID, caller, number, did string, provider *trunk) bool {
	voice := s.routing.active.Load().voice[tenantID]
	if voice == nil {
		return false
	}
	menu, found := voice.menus[number]
	queue := voice.queues[number]
	if !found && queue == nil {
		return false
	}
	if found {
		traceRoute(tx, "ivr", number, "")
	} else {
		traceRoute(tx, "queue", number, "")
	}
	if callerID != "" {
		if !s.reserve(callerID, "") {
			respond(req, tx, 486, "Busy Here")
			return true
		}
		defer s.releaseUser(callerID)
	}
	record := storage.SIPCall{ID: storage.NewID(), TenantID: tenantID, CallerID: callerID, CallerExtension: caller, CalleeExtension: number, StartedAt: time.Now().Unix(), Status: 200}
	if provider != nil {
		record.Direction, record.Trunk, record.DID = "inbound", provider.name, did
	}
	v, err := s.voiceAnswer(req, tx, provider, nil, nil)
	if err != nil {
		respond(req, tx, 488, "Voice Service Unavailable")
		return true
	}
	defer v.relay.close()
	defer v.finish()
	defer s.trackDirectoryUsers(v.cancel, record.CallerID)()
	record.AnsweredAt = time.Now().Unix()
	v.language = voice.defaultLanguage
	if found {
		if provider != nil && (menu.LanguageSelection == nil || *menu.LanguageSelection) {
			v.chooseLanguage(voice.languageMenu)
		}
		target := v.chooseIVRDestination(menu, voice, tenantID, provider != nil)
		if target.number == "" {
			return true
		}
		traceRoute(tx, "ivr", target.number, "")
		queue = voice.queues[target.number]
		if target.direct || queue == nil {
			v.routeVoiceTarget(&record, voice, target.number)
			return true
		}
	}
	v.enterQueue(&record, voice, queue)
	return true
}

func (v *voiceSession) listenForRTPDigits() {
	stream := &v.relay.ends[0].streams[0]
	stream.tap.Store(&rtpObserver{receive: func(data []byte) {
		var pkt rtp.Packet
		if pkt.Unmarshal(data) != nil || int(pkt.PayloadType) != v.event || len(pkt.Payload) < 4 || pkt.Payload[1]&0x80 == 0 || int(pkt.Payload[0]) >= len(telephoneDigits) {
			return
		}
		event := receivedDigit{pkt.SSRC, pkt.Timestamp, pkt.Payload[0], true}
		if v.dtmf == event {
			return
		}
		v.dtmf = event
		select {
		case v.digits <- telephoneDigits[pkt.Payload[0]]:
		default:
		}
	}})
}

func (v *voiceSession) chooseLanguage(prompt []byte) {
	switch v.selectDigit(prompt, func(digit byte) bool { return digit == '1' || digit == '2' }) {
	case '1':
		v.language = "ru"
	case '2':
		v.language = "en"
	}
}

func (v *voiceSession) selectDigit(prompt []byte, accepts func(byte) bool) byte {
	if v.ctx.Err() != nil {
		return 0
	}
	deadline, stop := v.startIVRPrompt(prompt)
	defer stop()
	for {
		select {
		case <-v.ctx.Done():
			return 0
		case <-deadline:
			return 0
		case digit := <-v.digits:
			if accepts(digit) {
				return digit
			}
		}
	}
}

func (v *voiceSession) enterQueue(record *storage.SIPCall, voice *tenantVoice, queue *VoiceQueue) {
	entered := time.Now()
	visit := &queueVisit{
		queue: queue, entered: entered, agents: make(map[string]storage.SIPQueueCallAgent),
		call: storage.SIPQueueCall{
			ID: record.ID, TenantID: record.TenantID, Extension: queue.Extension, QueuedAtMS: entered.UnixMilli(),
		},
	}
	answered, callback := v.waitForQueueAgent(record, voice, visit)
	if callback {
		return
	}
	if !answered {
		v.s.saveQueueVisit(visit)
	}
	if !answered && v.ctx.Err() == nil {
		v.play(v.ctx, voice.announcement(v.language, promptQueueTimeout))
		if queue.TimeoutTo != "" && v.ctx.Err() == nil {
			v.routeVoiceTarget(record, voice, queue.TimeoutTo)
		}
	}
}

func (v *voiceSession) waitForQueueAgent(record *storage.SIPCall, voice *tenantVoice, visit *queueVisit) (answered, callback bool) {
	queue := visit.queue
	key := queueKey{record.TenantID, queue.Extension}
	callID := record.ID
	v.s.queueMu.Lock()
	v.s.queueWaiting[key] = append(v.s.queueWaiting[key], callID)
	v.s.queueMu.Unlock()
	leave := func() {
		v.s.queueMu.Lock()
		v.s.removeWaitingCall(key, callID)
		v.s.queueMu.Unlock()
	}
	defer func() {
		if !callback {
			leave()
		}
	}()
	ctx, stop := context.WithTimeoutCause(v.ctx, time.Duration(queue.WaitSeconds)*time.Second, errQueueWaitTimeout)
	defer stop()
	music := v.s.holdMusicForQueue(ctx, record.TenantID, record.CallerID, queue, v.s.routing.active.Load())
	pack := voice.notificationConfig.effective()
	countdown, _ := ctx.Deadline()
	var choice *callbackChoice
	if acceptsCallback(queue, record) {
		choice = &callbackChoice{}
	}
	initialChoice := choice
	stopLeaving := context.AfterFunc(ctx, func() {
		if initialChoice == nil || !initialChoice.requestedCallback() {
			leave()
		}
	})
	defer stopLeaving()

	for ctx.Err() == nil {
		offerCtx, cancel := context.WithCancelCause(ctx)
		watcher := make(chan struct{})
		prompt := voice.announcement(v.language, promptQueueWait)
		if choice != nil {
			prompt = queue.callbackPCM[v.language]
			go func(options *callbackChoice) {
				defer close(watcher)
				options.watchDigit(offerCtx, queue.Callback.Digit[0], v.digits, cancel)
			}(choice)
		} else {
			close(watcher)
		}
		announce := func(playback context.Context) {
			v.play(playback, prompt)
			if remaining := time.Until(countdown); music.announceWait && remaining > 0 && playback.Err() == nil {
				notice, err := waitTimeAnnouncement(v.language, pack.Voice, remaining)
				if err != nil {
					v.s.log.Warn("cannot prepare SIP wait time announcement", "error", err)
					return
				}
				duration := time.Duration(len(notice)/2) * time.Second / 8000
				if duration < time.Until(countdown) {
					v.play(playback, notice)
				}
			}
		}
		stopHold := v.queueHold(offerCtx, music.pcm, announce)
		answered := v.offerWaitingCall(offerCtx, key, record, voice, visit, func() bool {
			if choice != nil && !choice.connect() {
				return false
			}
			stopHold()
			return true
		})
		cancel(nil)
		<-watcher
		stopHold()
		if answered {
			return true, false
		}
		if choice == nil || !choice.requestedCallback() {
			return false, false
		}
		if err := v.s.enqueueCallback(record, visit); err == nil {
			v.callbackID = record.ID
			v.play(v.ctx, voice.announcement(v.language, promptCallbackSuccess))
			return false, true
		}
		// Keep the original place and remaining wait if the request could not be saved.
		choice = nil
		v.play(ctx, voice.announcement(v.language, promptCallbackFailure))
	}
	return false, false
}

func (v *voiceSession) queueHold(ctx context.Context, music []byte, announce func(context.Context)) func() {
	working, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if len(music) == 0 {
			return
		}
		position := 0
		var nextAnnouncement time.Time
		for working.Err() == nil {
			end := len(music)
			if announce != nil {
				if !time.Now().Before(nextAnnouncement) {
					announce(working)
					nextAnnouncement = time.Now().Add(15 * time.Second)
				}
				frames := max(1, int(time.Until(nextAnnouncement)/(20*time.Millisecond)))
				end = min(end, position+frames*320)
			}
			v.play(working, music[position:end])
			position = end % len(music)
		}
	}()
	return func() { cancel(); <-done }
}

func (v *voiceSession) offerWaitingCall(ctx context.Context, key queueKey, record *storage.SIPCall, voice *tenantVoice, visit *queueVisit, connect func() bool) bool {
	for ctx.Err() == nil {
		v.s.queueMu.Lock()
		waiting := v.s.queueWaiting[key]
		first := len(waiting) > 0 && waiting[0] == record.ID
		v.s.queueMu.Unlock()
		if first {
			for _, agent := range v.s.queueOrder(record.TenantID, visit.queue) {
				if v.dialAgent(ctx, record, voice, visit, agent, connect) {
					return true
				}
				if ctx.Err() != nil {
					break
				}
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(300 * time.Millisecond):
		}
	}
	return false
}

func (v *voiceSession) routeVoiceTarget(record *storage.SIPCall, voice *tenantVoice, extension string) {
	ctx, cancel := context.WithTimeout(v.ctx, 3*time.Second)
	callee, err := v.s.findExtension(ctx, record.TenantID, extension)
	if err == nil {
		callee, err = v.s.followForwarding(ctx, callee)
	}
	cancel()
	if err != nil {
		if errors.Is(err, storage.ErrSIPForwardLoop) {
			traceProblem(v.trace, "forward_loop")
		}
		return
	}
	if callee.Number != extension {
		traceRoute(v.trace, "call_forward", callee.Number, "")
	}
	visited := make(map[string]bool)
	for v.ctx.Err() == nil {
		visited[callee.UserID] = true
		if callee.DoNotDisturb {
			traceProblem(v.trace, "do_not_disturb")
		}
		connected, condition := v.dialVoicePeer(v.ctx, record, voice, nil, callee, func() bool { return true })
		if connected || v.ctx.Err() != nil {
			return
		}
		next := v.s.conditionalDestination(v.ctx, v.trace, callee, condition, visited)
		if next != nil {
			callee = next
			continue
		}
		if voice.voicemail {
			record.CalleeID = callee.UserID
			record.CalleeExtension = callee.Number
			v.captureVoicemail(record, voice)
			v.s.saveVoiceCall(record)
		}
		return
	}
}

func (s *Server) releaseUser(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy[id] <= 1 {
		delete(s.busy, id)
	} else {
		s.busy[id]--
	}
}

func (v *voiceSession) dialAgent(ctx context.Context, record *storage.SIPCall, voice *tenantVoice, visit *queueVisit, extension string, connect func() bool) bool {
	callee, err := v.s.findExtension(ctx, record.TenantID, extension)
	if err != nil {
		return false
	}
	connected, _ := v.dialVoicePeer(ctx, record, voice, visit, callee, connect)
	return connected
}

func (v *voiceSession) dialVoicePeer(ctx context.Context, record *storage.SIPCall, voice *tenantVoice, visit *queueVisit, callee *storage.SIPExtension, connect func() bool) (bool, storage.SIPForwardCondition) {
	peer := v.s.phonePeer(callee)
	if peer.dnd {
		return false, storage.SIPForwardBusy
	}
	reserved, waiting := v.s.reserveIncoming(record.CallerID, callee, visit == nil)
	if !reserved {
		return false, storage.SIPForwardBusy
	}
	releasePeer := sync.OnceFunc(func() { v.s.releaseUser(callee.UserID) })
	defer releasePeer()
	peer.waiting = waiting
	if peer.source == "" {
		return false, storage.SIPForwardNoAnswer
	}
	destination, err := netip.ParseAddrPort(peer.source)
	if err != nil {
		return false, 0
	}
	var queue *VoiceQueue
	var key queueOfferKey
	var offer *queueOffer
	if visit != nil {
		queue = visit.queue
		key = queueOfferKey{queueKey{record.TenantID, queue.Extension}, callee.UserID}
		offer = v.s.beginQueueOffer(ctx, key, callee)
		if offer == nil {
			return false, 0
		}
		defer v.s.finishQueueOffer(key, offer)
		ctx = offer.ctx
	}
	v.relay.ends[1].peer = mediaPeer{ip: destination.Addr()}
	v.relay.ends[1].setSecure(securePhone(peer.transport))
	request := sip.NewRequest(sip.INVITE, peer.uri)
	from := &sip.FromHeader{Address: v.s.localIdentity(record.CallerExtension), Params: sip.NewParams()}
	from.DisplayName = v.s.phoneName(record.TenantID, callee.UserID, record.CallerID, record.CallerExtension)
	from.Params.Add("tag", storage.NewID())
	request.AppendHeader(from)
	request.AppendHeader(&sip.ToHeader{Address: peer.identity})
	request.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	peer.addWebHeaders(request)
	request.SetBody(v.sdp(1, false))
	request.SetDestination(peer.source)
	request.SetTransport(dialogTransport(peer.transport))
	ringTimeout := 12 * time.Second
	if visit == nil && callee.ForwardNoAnswerUserID != "" {
		ringTimeout = conditionalRingTimeout
	}
	setup, cancel := context.WithTimeoutCause(ctx, ringTimeout, errQueueOfferTimeout)
	defer cancel()
	if setup.Err() != nil {
		return false, 0
	}
	out, err := v.s.phoneDialogs(peer.transport).WriteInvite(setup, request)
	if err != nil {
		return false, 0
	}
	defer out.Close()
	tracePeerCallID(v.trace, out.InviteRequest.CallID())
	ringing := false
	var pickup *ringingPickup
	answerErr := out.WaitAnswer(setup, sipgo.AnswerOptions{OnResponse: func(res *sip.Response) error {
		if res.Source() != peer.source {
			return fmt.Errorf("unexpected SIP source")
		}
		if !res.IsProvisional() {
			v.s.endRingingPickup(pickup)
		}
		if res.StatusCode == sip.StatusRinging && pickup == nil && visit == nil {
			pickup = &ringingPickup{tenantID: record.TenantID, callerID: record.CallerID, calleeID: callee.UserID,
				formats: []string{strconv.Itoa(int(v.payload))}, ctx: setup, cancel: cancel, relay: v.relay}
			v.s.markRingingPickup(pickup)
		}
		tracePeerResponse(v.trace, res.StatusCode)
		if res.StatusCode == sip.StatusRinging || res.StatusCode == sip.StatusSessionInProgress {
			ringing = true
		}
		return nil
	}})
	picker := v.s.endRingingPickup(pickup)
	if picker != nil || answerErr != nil {
		v.s.closeCanceledPeer(out, peer)
	}
	if picker != nil {
		releasePeer()
		record.CalleeExtension = callee.Number
		if v.s.connectPickup(v.ctx, v.trace, nil, record, voice, picker) {
			v.s.saveVoiceCall(record)
			return true, 0
		}
		return false, storage.SIPForwardNoAnswer
	}
	if visit != nil && missedQueueOffer(ctx, setup, ringing, answerErr) {
		visit.agents[callee.UserID] = storage.SIPQueueCallAgent{Extension: callee.Number}
	}
	if answerErr != nil {
		if errors.Is(setup.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			return false, storage.SIPForwardNoAnswer
		}
		return false, failedSIPOffer(answerErr).condition
	}
	res := peerAnswer(out.InviteResponse, peer)
	out.InviteResponse = res
	if out.Ack(v.s.ctx) != nil {
		return false, 0
	}
	if offer != nil && !v.s.finishQueueOffer(key, offer) {
		v.s.endLeg(out.Bye)
		return false, 0
	}
	if _, err := v.relay.rewrite(1, res.Body()); err != nil || !connect() {
		v.s.endLeg(out.Bye)
		return false, 0
	}
	record.CalleeID, record.CalleeExtension = callee.UserID, callee.Number
	defer v.s.saveVoiceCall(record)
	v.s.mu.Lock()
	v.s.legs[out.ID] = callLeg{source: peer.source, transport: legTransport(peer.transport), bridge: v.bridge, outgoing: out}
	v.s.mu.Unlock()
	defer func() { v.s.mu.Lock(); delete(v.s.legs, out.ID); v.s.mu.Unlock() }()
	answeredAt := time.Now()
	defer v.s.trackDirectoryUsers(v.cancel, record.CalleeID)()
	finishConversation := v.s.startConversation(record, queue)
	if voice.recording {
		defer v.s.recordConversation(record, v.relay)()
	}
	select {
	case <-v.ctx.Done():
	case <-out.Context().Done():
	}
	if visit != nil {
		visit.call.Answered = true
		visit.call.WaitMS = answeredAt.Sub(visit.entered).Milliseconds()
		visit.call.TalkMS = time.Since(answeredAt).Milliseconds()
		visit.agents[callee.UserID] = storage.SIPQueueCallAgent{Extension: callee.Number, Answered: true}
		if queue.WrapSeconds > 0 {
			visit.call.WrapUp = &storage.SIPQueueWrapUp{
				UserID: callee.UserID, Caller: record.CallerExtension,
				UntilMS: time.Now().Add(time.Duration(queue.WrapSeconds) * time.Second).UnixMilli(),
			}
		}
		finishConversation()
		v.s.saveQueueVisit(visit)
	} else {
		finishConversation()
	}
	if out.Context().Err() == nil {
		v.s.endLeg(out.Bye)
	}
	return true, 0
}

func (s *Server) saveQueueVisit(visit *queueVisit) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.store.SaveSIPQueueCall(ctx, visit.call, visit.agents); err != nil {
		s.log.Warn("cannot record SIP queue statistics", "error", err)
	}
}

func (s *Server) saveVoiceCall(record *storage.SIPCall) {
	if record.ID == "" {
		record.ID = storage.NewID()
	}
	record.EndedAt = time.Now().Unix()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.store.SaveSIPCall(ctx, *record); err != nil {
		s.log.Warn("cannot record voice route call", "error", err)
	}
}

func (v *voiceSession) captureVoicemail(record *storage.SIPCall, voice *tenantVoice) {
	if voice != nil {
		v.play(v.ctx, voice.announcement(v.language, promptVoicemail))
	}
	capture := &audioCapture{limit: voicemailSeconds * 16000}
	stream := &v.relay.ends[0].streams[0]
	// Arm the recorder before playing the cue so the start of the caller's message cannot be lost.
	stream.tap.Store(&rtpObserver{receive: capture.appendRTP})
	v.play(v.ctx, tone(950, 300))
	timer := time.NewTimer(voicemailSeconds * time.Second)
	defer timer.Stop()
	select {
	case <-v.ctx.Done():
	case <-timer.C:
	}
	stream.tap.Store(nil)
	v.s.persistAudio(storage.SIPMedia{ID: storage.NewID(), TenantID: record.TenantID, UserID: record.CalleeID, Kind: "voicemail", Caller: record.CallerExtension, Recipient: record.CalleeExtension, CreatedAt: time.Now().Unix()}, capture.snapshot(), 1)
}

func (s *Server) voicemail(req *sip.Request, tx sip.ServerTransaction, record *storage.SIPCall, provider *trunk, in *sipgo.DialogServerSession, relay *mediaRelay) bool {
	v, err := s.voiceAnswer(req, tx, provider, in, relay)
	if err != nil {
		return false
	}
	if relay == nil {
		defer v.relay.close()
	}
	defer v.finish()
	defer s.trackDirectoryUsers(v.cancel, record.CallerID)()
	record.Status, record.AnsweredAt = 200, time.Now().Unix()
	voice := s.routing.active.Load().voice[record.TenantID]
	v.captureVoicemail(record, voice)
	return true
}
