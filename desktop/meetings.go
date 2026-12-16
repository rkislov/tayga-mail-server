package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/gen2brain/malgo"
)

func (d *desk) meetings() {
	d.shell("Встречи")
	c := d.c
	area := container.NewStack(container.NewCenter(hint("Загружаем встречи…")))
	header := row(title("Видеовстречи"), stretch(), button("Обновить", theme.ViewRefreshIcon(), d.meetings))
	set(d.pane, border(pad(9, 5, header), nil, nil, nil, area))
	work(d, c.meetings, func(list directory) { d.meetingList(area, list.Meetings) }, func(e error) {
		if e == statusError(403) {
			e = errors.New("Видеовстречи отключены для вашего домена")
		}
		set(area, tile(container.NewCenter(hint(e.Error()))))
	})
}

func (d *desk) meetingList(area *fyne.Container, items []meeting) {
	c := d.c
	titleField := input("Название встречи")
	const guestHint = "Адреса коллег через запятую"
	const meetingInfo = "Участники из вашего домена увидят встречу в общем списке."
	guests := input(guestHint)
	info := wrap(meetingInfo)
	webinar := widget.NewCheck("Вебинар", func(on bool) {
		if on {
			guests.SetPlaceHolder("Адреса докладчиков")
			info.SetText("До пяти докладчиков из вашего домена через запятую. Остальные подключатся как зрители.")
		} else {
			guests.SetPlaceHolder(guestHint)
			info.SetText(meetingInfo)
		}
	})
	create := action("Создать и войти", theme.ContentAddIcon(), nil)
	create.OnTapped = func() {
		name := titleField.Text
		var addresses []string
		if s := strings.TrimSpace(guests.Text); s != "" {
			var err error
			addresses, err = recipients(s)
			if err != nil {
				d.fail(err)
				return
			}
		}
		asWebinar := webinar.Checked
		create.Disable()
		work(d, func() (meeting, error) { return c.createMeetingWithWebinar(name, addresses, asWebinar) }, d.join, func(e error) { create.Enable(); d.fail(e) })
	}
	code := input("Код встречи или ссылка")
	join := button("Войти по коду", theme.NavigateNextIcon(), func() {
		id := meetingCode(code.Text)
		if id == "" {
			d.fail(errors.New("Проверьте код встречи Тайги"))
			return
		}
		d.join(meeting{Title: "Видеовстреча", Room: id})
	})
	left := col(tile(col(title("Новая встреча"), titleField, webinar, guests, info, create)), tile(col(line("Есть приглашение?", true), code, join)))
	sort.SliceStable(items, func(i, j int) bool { return items[i].Created.After(items[j].Created) })
	var history obj
	if len(items) == 0 {
		history = tile(container.NewCenter(col(container.NewCenter(title("Встреч пока нет")), hint("Создайте встречу или введите код приглашения"))))
	} else {
		history = widget.NewList(func() int { return len(items) }, func() obj {
			return container.NewStack(meetingCard(meeting{}, nil, nil))
		}, func(i int, o obj) {
			item := items[i]
			// Reuse a single tile for each visible list row.
			var recordings func()
			if item.recordingOwner(c) {
				recordings = func() { d.showRecordings(c.ctx, item) }
			}
			set(o.(*fyne.Container), meetingCard(item, func() { d.join(item) }, recordings))
		})
	}
	set(area, d.split("meetings.list", .71, history, sized(236, 1, container.NewVScroll(left))))
}
func meetingCard(item meeting, join, recordings func()) obj {
	kind := "Встреча"
	if item.Webinar {
		kind = "Вебинар"
	}
	if !item.Created.IsZero() {
		kind += "  ·  " + item.Created.Local().Format("02.01.2006 в 15:04")
	}
	actions := row()
	if recordings != nil {
		actions.Add(button("Записи", theme.DownloadIcon(), recordings))
	}
	actions.Add(action("Войти", theme.MediaVideoIcon(), join))
	return tile(border(nil, nil, nil, container.NewCenter(actions), col(line(first(one(item.Title), "Видеовстреча"), true), line(kind, false))))
}

