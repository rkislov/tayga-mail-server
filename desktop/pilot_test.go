package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"math"
	"os"
	"testing"
	"time"

	"github.com/pion/webrtc/v4/pkg/media"
)

// Opt-in only. This test writes to two disposable local test accounts.
func pilotAccount(t *testing.T, name string) *client {
	t.Helper()
	pw := os.Getenv("TAYGA_DESKTOP_PILOT_PASSWORD")
	if pw == "" {
		t.Skip("requires disposable loopback Tayga and SFU")
	}
	c := newClient(t.Context(), testVault(t), account{Origin: "http://127.0.0.1:38080"})
	if _, e := c.login(name+"@desktop.test", pw, "", ""); e != nil {
		t.Fatal(name, "login", e)
	}
	if _, e := c.verify(); e != nil {
		t.Fatal(name, "profile", e)
	}
	return c
}

func TestPilotMedia(t *testing.T) {
	a, b := pilotAccount(t, "pilot"), pilotAccount(t, "second")
	if _, e := a.meetings(); e != nil {
		t.Fatal("list", e)
	}
	item, e := a.createMeeting("Обсуждение проекта", []string{b.Email})
	if e != nil {
		t.Fatal("create", e)
	}
	tx, e := a.connect(t.Context(), item.Room)
	if e != nil {
		t.Fatal("sender", e)
	}
	defer tx.close()
	rx, e := b.connect(t.Context(), item.Room)
	if e != nil {
		t.Fatal("receiver", e)
	}
	defer rx.close()
	tx.mic.Store(true)
	tx.camera.Store(true)
	if _, e = tx.state(); e != nil {
		t.Fatal("state", e)
	}
	state, e := rx.state()
	if e != nil || len(state.Participants) != 2 {
		t.Fatal("participants", len(state.Participants), e)
	}
	var enc cameraEncoder
	defer enc.close()
	voice, e := newVoiceEncoder()
	if e != nil {
		t.Fatal(e)
	}
	img := image.NewYCbCr(image.Rect(0, 0, 320, 240), image.YCbCrSubsampleRatio420)
	for i := range img.Y {
		img.Y[i] = 160
	}
	for i := range img.Cb {
		img.Cb[i] = 128
		img.Cr[i] = 128
	}
	pcm, packet := make([]byte, pcmBytes), make([]byte, 1500)
	for j := 0; j < 960; j++ {
		binary.LittleEndian.PutUint16(pcm[2*j:], uint16(int16(6000*math.Sin(float64(j)*2*math.Pi/120))))
	}
	heard := false
	for i := range 180 {
		n, err := voice.Encode(pcm, packet)
		if err != nil {
			t.Fatal(err)
		}
		if err = tx.tracks[0].WriteSample(media.Sample{Data: packet[:n], Duration: 20 * time.Millisecond}); err != nil {
			t.Fatal(err)
		}
		if i%3 == 0 {
			vp8, err := enc.packet(img, tx.keyframe.Swap(false))
			if err != nil {
				t.Fatal(err)
			}
			if err = tx.tracks[1].WriteSample(media.Sample{Data: vp8, Duration: cameraPeriod}); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(20 * time.Millisecond)
		out := make([]byte, pcmBytes)
		rx.audio.play(out, nil, 960)
		heard = heard || !bytes.Equal(out, make([]byte, pcmBytes))
		frame := rx.frames.get(stream{tx.slot, false})
		if heard && frame != nil && frame.Bounds().Dx() == 320 && frame.RGBAAt(5, 5).R > 128 {
			return
		}
	}
	t.Fatalf("did not receive expected media: audio=%t video=%t", heard, rx.frames.get(stream{tx.slot, false}) != nil)
}
func TestPilotMailbox(t *testing.T) {
	a, b := pilotAccount(t, "pilot"), pilotAccount(t, "second")
	var folders struct{ Mailboxes []mailbox }
	if err := b.get(api+"mail/mailboxes", &folders); err != nil {
		t.Fatal(err)
	}
	var box string
	for _, f := range folders.Mailboxes {
		if f.Role == "inbox" || f.Name == "INBOX" {
			box = f.ID
		}
	}
	if box == "" {
		t.Fatal("no inbox")
	}
	subject := "Планы на неделю " + time.Now().Format("15:04:05.000")
	part := fileData{"plan.txt", []byte("example attachment")}
	t.Setenv("TAYGA_KES_ADAPTER", "")
	if err := a.sendMail(draft{To: b.Email, Subject: subject, Text: "Встреча в понедельник"}, []fileData{part}); err != nil {
		t.Fatal("send", err)
	}
	for range 20 {
		var list inbox
		if err := b.get(api+"mail/mailboxes/"+box+"/messages?limit=30&offset=0", &list); err != nil {
			t.Fatal("list", err)
		}
		for _, mail := range list.Messages {
			if mail.Subject != subject {
				continue
			}
			var full message
			if err := b.get(api+"mail/messages/"+mail.ID, &full); err != nil {
				t.Fatal("read", err)
			}
			if len(full.Attachments) != 1 {
				t.Fatal("attachment count", len(full.Attachments))
			}
			got, err := b.authorized("GET", api+"mail/messages/"+mail.ID+"/attachments/"+full.Attachments[0].ID, nil)
			if err != nil || !bytes.Equal(got, part.Data) {
				t.Fatal("attachment mismatch", err)
			}
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("message not delivered")
}
func TestPilotChat(t *testing.T) {
	a, b := pilotAccount(t, "pilot"), pilotAccount(t, "second")
	ca, e := a.chats()
	if e != nil {
		t.Fatal("channels", e)
	}
	cb, e := b.chats()
	if e != nil {
		t.Fatal("second channels", e)
	}
	prefs, e := a.chatPrefs()
	if e != nil || prefs.Status == "" || prefs.Push == "" {
		t.Fatal("preferences", prefs, e)
	}
	if e = a.call("PUT", mm+"users/me/status", map[string]string{"status": prefs.Status}, nil); e != nil {
		t.Fatal("status", e)
	}
	if e = a.call("PUT", mm+"users/me/notify_props", map[string]string{"push": prefs.Push}, nil); e != nil {
		t.Fatal("push", e)
	}
	dm, err := a.direct(ca.Me.ID, cb.Me.Email)
	if err != nil {
		t.Fatal("dm", err)
	}
	msg := "Подключаемся " + time.Now().Format("15:04:05.000")
	if e = a.call("POST", mm+"posts", map[string]string{"channel_id": dm.ID, "message": msg}, nil); e != nil {
		t.Fatal("post", e)
	}
	hist, e := b.history(dm.ID)
	if e != nil || len(hist.Posts) == 0 || hist.Posts[len(hist.Posts)-1].Message != msg {
		t.Fatal("chat message mismatch", e)
	}

	id, e := a.channelMeeting(dm.ID)
	if e != nil {
		t.Fatal("call", e)
	}
	history, e := b.history(dm.ID)
	if e != nil || len(history.Posts) < 1 || meetingCode(history.Posts[len(history.Posts)-1].Props.Link) != id {
		t.Fatal("meeting invitation", e)
	}
}
