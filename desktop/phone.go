package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/pion/webrtc/v4"
)

var phoneIcon = theme.NewThemedResource(fyne.NewStaticResource("phone.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M5 2h3l2 6-3 2q2 5 7 7l2-3 6 2v3q0 3-3 3C10 22 2 14 2 5q0-3 3-3Z"/></svg>`)))
var phoneNumber = regexp.MustCompile(`^[+*]?[0-9]{1,25}$`)

type phoneRequest struct {
	AcceptTransfer bool   `json:"accept_transfer,omitempty"`
	Digit          string `json:"digit,omitempty"`
	Action         string `json:"action"`
	Session        string `json:"session,omitempty"`
	CallID         string `json:"call_id,omitempty"`
	Number         string `json:"number,omitempty"`
	Offer          string `json:"offer,omitempty"`
}
type phoneCall struct {
	ID, Direction, Number, Name, State string
	Status                             int `json:"sip_status"`
}
type phoneState struct {
	Transfer                   bool
	Available                  bool
	Session, Extension, Answer string
	Call, Waiting              *phoneCall
}

func (c *client) phoneCommand(ctx context.Context, r phoneRequest) (phoneState, error) {
	var s phoneState
	// Session-bearing status uses the same JSON API as the other commands.
	// Never put session identifiers into GET caches or URLs.
	method := "POST"
	var body any = r
	if r.Action == "status" && r.Session == "" {
		method = "GET"
		body = nil
	}
	data, err := c.authorizedContext(ctx, method, api+"sip/web", body)
	if err != nil {
		return s, err
	}
	if json.Unmarshal(data, &s) != nil {
		return s, errors.New("Некорректный ответ телефонии")
	}
	if r.Session != "" && r.Action != "stop" && (!s.Available || s.Session != r.Session) {
		return phoneState{}, statusError(404)
	}
	return s, nil
}

func (c *client) releasePhone(session string) {
	if session == "" {
		return
	}
	c.auth.Lock()
	token := c.Tokens.Access
	c.auth.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = c.requestContext(ctx, "POST", api+"sip/web", phoneRequest{Action: "stop", Session: session}, token)
	}()
}

type phonePanel struct {
	contacts                map[string]string
	shortcutsList           []fyne.Shortcut
	voicemail               *fyne.Container
	voiceRevision           int
	playing                 string
	voiceCancel             context.CancelFunc
	startMuted              bool
	d                       *desk
	c                       *client
	ctx                     context.Context
	cancel, stopRing        context.CancelFunc
	state                   phoneState
	media                   *phoneMedia
	mediaID, problem        string
	busy, ring              bool
	revision                int
	controls, history, book *fyne.Container
	number                  *widget.Entry
	pollTimer               *time.Timer
}

func (p *phonePanel) silence() {
	if p.stopRing != nil {
		p.stopRing()
		p.stopRing = nil
	}
}

func (p *phonePanel) drop() {
	p.silence()
	if p.media != nil {
		p.media.close()
		p.media = nil
		p.mediaID = ""
	}
}

func (p *phonePanel) close() {
	for _, sc := range p.shortcutsList {
		p.d.w.Canvas().RemoveShortcut(sc)
	}
	p.stopVoice()
	p.cancel()
	if p.pollTimer != nil {
		p.pollTimer.Stop()
	}
	p.drop()
	p.c.releasePhone(p.state.Session)
}

func (p *phonePanel) schedule() {
	if p.state.Session != "" && p.ctx.Err() == nil {
		p.pollTimer = time.AfterFunc(time.Second, func() {
			fyne.Do(func() {
				if p.ctx.Err() == nil && !p.busy {
					p.run(phoneRequest{Action: "status"})
				}
			})
		})
	}
}

func (p *phonePanel) apply(s phoneState) {
	before := p.state.Call
	p.state = s
	call := s.Call
	if p.inCall() {
		p.stopVoice()
	}
	if call == nil || call.State == "ended" || call.ID != p.mediaID {
		if p.media != nil {
			p.drop()
		}
		if before != nil && before.State != "ended" && (call == nil || call.State == "ended" || call.ID != before.ID) {
			p.loadHistory()
		}
	} else if p.media != nil {
		p.media.live.Store(call.State == "active")
	}
	if call != nil && call.Direction == "inbound" && call.State == "ringing" && p.ring {
		if p.stopRing == nil {
			ctx, stop := context.WithCancel(p.ctx)
			p.stopRing = stop
			go func() {
				if phoneRing(ctx) != nil && ctx.Err() == nil {
					fyne.Do(func() {
						if ctx.Err() == nil {
							p.problem = "Нет звука вызова. Проверьте динамики"
							p.render()
						}
					})
				}
			}()
		}
	} else {
		p.silence()
	}
}

func (p *phonePanel) run(req phoneRequest) {
	if p.busy || p.ctx.Err() != nil {
		return
	}
	if p.pollTimer != nil {
		p.pollTimer.Stop()
	}
	if req.Action == "dial" || req.Action == "answer" {
		p.stopVoice()
	}
	req.Session = p.state.Session
	polling := req.Action == "status" && req.Session != ""
	p.revision++
	rev := p.revision
	if !polling {
		p.busy = true
		p.problem = ""
		p.render()
	}
	if (req.Action == "hangup" && (req.CallID == p.mediaID || p.media == nil)) || req.Action == "stop" {
		p.drop()
	}
	if req.Action == "start" {
		req.AcceptTransfer = true
		p.d.notice("")
	}
	if req.Action == "answer" {
		p.silence()
	}
	go func() {
		ctx, cancel := context.WithTimeout(p.ctx, 30*time.Second)
		defer cancel()
		var media *phoneMedia
		var err error
		if req.Action == "dial" || req.Action == "answer" {
			media, err = newPhoneMedia(p.ctx, strings.HasPrefix(p.c.Origin, "http://"))
			if err == nil {
				err = media.audio()
			}
			if err == nil {
				req.Offer, err = media.offer()
			}
		}
		var s phoneState
		if err == nil {
			if polling {
				var end context.CancelFunc
				ctx, end = context.WithTimeout(ctx, 6*time.Second)
				defer end()
			}
			s, err = p.c.phoneCommand(ctx, req)
		}
		if err == nil && media != nil {
			if s.Call == nil || s.Call.ID == "" || (req.CallID != "" && s.Call.ID != req.CallID) || media.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: s.Answer}) != nil {
				if s.Call != nil {
					_, _ = p.c.phoneCommand(ctx, phoneRequest{Action: "hangup", Session: req.Session, CallID: s.Call.ID})
				}
				err = errors.New("Не удалось согласовать звук WebRTC")
			}
		}
		if err != nil && media != nil {
			media.close()
			media = nil
		}
		s.Answer = ""
		fyne.Do(func() {
			if p.ctx.Err() != nil || p.revision != rev {
				if media != nil {
					media.close()
				}
				if req.Action == "start" {
					p.c.releasePhone(s.Session)
				}
				return
			}
			p.busy = false
			if polling && err == nil && reflect.DeepEqual(s, p.state) {
				p.schedule()
				return
			}
			if err != nil {
				p.problem = err.Error()
				switch err {
				case statusError(409):
					if req.Action == "transfer" {
						p.problem = "Перевод отклонён. Проверьте номер и поддержку перевода у собеседника."
					} else if req.Action == "start" {
						p.problem = "Добавочный уже занят. Выключите телефон в другом клиенте или дождитесь освобождения сеанса."
					} else {
						p.problem = "Состояние звонка изменилось. Проверьте линию."
					}
				case statusError(404):
					p.drop()
					p.state = phoneState{}
					p.problem = "Сеанс недоступен. Проверьте подключение к тому же узлу SIP и обновите статус."
				case statusError(400):
					p.problem = "Проверьте номер и поддержку WebRTC на сервере."
				}
				if polling || req.Action == "stop" || req.Action == "hangup" && p.media == nil && err != statusError(409) {
					p.drop()
					p.c.releasePhone(p.state.Session)
					p.state = phoneState{}
				}
			} else {
				if media != nil {
					p.media, p.mediaID = media, s.Call.ID
					media.muted.Store(p.startMuted)
					p.startTones(media, s.Session, s.Call.ID)
					go func() {
						select {
						case <-media.ctx.Done():
						case problem := <-media.failed:
							fyne.Do(func() {
								if p.media == media {
									p.run(phoneRequest{Action: "hangup", CallID: p.mediaID})
									p.problem = problem.Error()
									p.render()
								}
							})
						}
					}()
				}
				p.apply(s)
				if req.Action == "transfer" {
					p.d.notice("Перевод на " + req.Number + " принят. Ответ получателя не проверяется.")
				}
			}
			p.render()
			p.schedule()
		})
	}()
}

func (d *desk) telephone() {
	d.shell("Телефон")
	if d.c.offline {
		set(d.pane, tile(col(title("Телефон"), wrap("Для звонков и журнала подключитесь к серверу в настройках."))))
		return
	}
	p := d.newPhonePanel()
	p.run(phoneRequest{Action: "status"})
	p.loadBook()
	p.loadVoices()
	p.loadHistory()
}

func (d *desk) newPhonePanel() *phonePanel {
	ctx, cancel := context.WithCancel(d.c.ctx)
	p := &phonePanel{d: d, c: d.c, ctx: ctx, cancel: cancel, ring: true, voicemail: container.NewStack(), controls: container.NewStack(), book: container.NewStack(), history: container.NewStack(), number: input("Добавочный или городской номер")}
	d.phone = p
	top := row(title("Телефон"), stretch(), button("", theme.SettingsIcon(), p.soundSettings), button("", theme.ViewRefreshIcon(), func() { p.run(phoneRequest{Action: "status"}) }))
	p.number.OnSubmitted = func(string) {
		if p.d.phone == p && p.d.w.Canvas().Overlays().Top() == nil {
			p.dial()
		}
	}
	bottom := col(p.shortcuts(), hint("Enter   ·   Позвонить из поля номера"))
	left := border(top, bottom, nil, nil, container.NewVScroll(p.controls))
	card := func(label string, refresh func(), content obj) obj {
		return tile(border(row(title(label), stretch(), button("", theme.ViewRefreshIcon(), refresh)), nil, nil, nil, content))
	}
	right := d.split("phone.rows", .5, card("Справочник", p.loadBook, p.book), d.split("phone.history", .5, card("Журнал звонков", p.loadHistory, p.history), card("Голосовая почта", p.loadVoices, p.voicemail)))
	set(d.pane, d.split("phone.dial", .38, tile(sized(312, 1, left)), right))
	return p
}

func (p *phonePanel) render() {
	s := p.state
	items := col()
	add := func(label string, primary bool, req phoneRequest) *widget.Button {
		b := button(label, nil, func() { p.run(req) })
		if primary {
			b.Importance = widget.HighImportance
		}
		if p.busy {
			b.Disable()
		}
		return b
	}
	if p.busy {
		items.Add(hint("Подключение…"))
	}
	if p.problem != "" {
		note := wrap(p.problem)
		note.Importance = widget.WarningImportance
		items.Add(note)
	}
	if !s.Available {
		if !p.busy {
			items.Add(wrap("Телефон недоступен. Уточните у администратора, включены ли SIP и WebRTC, разрешены ли звонки и назначен ли вам добавочный."))
			items.Add(add("Проверить снова", false, phoneRequest{Action: "status"}))
			items.Add(phoneKeys(nil, true))
		}
		set(p.controls, items)
		return
	}
	label := "Выключен"
	if s.Session != "" {
		label = "На связи"
	}
	items.Add(txt("Добавочный "+s.Extension+"   ·   "+label, 16, emerald700, true))
	call := s.Call
	if call != nil {
		desc := map[string]string{"dialing": "Набор номера", "ringing": "Идёт вызов", "connecting": "Соединение", "active": "Разговор", "ended": "Звонок завершён"}[call.State]
		if call.Direction == "inbound" && call.State == "ringing" {
			desc = "Входящий звонок"
		}
		if call.State == "ended" && call.Status > 0 {
			desc += fmt.Sprintf(" · SIP %d", call.Status)
		}
		if call.State == "ended" {
			items.Add(wrap(desc + "   " + one(call.Number+" "+call.Name)))
		} else {
			if call.State == "ringing" && call.Direction == "inbound" {
				items.Add(blank(1, 24))
				items.Add(container.NewCenter(sized(94, 94, p.d.peerPhoto(directoryPhotoPath(p.contacts[call.Number]), first(call.Name, call.Number), 94))))
			}
			items.Add(container.NewCenter(txt(desc, 14, slate500, false)))
			peer := line(one(call.Number+"   "+call.Name), true)
			peer.Alignment = fyne.TextAlignCenter
			peer.SizeName = theme.SizeNameHeadingText
			items.Add(peer)
		}
	}
	if call == nil || call.State == "ended" {
		p.keypad(items)
	}
	if s.Session == "" {
		items.Add(wrap("Для добавочного доступен один сеанс. Входящие будут поступать в этот клиент в первую очередь."))
		items.Add(add("Включить телефон", true, phoneRequest{Action: "start"}))
	} else if call == nil || call.State == "ended" {
		dial := add("Позвонить", true, phoneRequest{})
		dial.OnTapped = p.dial
		dial.SetIcon(phoneIcon)
		items.Add(border(nil, nil, nil, add("Выключить", false, phoneRequest{Action: "stop"}), dial))
		items.Add(hint("Входящие доступны, пока открыт этот раздел"))
	} else {
		buttons := container.NewGridWithColumns(2)
		end := "Завершить"
		if call.State == "ringing" && call.Direction == "inbound" {
			buttons.Add(add("Ответить", true, phoneRequest{Action: "answer", CallID: call.ID}))
			end = "Отклонить"
		}
		if m := p.media; m != nil {
			text := "Выкл. микрофон"
			if m.muted.Load() {
				text = "Вкл. микрофон"
			}
			buttons.Add(button(text, nil, p.mute))
		}
		hang := add(end, false, phoneRequest{Action: "hangup", CallID: call.ID})
		hang.Importance = widget.DangerImportance
		buttons.Add(hang)
		items.Add(buttons)
		if call.State == "active" {
			if s.Transfer {
				items.Add(button("Перевести звонок", theme.NavigateNextIcon(), func() { p.transfer("") }))
			} else {
				items.Add(hint("Для перевода требуется обновление сервера"))
			}
		}
		if call.State == "active" && call.Direction == "outbound" {
			items.Add(hint("Тоновый набор"))
			items.Add(phoneKeys(p.tone, p.busy))
		}
		if w := s.Waiting; w != nil {
			items.Add(wrap("Ожидает " + w.Number + ". Для ответа завершите текущий звонок."))
			items.Add(add("Отклонить ожидающий", false, phoneRequest{Action: "hangup", CallID: w.ID}))
		}
	}
	set(p.controls, items)
}