// Only extract the local room identifier. Never navigate to an invitation URL
// or forward credentials to a host mentioned in a chat message.
func meetingCode(raw string) string {
	id := strings.TrimSpace(raw)
	if u, e := url.Parse(id); e == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Query().Get("app") == "vks" {
		id = u.Query().Get("room")
	}
	if roomID.MatchString(id) {
		return id
	}
	return ""
}

func (c *client) channelMeeting(id string) (string, error) {
	if _, e := c.meetings(); e != nil {
		return "", e
	}
	var r struct {
		Link string `json:"navigate_to_url"`
	}
	cmd := map[string]any{"path": "/start-channel-call", "context": map[string]string{"app_id": "tms-jitsi", "channel_id": id}}
	e := c.call("POST", "/plugins/com.mattermost.apps/api/v1/call", cmd, &r)
	if e != nil {
		return "", e
	}
	if room := meetingCode(r.Link); room != "" {
		return room, nil
	}
	return "", errors.New("Сервер не вернул код встречи")
}
func (d *desk) startCall(ch channel) {
	c, rev := d.c, d.request
	dialog.ShowConfirm("Начать видеовстречу?", "Ссылка будет отправлена всем участникам этого чата.", func(ok bool) {
		if !ok || d.request != rev {
			return
		}
		d.notice("Создаём комнату…")
		work(d, func() (string, error) { return c.channelMeeting(ch.ID) }, func(room string) {
			if rev == d.request {
				d.join(meeting{Title: ch.Display, Room: room})
			}
		}, nil)
	}, d.w)
}

func (d *desk) join(item meeting) {
	d.shell("Встречи")
	c := d.c
	ctx, cancel := context.WithCancel(c.ctx)
	d.endMeeting = cancel
	set(d.pane, tile(container.NewCenter(col(title("Подключаемся к встрече"), hint("Камера и микрофон выключены"), button("Отмена", theme.CancelIcon(), d.meetings)))))
	go func() {
		m, err := c.connect(ctx, item.Room)
		if err == nil {
			go func() { <-ctx.Done(); m.close() }()
		}
		fyne.Do(func() {
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				d.meetings()
				if err == statusError(409) {
					err = errors.New("Встреча заполнена или вы уже вошли с другого устройства")
				}
				d.fail(err)
				return
			}
			d.live(ctx, m, item)
		})
	}()
}

func (d *desk) deviceButton(ctx context.Context, name string, icon fyne.Resource, enabled *atomic.Bool, start func(context.Context) error) *widget.Button {
	b := button(name+" выкл.", icon, nil)
	var stop context.CancelFunc
	off := func() {
		enabled.Store(false)
		if stop != nil {
			stop()
			stop = nil
		}
		b.Importance = widget.LowImportance
		b.SetText(name + " выкл.")
	}
	b.OnTapped = func() {
		if ctx.Err() != nil {
			return
		}
		if stop != nil {
			off()
			return
		}
		active, end := context.WithCancel(ctx)
		stop = end
		enabled.Store(true)
		b.Importance = widget.HighImportance
		b.SetText(name + " вкл.")
		go func() {
			err := start(active)
			fyne.Do(func() {
				if active.Err() != nil {
					return
				}
				off()
				if err != nil {
					d.fail(fmt.Errorf("%s. Проверьте устройство и разрешения ОС. %w", name, err))
				}
			})
		}()
	}
	return b
}

func watermark(data string) obj {
	_, s, ok := strings.Cut(data, ";base64,")
	if !ok || len(s) > 2<<20 {
		return blank(1, 1)
	}
	b, e := base64.StdEncoding.DecodeString(s)
	if e != nil {
		return blank(1, 1)
	}
	cfg, _, e := image.DecodeConfig(bytes.NewReader(b))
	if e != nil || cfg.Width > 4096 || cfg.Height > 4096 {
		return blank(1, 1)
	}
	img, _, e := image.Decode(bytes.NewReader(b))
	if e != nil {
		return blank(1, 1)
	}
	mark := canvas.NewImageFromImage(img)
	mark.FillMode = canvas.ImageFillContain
	mark.Translucency = .2
	return sized(100, 50, mark)
}

