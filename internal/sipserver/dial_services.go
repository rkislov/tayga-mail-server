package sipserver

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"
	"github.com/tayga/tms/internal/storage"
)

const myVoicemailCode = "*97"

type DialServiceCode struct {
	Action string `json:"action"`
	Code   string `json:"code"`
	ru, en string
}

var builtinDialServices = []DialServiceCode{
	{Action: "call_pickup", Code: pickupCode, ru: "Перехват вызова в группе", en: "Group call pickup"},
	{Action: "echo_test", Code: "*43", ru: "Эхо-тест", en: "Echo test"},
	{Action: "forward_no_answer_enable", Code: "*52", ru: "Включить переадресацию по неответу", en: "Enable forwarding on no answer"},
	{Action: "forward_no_answer_disable", Code: "*53", ru: "Отключить переадресацию по неответу", en: "Disable forwarding on no answer"},
	{Action: "my_extension", Code: "*65", ru: "Мой добавочный", en: "My extension"},
	{Action: "call_waiting_enable", Code: "*70", ru: "Включить ожидание второго вызова", en: "Enable call waiting"},
	{Action: "call_waiting_disable", Code: "*71", ru: "Выключить ожидание второго вызова", en: "Disable call waiting"},
	{Action: "forward_enable", Code: "*72", ru: "Включить переадресацию", en: "Enable call forwarding"},
	{Action: "forward_disable", Code: "*73", ru: "Отключить переадресацию", en: "Disable call forwarding"},
	{Action: "dnd_enable", Code: "*78", ru: "Включить «Не беспокоить»", en: "Enable Do Not Disturb"},
	{Action: "dnd_disable", Code: "*79", ru: "Отключить «Не беспокоить»", en: "Disable Do Not Disturb"},
	{Action: "forward_busy_enable", Code: "*90", ru: "Включить переадресацию по занятости", en: "Enable forwarding when busy"},
	{Action: "forward_busy_disable", Code: "*91", ru: "Отключить переадресацию по занятости", en: "Disable forwarding when busy"},
	{Action: "my_voicemail", Code: myVoicemailCode, ru: "Моя голосовая почта", en: "My voicemail"},
}

func (code DialServiceCode) label(language string) string {
	if language == "en" {
		return code.en
	}
	return code.ru
}

func (s *Server) provisionServiceContacts(tenantID string) []storage.SIPDirectoryEntry {
	language := "ru"
	if voice := s.routing.active.Load().voice[tenantID]; voice != nil {
		language = voice.defaultLanguage
	}
	var contacts []storage.SIPDirectoryEntry
	for _, service := range s.UserServiceCodes(tenantID).Services {
		contacts = append(contacts, storage.SIPDirectoryEntry{Name: service.label(language), Extension: service.Code})
	}
	return contacts
}

func (s *Server) serveDialService(req *sip.Request, tx sip.ServerTransaction, voice *tenantVoice, caller *storage.SIPExtension) bool {
	index := slices.IndexFunc(builtinDialServices, func(service DialServiceCode) bool { return service.Code == req.Recipient.User })
	if index < 0 || !s.addr.Addr().Is4() {
		return false
	}
	service := builtinDialServices[index]
	traceRoute(tx, service.Action, service.Code, "")
	if service.Code == pickupCode {
		s.servePickup(req, tx, caller)
		return true
	}
	if !s.reserve(caller.UserID, "") {
		respond(req, tx, 486, "Busy Here")
		return true
	}
	defer s.releaseUser(caller.UserID)
	var prepare func(*voiceSession)
	if service.Action == "echo_test" {
		prepare = (*voiceSession).startEchoTest
	}
	v, err := s.voiceAnswerWithMedia(req, tx, nil, nil, nil, prepare)
	if err != nil {
		respond(req, tx, 488, "G.711 Voice Service Unavailable")
		return true
	}
	defer v.relay.close()
	defer v.finish()
	defer s.trackDirectoryUsers(v.cancel, caller.UserID)()

	var profile *voiceNotifications
	if voice != nil {
		profile = voice.notificationConfig
	}
	pack := profile.effective()
	switch service.Action {
	case "echo_test":
		v.waitForEchoTest()
	case "my_extension":
		words := []string{"my_extension_intro"}
		for i := range len(caller.Number) {
			words = append(words, caller.Number[i:i+1])
		}
		v.play(v.ctx, v.serviceSpeech(pack, words...))
	case "call_waiting_enable", "call_waiting_disable":
		ctx, cancel := context.WithTimeout(v.ctx, 3*time.Second)
		err := v.s.store.SetSIPCallWaiting(ctx, caller, service.Action == "call_waiting_enable")
		cancel()
		if err != nil {
			traceProblem(tx, "call_preference_write_failed")
			v.s.log.Warn("cannot update SIP call waiting", "error", err)
			v.play(v.ctx, v.serviceSpeech(pack, "call_preference_failed"))
		} else {
			v.play(v.ctx, tone(950, 250))
		}
	case "my_voicemail":
		v.playMailbox(caller, pack)
	case "forward_enable", "forward_disable", "dnd_enable", "dnd_disable",
		"forward_busy_enable", "forward_busy_disable", "forward_no_answer_enable", "forward_no_answer_disable":
		v.changeCallPreference(caller, pack, service.Action)
	}
	return true
}

