package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/gen2brain/malgo"
)

type voiceItem struct {
	ID, Caller string
	Created    int64 `json:"created_at"`
	Seconds    int
}

var voiceID = regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")

func (c *client) voices(ctx context.Context) ([]voiceItem, error) {
	data, err := c.authorizedContext(ctx, "GET", api+"sip/voicemail", nil)
	if err != nil {
		return nil, err
	}
	var v struct{ Items []voiceItem }
	err = json.Unmarshal(data, &v)
	return v.Items, err
}

// Only accept the mono 8 kHz PCM format produced by sipserver.wavePCM.
func voicePCM(b []byte) ([]byte, error) {
	le := binary.LittleEndian
	if len(b) <= 44 || len(b) > 44+16000*120 || len(b)%2 != 0 || string(b[:4]) != "RIFF" || string(b[8:16]) != "WAVEfmt " || string(b[36:40]) != "data" ||
		int(le.Uint32(b[4:])) != len(b)-8 || le.Uint32(b[16:]) != 16 || le.Uint16(b[20:]) != 1 || le.Uint16(b[22:]) != 1 || le.Uint32(b[24:]) != 8000 || le.Uint32(b[28:]) != 16000 || le.Uint16(b[32:]) != 2 || le.Uint16(b[34:]) != 16 || int(le.Uint32(b[40:])) != len(b)-44 {
		return nil, errors.New("Формат записи не поддерживается")
	}
	return b[44:], nil
}
func (c *client) voice(ctx context.Context, id string) ([]byte, error) {
	if !voiceID.MatchString(id) {
		return nil, errors.New("Неверный номер записи")
	}
	b, err := c.authorizedContext(ctx, "GET", api+"sip/voicemail/"+id, nil)
	if err != nil {
		return nil, err
	}
	return voicePCM(b)
}

func voiceStream(samples []byte, done func()) malgo.DataProc {
	return func(out, _ []byte, _ uint32) {
		clear(out)
		if len(samples) == 0 {
			done()
			return
		}
		samples = samples[copy(out, samples):]
	}
}
func (p *phonePanel) stopVoice() {
	if p.voiceCancel != nil {
		p.voiceCancel()
		p.voiceCancel = nil
		p.playing = ""
		p.voicemail.Refresh()
	}
}
func (p *phonePanel) play(v voiceItem) {
	same := p.playing == v.ID
	p.stopVoice()
	if same {
		return
	}
	if p.busy || p.inCall() {
		p.d.notice("Прослушивание доступно после звонка")
		return
	}
	ctx, cancel := context.WithCancel(p.ctx)
	p.voiceCancel = cancel
	p.playing = v.ID
	p.voicemail.Refresh()
	p.d.notice("")
	go func() {
		pcm, err := p.c.voice(ctx, v.ID)
		if err == nil {
			audio, stop := context.WithCancel(ctx)
			err = runSoundDevice(audio, malgo.Playback, 8000, nil, voiceStream(pcm, stop))
			stop()
			clear(pcm)
		}
		fyne.Do(func() {
			if ctx.Err() != nil {
				return
			}
			p.stopVoice()
			if err != nil && !errors.Is(err, context.Canceled) {
				p.d.notice("Не удалось воспроизвести запись. " + err.Error())
			}
		})
	}()
}

func (p *phonePanel) loadVoices() {
	p.stopVoice()
	p.voiceRevision++
	rev := p.voiceRevision
	set(p.voicemail, hint("Загрузка…"))
	work(p.d, func() ([]voiceItem, error) { return p.c.voices(p.ctx) }, func(items []voiceItem) {
		if p.voiceRevision == rev {
			p.voiceList(items)
		}
	}, func(err error) {
		if p.voiceRevision == rev {
			set(p.voicemail, wrap("Не удалось получить сообщения. "+err.Error()))
		}
	})
}
func (p *phonePanel) voiceList(items []voiceItem) {
	if len(items) == 0 {
		set(p.voicemail, container.NewCenter(hint("Пока нет сообщений")))
		return
	}
	list := widget.NewList(func() int { return len(items) }, func() obj {
		return newPhoneRow(true)
	}, func(i int, o obj) {
		v := items[i]
		r := o.(*phoneRow)
		r.title.SetText(fmt.Sprintf("%s    ·    %d:%02d", first(v.Caller, "Скрытый номер"), v.Seconds/60, v.Seconds%60))
		r.detail.SetText(time.Unix(v.Created, 0).Format("02.01.06   15:04"))
		b := r.play
		b.OnTapped = func() { p.play(v) }
		if p.playing == v.ID {
			b.SetIcon(theme.MediaStopIcon())
			b.Importance = widget.HighImportance
		} else {
			b.SetIcon(theme.MediaPlayIcon())
			b.Importance = widget.MediumImportance
		}
		b.Refresh()
		r.pick.OnTapped = func() { p.selectNumber(v.Caller) }
	})
	set(p.voicemail, list)
}
