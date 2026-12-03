package sipserver

import (
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

func TestSIPPickupRequiresSharedGroupAndClaimsOnce(t *testing.T) {
	store := newVoiceTestStore(t)
	server, tenant, domain := callbackTestServer(t, store)
	caller, _ := callbackTestPhone(t, server, store, tenant, domain, "101")
	destination, owner := callbackTestPhone(t, server, store, tenant, domain, "102")
	first, firstUser := callbackTestPhone(t, server, store, tenant, domain, "103")
	second, secondUser := callbackTestPhone(t, server, store, tenant, domain, "104")
	outsider, outsiderUser := callbackTestPhone(t, server, store, tenant, domain, "105")
	_, otherUser := callbackTestPhone(t, server, store, tenant, domain, "106")
	groups := []PickupGroup{
		{Name: "Office", Members: []string{owner.ID, firstUser.ID, secondUser.ID}},
		{Name: "Warehouse", Members: []string{outsiderUser.ID, otherUser.ID}},
	}
	if _, err := server.PutPickupGroups(t.Context(), tenant.ID, 0, groups); err != nil {
		t.Fatal(err)
	}
	dial := func(p *phone, number string) *sip.Request {
		t.Helper()
		return p.authorize(p.start(sip.INVITE, "sip:"+number+"@"+server.addr.String(), "", []byte(p.sound())), "SHA-256")
	}
	refuse := func(p *phone, status int) {
		t.Helper()
		req := dial(p, pickupCode)
		p.send(p.dialogRequest(sip.ACK, req, p.response(status), false))
	}

	refuse(caller, 403)
	refuse(first, 480)

	invite := dial(caller, "102")
	ringing := destination.request(sip.INVITE)
	destination.send(reply(ringing, 180, "Ringing", "", ""))
	caller.response(180)
	refuse(outsider, 480)

	attempts := []*sip.Request{dial(first, pickupCode), dial(second, pickupCode)}
	cancel := destination.request(sip.CANCEL)
	destination.send(sip.NewResponseFromRequest(cancel, 200, "OK", nil))
	destination.send(reply(ringing, 487, "Request Terminated", "", ""))
	destination.request(sip.ACK)

	answer := caller.response(200)
	caller.send(caller.dialogRequest(sip.ACK, invite, answer, true))
	var picked *phone
	var pickedUser *storage.User
	var pickedAnswer *sip.Response
	for i, phone := range []*phone{first, second} {
		result := pickupFinalResponse(t, phone)
		phone.send(phone.dialogRequest(sip.ACK, attempts[i], result, result.IsSuccess()))
		switch result.StatusCode {
		case 200:
			if picked != nil {
				t.Fatal("two participants took the same call")
			}
			picked, pickedAnswer = phone, result
			pickedUser = []*storage.User{firstUser, secondUser}[i]
		case 480:
		default:
			t.Fatalf("unexpected pickup result %s", result.StartLine())
		}
	}
	if picked == nil {
		t.Fatal("no group member took the call")
	}
	waitSIPIdle(t, server, owner.ID)
	sendVoiceRTP(t, picked.rtp, advertisedAudio(t, pickedAnswer.Body()))
	readForwardedRTP(t, caller.rtp)
	sendVoiceRTP(t, caller.rtp, advertisedAudio(t, answer.Body()))
	readForwardedRTP(t, picked.rtp)

	caller.send(caller.dialogRequest(sip.BYE, invite, answer, true))
	caller.response(200)
	picked.send(reply(picked.request(sip.BYE), 200, "OK", "", ""))
	waitSIPIdle(t, server, pickedUser.ID)
}

func pickupFinalResponse(t *testing.T, p *phone) *sip.Response {
	t.Helper()
	for {
		result, ok := p.receive().(*sip.Response)
		if !ok {
			t.Fatal("expected a SIP response")
		}
		if !result.IsProvisional() {
			return result
		}
	}
}

func TestSIPPickupFromTrunkAndIVR(t *testing.T) {
	store := newVoiceTestStore(t)
	server, tenant, domain := callbackTestServer(t, store)
	callee, calleeUser := callbackTestPhone(t, server, store, tenant, domain, "101")
	picker, pickerUser := callbackTestPhone(t, server, store, tenant, domain, "102")
	carrier := newPhone(t, server, "+74954561234", "", "")
	direct, menu := "+74951239091", "+74951239092"
	disabled := false
	plan, err := server.PutRouting(t.Context(), tenant.ID, RoutingPlan{
		Trunks: []RoutingTrunk{{SIPTrunkConfig: config.SIPTrunkConfig{
			Name: "test-operator", Peer: carrier.conn.LocalAddr().String(), MediaPorts: [2]uint16{19800, 19839},
			CallerID: direct, Inbound: map[string]string{direct: "101", menu: "700"},
		}}},
		Voice: VoiceConfig{Menus: []VoiceMenu{{Extension: "700", Options: map[string]string{"1": "101"},
			LanguageSelection: &disabled, DirectDial: &disabled, Prompt: wavePCM(tone(430, 200), 1)}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	groups := []PickupGroup{{Name: "Support", Members: []string{calleeUser.ID, pickerUser.ID}}}
	if _, err := server.PutPickupGroups(t.Context(), tenant.ID, plan.Revision, groups); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct {
		name, did string
		ivr       bool
	}{{"direct", direct, false}, {"IVR", menu, true}} {
		t.Run(entry.name, func(t *testing.T) {
			req := carrier.start(sip.INVITE, "sip:"+entry.did+"@"+server.addr.String(), "", []byte(carrier.sound()))
			carrier.send(req)
			var answer *sip.Response
			if entry.ivr {
				answer = carrier.response(200)
				carrier.send(carrier.dialogRequest(sip.ACK, req, answer, true))
				readIVRAudio(t, carrier, 430, 2*time.Second)
				callbackDTMF(t, carrier, req, answer, "1")
			}
			ringing := callee.request(sip.INVITE)
			callee.send(reply(ringing, 180, "Ringing", "", ""))
			if entry.ivr {
				line, err := store.GetSIPExtension(t.Context(), pickerUser.ID)
				if err != nil {
					t.Fatal(err)
				}
				for deadline := time.Now().Add(time.Second); ; {
					if offer, _, _ := server.findRingingPickup(line, []string{"0"}); offer != nil {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("IVR offer never became eligible for pickup")
					}
					time.Sleep(10 * time.Millisecond)
				}
			} else {
				carrier.response(180)
			}
			pick := picker.authorize(picker.start(sip.INVITE, "sip:"+pickupCode+"@"+server.addr.String(), "", []byte(picker.sound())), "SHA-256")
			cancel := callee.request(sip.CANCEL)
			callee.send(sip.NewResponseFromRequest(cancel, 200, "OK", nil))
			callee.send(reply(ringing, 487, "Request Terminated", "", ""))
			callee.request(sip.ACK)
			if !entry.ivr {
				answer = carrier.response(200)
				carrier.send(carrier.dialogRequest(sip.ACK, req, answer, true))
			}
			picked := picker.response(200)
			picker.send(picker.dialogRequest(sip.ACK, pick, picked, true))
			sendVoiceRTP(t, picker.rtp, advertisedAudio(t, picked.Body()))
			readForwardedRTP(t, carrier.rtp)
			sendVoiceRTP(t, carrier.rtp, advertisedAudio(t, answer.Body()))
			readForwardedRTP(t, picker.rtp)
			bye := carrier.dialogRequest(sip.BYE, req, answer, true)
			bye.CSeq().SeqNo++
			carrier.send(bye)
			carrier.response(200)
			picker.send(reply(picker.request(sip.BYE), 200, "OK", "", ""))
			waitSIPIdle(t, server, pickerUser.ID)
		})
	}
}