func (v *voiceSession) startEchoTest() {
	stream := &v.relay.ends[0].streams[0]
	stream.tap.Store(&rtpObserver{receive: func(wire []byte) {
		var incoming rtp.Packet
		if incoming.Unmarshal(wire) != nil || incoming.PayloadType != v.payload || len(incoming.Payload) == 0 || len(incoming.Payload) > 1024 {
			return
		}
		reply := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: v.payload, Marker: incoming.Marker,
			SequenceNumber: incoming.SequenceNumber, Timestamp: incoming.Timestamp, SSRC: v.ssrc}, Payload: incoming.Payload}
		if data, err := reply.Marshal(); err == nil {
			stream.send(data, true)
		}
	}})
}

func (v *voiceSession) waitForEchoTest() {
	defer v.relay.ends[0].streams[0].tap.Store(nil)
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	select {
	case <-v.ctx.Done():
	case <-timer.C:
	}
}

func (v *voiceSession) serviceSpeech(pack voiceNotifications, words ...string) []byte {
	pcm, err := clockAnnouncement(pack.Language, pack.Voice, words)
	if err != nil {
		v.s.log.Error("cannot prepare SIP service announcement", "error", err)
	}
	return pcm
}

func (v *voiceSession) playMailbox(caller *storage.SIPExtension, pack voiceNotifications) {
	ctx, cancel := context.WithTimeout(v.ctx, 3*time.Second)
	items, err := v.s.store.ListSIPMedia(ctx, caller.TenantID, caller.UserID, "voicemail")
	cancel()
	if err != nil {
		v.s.log.Warn("cannot list SIP mailbox messages", "error", err)
		v.play(v.ctx, v.serviceSpeech(pack, "mail_unavailable"))
		return
	}
	if len(items) == 0 {
		v.play(v.ctx, v.serviceSpeech(pack, "mail_empty"))
		return
	}

	// Bound a retrieval session even when the caller keeps replaying a message.
	timer := time.AfterFunc(5*time.Minute, v.cancel)
	defer timer.Stop()
	intro := v.serviceSpeech(pack, "mail_message")
	options := v.serviceSpeech(pack, "mail_controls")
	for i := 0; i < len(items) && v.ctx.Err() == nil; {
		message := v.mailboxMessage(caller, items[i].ID)
		if message == nil {
			i++
			continue
		}
		prompt := slices.Concat(intro, message, options)
		switch v.selectDigit(prompt, func(digit byte) bool { return digit == '0' || digit == '1' || digit == '2' }) {
		case '1':
			i++
		case '2':
			// Replay the current message.
		default:
			return
		}
	}
	v.play(v.ctx, v.serviceSpeech(pack, "mail_end"))
}

func (v *voiceSession) mailboxMessage(caller *storage.SIPExtension, id string) []byte {
	ctx, cancel := context.WithTimeout(v.ctx, 3*time.Second)
	defer cancel()
	wav, err := v.s.store.ReadSIPMedia(ctx, caller.TenantID, caller.UserID, "voicemail", id)
	if errors.Is(err, storage.ErrNotFound) {
		return nil
	}
	if err == nil {
		const maxAudio = voicemailSeconds * 16000
		var pcm []byte
		pcm, err = readMonoPCM(wav, maxAudio+44, maxAudio)
		if err == nil {
			return pcm
		}
	}
	v.s.log.Warn("cannot read SIP voicemail message", "id", id, "error", err)
	return nil
}