func (d *desk) liveView(ctx context.Context, m *conference, item meeting) (func(meetingState), func()) {
	mic := d.deviceButton(ctx, "Микрофон", theme.MediaMusicIcon(), &m.mic, m.microphone)
	cam := d.deviceButton(ctx, "Камера", theme.MediaVideoIcon(), &m.camera, m.webcam)
	toggle := cam.OnTapped
	cam.OnTapped = func() {
		// Don't show the last preview when the camera is enabled again.
		toggle()
		if !m.camera.Load() {
			m.frames.forget(stream{m.slot, false})
		}
	}
	if m.slot < 0 {
		mic.Disable()
		cam.Disable()
		d.notice("Вы подключены как зритель")
	}
	exit := button("Покинуть", theme.LogoutIcon(), d.meetings)
	exit.Importance = widget.DangerImportance
	copyID := button("Код встречи", theme.ContentCopyIcon(), func() {
		fyne.CurrentApp().Clipboard().SetContent(item.Room)
		d.notice("Код встречи скопирован")
	})
	large := m.admitted.Room.Stage > 20
	var roster, cells, catalog []participant
	var design *meetingDesign
	var speaker string
	var layout, shown int
	var update func()
	focus := stream{-1, false}
	pin := func(key stream) {
		if ctx.Err() != nil || m.switching.Load() {
			return
		}
		focus = key
		update()
	}
	grid := newMeetingGrid(pin)
	grid.Hide()
	bg := canvas.NewRectangle(slate900)
	bg.CornerRadius = rounded
	video := canvas.NewImageFromImage(nil)
	video.FillMode = canvas.ImageFillContain
	video.ScaleMode = canvas.ImageScaleFastest
	video.Hide()
	idle := txt("Камеры выключены", 18, slate400, false)
	label := txt("", 15, color.White, true)
	plate := canvas.NewRectangle(color.NRGBA{15, 23, 42, 205})
	plate.CornerRadius = 8
	caption := row(container.NewStack(plate, pad(12, 6, label)), stretch())
	stage := container.NewStack(bg, container.NewCenter(idle), video, pad(14, 14, border(row(stretch(), watermark(m.watermark)), caption, nil, nil, stretch())))
	preview := canvas.NewImageFromImage(nil)
	preview.FillMode = canvas.ImageFillContain
	preview.ScaleMode = canvas.ImageScaleFastest
	preview.Hide()
	noCam := container.NewCenter(hint("Ваша камера выключена"))
	self := sized(212, 145, container.NewStack(noCam, preview))
	count := widget.NewLabelWithStyle("Участники", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	sideHeader := col(self, widget.NewSeparator())
	people := widget.NewList(func() int { return len(roster) }, func() obj {
		return container.NewStack(blank(1, 38))
	}, func(i int, o obj) {
		p := roster[i]
		name := first(one(p.Name), "Участник")
		if p.Slot == m.slot {
			name = "Вы"
		}
		ic := theme.VolumeMuteIcon()
		if p.Mic {
			ic = theme.VolumeUpIcon()
		}
		tools := row()
		if p.Camera && !(design != nil && design.hideSelf && p.Slot == m.slot) {
			tools.Add(button("", theme.MediaVideoIcon(), func() { pin(stream{p.Slot, false}) }))
		}
		if p.Screen {
			tools.Add(button("", theme.ComputerIcon(), func() { pin(stream{p.Slot, true}) }))
		}
		active := speaker != "" && p.ID == speaker
		if active {
			name = "Говорит · " + name
		}
		set(o.(*fyne.Container), border(nil, nil, container.NewCenter(widget.NewIcon(ic)), tools, line(name, active)))
	})
	side := sized(220, 1, border(sideHeader, nil, nil, nil, people))
	single := d.split("meetings.live", .76, tile(stage), tile(side))
	var gallery obj
	main := container.NewStack(single)
	controls := row(mic, cam, stretch())
	modes := map[int]*widget.Button{}
	addMode := func(size int, name string, icon fyne.Resource) {
		b := button(name, icon, func() {
			if ctx.Err() != nil {
				return
			}
			focus = stream{-1, false}
			if int(m.layout.Load()) != size || m.design.Load() != nil {
				m.setLayout(size)
			}
			update()
		})
		modes[size] = b
		controls.Add(b)
	}
	addMode(0, "Докладчик", theme.AccountIcon())
	right := row()
	pageLabel := widget.NewLabelWithStyle("", fyne.TextAlignCenter, fyne.TextStyle{})
	page := func(delta int) {
		focus = stream{-1, false}
		m.page.Store(int32(shown + delta))
		m.wakePoll()
		update()
	}
	previous := button("", theme.NavigateBackIcon(), func() { page(-1) })
	next := button("", theme.NavigateNextIcon(), func() { page(1) })
	pager := row(previous, sized(72, 1, pageLabel), next)
	pager.Hide()
	previous.Disable()
	next.Disable()
	if large {
		addMode(50, "50 окон", theme.GridIcon())
		addMode(100, "100 окон", theme.GridIcon())
		pager.Show()
		right.Add(sized(156, 1, col(count, container.NewCenter(hint("Звук со всех страниц")))))
	} else {
		sideHeader.Add(count)
	}
	mode := button("Раскладка", theme.GridIcon(), func() {
		if ctx.Err() != nil {
			return
		}
		if design != nil && focus.slot >= 0 {
			focus = stream{-1, false}
			update()
			return
		}
		d.editMeetingDesign(ctx, m, catalog, func() { focus = stream{-1, false}; update() })
	})
	modes[designLayout] = mode
	controls.Add(mode)
	right.Add(pager)
	right.Add(copyID)
	controls.Add(stretch())
	controls.Add(exit)
	recording, refreshRecording := d.recordingControls(ctx, m, item)
	headline := border(nil, nil, recording, right, line(one(item.Title), true))
	subtitles, refreshCaptions := m.cc.controls()
	set(d.pane, border(tile(headline), tile(col(subtitles, controls)), nil, nil, main))

	refresh := func(state meetingState) {
		headerSize := headline.MinSize()
		refreshRecording(state)
		catalog = state.catalog
		if catalog == nil {
			catalog = state.Participants
		}
		if large || state.pages > 1 {
			pager.Show()
		} else {
			pager.Hide()
		}
		if state.pages > 0 {
			if shown != state.page {
				focus = stream{-1, false}
			}
			shown = state.page
			if text := fmt.Sprintf("%d / %d", state.page+1, state.pages); pageLabel.Text != text {
				pageLabel.SetText(text)
			}
			if state.page > 0 {
				previous.Enable()
			} else {
				previous.Disable()
			}
			if state.page+1 < state.pages {
				next.Enable()
			} else {
				next.Disable()
			}
		}
		if text := fmt.Sprintf("Участники  ·  %d", state.Room.Participants); count.Text != text {
			count.SetText(text)
		}
		if headline.MinSize() != headerSize {
			headline.Refresh()
		}
		if speaker == state.ActiveSpeaker && layout == state.layout && design == state.design && (design == nil || slices.Equal(cells, state.tiles)) && slices.Equal(roster, state.Participants) {
			return
		}
		if layout != state.layout || design != state.design {
			focus = stream{-1, false}
		}
		layout, speaker = state.layout, state.ActiveSpeaker
		design = state.design
		focus = m.reconcileFocus(roster, state.Participants, focus)
		roster = state.Participants
		cells = state.tiles
		if large && layout > 0 {
			cells = meetingGridMembers(roster, m.slot, layout)
		}
		people.Refresh()
		if design != nil && design.hideSelf {
			self.Hide()
		} else {
			self.Show()
		}
	}
	update = func() {
		refreshCaptions()
		m.pinned.Store(int32(focus.slot + 1))
		for size, b := range modes {
			level := widget.LowImportance
			if layout == size && focus.slot < 0 {
				level = widget.HighImportance
			}
			if b.Importance != level {
				b.Importance = level
				b.Refresh()
			}
		}
		if (large && layout > 0 || design != nil) && focus.slot < 0 {
			if gallery == nil {
				gallery = tile(container.NewStack(grid, pad(10, 10, border(row(stretch(), watermark(m.watermark)), nil, nil, nil, stretch()))))
			}
			if !grid.Visible() {
				grid.Show()
				set(main, gallery)
			}
			grid.paintDesign(m, cells, speaker, design)
			return
		}
		if grid.Visible() {
			grid.Hide()
			set(main, single)
		}
		img, name := m.focusedFrame(roster, speaker, focus)
		if img == nil {
			if video.Visible() {
				video.Hide()
				video.Image = nil
				idle.Show()
			}
		} else if !video.Visible() || img != video.Image {
			idle.Hide()
			video.Image = img
			video.Show()
			video.Refresh()
		}
		if runes := []rune(one(name)); len(runes) > 35 {
			name = string(runes[:35]) + "…"
		}
		if label.Text != name {
			label.Text = name
			label.Refresh()
			caption.Refresh()
		}
		if p := m.frames.get(stream{m.slot, false}); p != nil && m.camera.Load() {
			if !preview.Visible() || p != preview.Image {
				preview.Image = p
				preview.Show()
				preview.Refresh()
				noCam.Hide()
			}
		} else if preview.Visible() {
			preview.Hide()
			preview.Image = nil
			noCam.Show()
		}
	}
	return refresh, update
}
func (d *desk) live(parent context.Context, m *conference, item meeting) {
	ctx, stop := m.monitor(parent)
	context.AfterFunc(ctx, func() {
		_ = m.pc.Close()
		fyne.Do(func() {
			if parent.Err() != nil {
				return
			}
			if errors.Is(context.Cause(ctx), lostMedia) {
				set(d.pane, tile(container.NewCenter(col(title("Восстанавливаем связь"), hint("Микрофон и камера выключены"), button("Покинуть", theme.LogoutIcon(), d.meetings)))))
				go func() {
					next, err := m.recoverPeer(parent)
					fyne.Do(func() {
						if parent.Err() != nil {
							if next != nil {
								go next.pc.Close()
							}
							return
						}
						if err != nil {
							d.meetings()
							d.fail(err)
							return
						}
						d.live(parent, next, item)
						d.notice("Связь восстановлена. Микрофон и камера выключены.")
					})
				}()
				return
			}
			d.meetings()
			d.fail(context.Cause(ctx))
		})
	})
	refresh, update := d.liveView(ctx, m, item)
	go func() {
		if err := soundDevice(ctx, malgo.Playback, m.playMeeting); err != nil {
			fyne.Do(func() {
				if ctx.Err() == nil {
					d.notice("Воспроизведение звука недоступно. Проверьте динамики.")
				}
			})
		}
	}()
	go func() {
		for {
			s, e := m.pollWithRetry(ctx)
			if ctx.Err() != nil {
				return
			}
			if s.Reconnect {
				m.resume.Store(&s)
			}
			if s.Reconnect || e != nil && !finalMeetingError(e) {
				stop(lostMedia)
				return
			}
			if e != nil {
				stop(e)
				return
			}
			fyne.DoAndWait(func() {
				if ctx.Err() == nil {
					refresh(s)
					m.confirmPage()
					update()
				}
			})
			select {
			case <-ctx.Done():
				return
			case <-m.pollNow:
			case <-time.After(2 * time.Second):
			}
		}
	}()
	go func() {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				fyne.DoAndWait(func() {
					if ctx.Err() == nil {
						update()
					}
				})
			}
		}
	}()
}
