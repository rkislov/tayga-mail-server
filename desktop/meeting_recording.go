package main

import (
	"context"
	"fmt"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/google/uuid"
)

type recordCommand struct{ action, layout, screen string }

// Permission and the recording indicator come from the server. In particular
// do not announce a recording while a start request is still in flight.
func (d *desk) recordingControls(ctx context.Context, m *conference, item meeting) (obj, func(meetingState)) {
	item.Webinar = item.Webinar || m.admitted.Room.Webinar
	badge := txt("●  В эфире", 14, emerald700, true)
	toggle := button("Записать", theme.MediaRecordIcon(), nil)
	toggle.Hide()
	archive := button("Записи", theme.DownloadIcon(), func() { d.showRecordings(ctx, item) })
	archive.Hide()
	header := row(container.NewCenter(badge), toggle, archive)
	var allowed, active bool
	var status, id string
	send := func(cmd recordCommand) {
		if ctx.Err() != nil || !allowed || (cmd.action == "stop") != active || !m.recordCommand.CompareAndSwap(nil, &cmd) {
			return
		}
		toggle.Disable()
		m.wakePoll()
	}
	toggle.OnTapped = func() {
		if !allowed || ctx.Err() != nil || !active && status == "processing" {
			return
		}
		if active {
			send(recordCommand{action: "stop"})
			return
		}
		layout := widget.NewRadioGroup([]string{"Сетка", "Докладчик"}, nil)
		layout.Horizontal, layout.Required = true, true
		layout.SetSelected("Сетка")
		screen := widget.NewRadioGroup([]string{"Вместе с видео", "Отдельно"}, nil)
		screen.Horizontal, screen.Required = true, true
		screen.SetSelected("Вместе с видео")
		content := col()
		if status == "error" || status == "unavailable" {
			content.Add(sized(408, 1, wrap("Сервер не подтвердил сохранение предыдущей записи. Можно попробовать начать новую.")))
		}
		last := id
		if _, err := uuid.Parse(last); err == nil && len(last) == 36 {
			content.Add(hint("Последняя запись"))
			content.Add(border(nil, nil, nil, button("", theme.ContentCopyIcon(), func() { fyne.CurrentApp().Clipboard().SetContent(last) }), line(last, false)))
			content.Add(widget.NewSeparator())
		}
		title := "Запись встречи"
		notice := "Предупредите участников. Будут записаны конференция и отдельные дорожки микрофонов."
		if item.Webinar {
			title = "Запись вебинара"
			notice = "Предупредите участников о записи вебинара и отдельных дорожек микрофонов докладчиков."
		}
		content.Add(sized(408, 1, wrap(notice+" Запись хранится в закрытом каталоге медиасервера.")))
		content.Add(line("Видео", true))
		content.Add(layout)
		content.Add(line("Демонстрация экрана", true))
		content.Add(screen)
		panel := dialog.NewCustomConfirm(title, "Начать запись", "Отмена", content, func(ok bool) {
			if !ok {
				return
			}
			cmd := recordCommand{"start", "grid", "combined"}
			if layout.Selected == "Докладчик" {
				cmd.layout = "speaker"
			}
			if screen.Selected == "Отдельно" {
				cmd.screen = "separate"
			}
			send(cmd)
		}, d.w)
		panel.Show()
		closeOnMeetingEnd(ctx, panel)
	}
	refresh := func(s meetingState) {
		allowed, active, status, id = s.CanRecord && m.slot >= 0, s.Recording, s.RecordingStatus, s.RecordingID
		label, ink := "●  В эфире", emerald700
		if active {
			label, ink = "●  Идёт запись", rose700
			if s.RecordingAutomatic {
				label = "●  Автозапись"
			}
			if s.RecordingSpeech {
				label += " · Распознавание речи"
			}
			if s.RecordingPart > 0 {
				label += fmt.Sprintf(" · часть %d", s.RecordingPart)
			}
		}
		if badge.Text != label {
			badge.Text, badge.Color = label, ink
			badge.Refresh()
		}
		if m.slot >= 0 && roomID.MatchString(item.Room) && (allowed || item.recordingOwner(m.c)) {
			level := widget.LowImportance
			if status == "ready" {
				level = widget.HighImportance
			}
			if level != archive.Importance {
				archive.Importance = level
				archive.Refresh()
			}
			archive.Show()
		} else {
			archive.Hide()
		}
		if !allowed {
			toggle.Hide()
			header.Refresh()
			return
		}
		text, icon, level := "Записать", theme.MediaRecordIcon(), widget.LowImportance
		switch {
		case active && status == "unavailable":
			text, icon, level = "Стоп · Сбой архива", theme.MediaStopIcon(), widget.DangerImportance
		case active:
			text, icon, level = "Стоп", theme.MediaStopIcon(), widget.DangerImportance
		case status == "processing":
			text = "Обработка"
		case status == "unavailable":
			text, level = "Сбой архива", widget.DangerImportance
		case status == "error":
			text, level = "Ошибка записи", widget.DangerImportance
		}
		if toggle.Text != text {
			toggle.Importance = level
			toggle.SetIcon(icon)
			toggle.SetText(text)
		}
		if m.recordCommand.Load() != nil || !active && status == "processing" {
			toggle.Disable()
		} else {
			toggle.Enable()
		}
		toggle.Show()
		header.Refresh()
	}
	return header, refresh
}
