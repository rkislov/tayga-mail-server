package sipserver

import (
	"bytes"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/storage"
)

func TestSIPQueueHoldMusic(t *testing.T) {
	store := newVoiceTestStore(t)
	server, tenant, domain := callbackTestServer(t, store)
	caller, callerUser := callbackTestPhone(t, server, store, tenant, domain, "101")
	_, agentUser := callbackTestPhone(t, server, store, tenant, domain, "102")
	ctx := t.Context()
	queue := VoiceQueue{Extension: "710", Agents: []string{"102"}, WaitSeconds: 20}
	if _, err := server.PutRouting(ctx, tenant.ID, RoutingPlan{Voice: VoiceConfig{Queues: []VoiceQueue{queue}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := server.ChangeQueueParticipation(ctx, agentUser, queue.Extension, QueuePause); err != nil {
		t.Fatal(err)
	}
	domainTarget := HoldMusicTarget{TenantID: tenant.ID, DomainID: domain.ID}
	queueTarget := HoldMusicTarget{TenantID: tenant.ID, Queue: queue.Extension}
	domainWav := wavePCM(tone(500, 1200), 1)
	queueWav := wavePCM(tone(600, 1200), 1)
	settings, err := server.GetHoldMusic(ctx, domainTarget)
	if err != nil || len(settings.Tracks) != 3 || settings.Track != "inherit" {
		t.Fatalf("unexpected domain defaults: %+v, %v", settings, err)
	}
	if _, err := server.UploadHoldMusic(ctx, domainTarget, settings.Revision, domainWav); err != nil {
		t.Fatal(err)
	}
	preview, err := server.HoldMusicAudio(ctx, queueTarget, "inherit")
	if err != nil || !bytes.Equal(preview, domainWav) {
		t.Fatalf("queue should inherit the domain track: %v", err)
	}

	settings, err = server.GetHoldMusic(ctx, queueTarget)
	if err != nil || !settings.AnnounceWait {
		t.Fatalf("unexpected queue defaults: %+v, %v", settings, err)
	}
	settings, err = server.UploadHoldMusic(ctx, queueTarget, settings.Revision, queueWav)
	if err != nil || !settings.HasCustom || settings.Track != "custom" {
		t.Fatalf("unexpected queue upload: %+v, %v", settings, err)
	}
	if _, err := server.SetHoldMusic(ctx, queueTarget, settings.Revision-1, "shore", nil); !errors.Is(err, storage.ErrSIPRoutingConflict) {
		t.Fatalf("stale revision: %v", err)
	}
	preview, err = server.HoldMusicAudio(ctx, queueTarget, "inherit")
	if err != nil || !bytes.Equal(preview, domainWav) {
		t.Fatalf("inherit preview should ignore the saved queue track: %v", err)
	}
	notice, err := server.PutVoiceNotificationProfile(ctx, tenant.ID, settings.Revision, "ru", "female")
	if err != nil {
		t.Fatal(err)
	}
	welcome := tone(425, 120)
	notice, err = server.PutVoiceNotificationAudio(ctx, tenant.ID, notice.Revision, "ru", promptQueueWait, wavePCM(welcome, 1))
	if err != nil {
		t.Fatal(err)
	}

	prefixes, err := stockWaitPrefixes()
	if err != nil {
		t.Fatal(err)
	}
	invite, answer := dialVoiceService(caller, queue.Extension, caller.sound())
	expectServiceAudio(t, caller, welcome, false)
	expectServiceAudio(t, caller, prefixes["ru/female"], true)
	readIVRAudio(t, caller, 600, 5*time.Second)
	caller.send(caller.dialogRequest(sip.BYE, invite, answer, true))
	caller.response(200)
	deadline := time.Now().Add(2 * time.Second)
	for {
		server.mu.Lock()
		busy := server.busy[callerUser.ID] > 0
		server.mu.Unlock()
		if !busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("queue call still holds the originating line after BYE")
		}
		time.Sleep(time.Millisecond)
	}

	off := false
	if _, err := server.SetHoldMusic(ctx, queueTarget, notice.Revision, "inherit", &off); err != nil {
		t.Fatal(err)
	}
	playback := server.holdMusicForQueue(ctx, tenant.ID, callerUser.ID, &queue, server.routing.active.Load())
	if playback.announceWait || !bytes.Equal(playback.pcm, domainWav[44:]) {
		t.Fatal("queue should inherit the domain track with announcements disabled")
	}
	// A fresh RTP port isolates the next call from audio already queued on the previous socket.
	nextRTP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = nextRTP.Close() })
	caller.rtp = nextRTP
	invite, answer = dialVoiceService(caller, queue.Extension, caller.sound())
	expectServiceAudio(t, caller, welcome, false)
	expectServiceAudio(t, caller, tone(500, 20), false)
	caller.send(caller.dialogRequest(sip.BYE, invite, answer, true))
	caller.response(200)
}

func TestSIPHoldMusicRemainingTimeVoices(t *testing.T) {
	prefixes, err := stockWaitPrefixes()
	if err != nil {
		t.Fatal(err)
	}
	for _, language := range notificationLanguages {
		for _, voice := range notificationVoices {
			prefix := prefixes[language+"/"+voice]
			for _, seconds := range []int{1, 2, 11, 45, 59, 60, 61, 120, 299, 300} {
				speech, err := waitTimeAnnouncement(language, voice, time.Duration(seconds)*time.Second)
				if err != nil || !bytes.HasPrefix(speech, prefix) || len(speech) <= len(prefix) {
					t.Fatalf("%s/%s cannot announce %d seconds: %v", language, voice, seconds, err)
				}
			}
		}
	}
}
