package main

import (
	"fmt"
	"image/color"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

var locationPin = theme.NewThemedResource(fyne.NewStaticResource("place.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path fill-rule="evenodd" d="M12 22S4 14 4 9a8 8 0 1 1 16 0c0 5-8 13-8 13Zm0-10a3 3 0 1 0 0-6 3 3 0 1 0 0 6Z"/></svg>`)))

func eventDate(t time.Time) string {
	months := [...]string{"января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября", "октября", "ноября", "декабря"}
	days := [...]string{"Воскресенье", "Понедельник", "Вторник", "Среда", "Четверг", "Пятница", "Суббота"}
	return fmt.Sprintf("%s, %d %s %d", days[t.Weekday()], t.Day(), months[t.Month()-1], t.Year())
}
func eventSchedule(e calEvent) (string, string) {
	start, end := e.Start, e.End
	day := eventDate(start)
	if e.AllDay {
		last := end.AddDate(0, 0, -1)
		if last.After(start) {
			day += " — " + eventDate(last)
		}
		return day, "Весь день"
	}
	clock := start.Format("15:04")
	if end.After(start) {
		clock += " – "
		if !midnight(end).Equal(midnight(start)) {
			clock += end.Format("02.01.2006  ")
		}
		clock += end.Format("15:04")
	}
	zone := start.Format("-07:00")
	if end.After(start) && end.Format("-07:00") != zone {
		zone += " → UTC" + end.Format("-07:00")
	}
	return day, clock + "    ·    Местное время (UTC" + zone + ")"
}
func eventBox(c color.Color, r float32, content obj) obj {
	bg := canvas.NewRectangle(c)
	bg.CornerRadius = r
	return container.NewStack(bg, content)
}
func eventHeader(e calEvent) obj {
	month := [...]string{"ЯНВ", "ФЕВ", "МАР", "АПР", "МАЙ", "ИЮН", "ИЮЛ", "АВГ", "СЕН", "ОКТ", "НОЯ", "ДЕК"}
	date, clock := eventSchedule(e)
	number := txt(e.Start.Format("2"), 26, emerald800, true)
	abbrev := txt(month[e.Start.Month()-1], 12, emerald700, true)
	stamp := eventBox(color.White, 10, sized(62, 68, container.NewCenter(mailBlock(container.NewCenter(abbrev), container.NewCenter(number)))))
	heading := wrap(first(e.Summary, "Без названия"))
	heading.TextStyle.Bold = true
	heading.SizeName = theme.SizeNameHeadingText
	schedule := wrap(clock)
	schedule.Importance = widget.HighImportance
	return eventBox(color.NRGBA{235, 249, 245, 255}, 12, pad(16, 14, border(nil, nil, container.NewCenter(pad(4, 0, stamp)), nil, mailBlock(heading, wrap(date), schedule))))
}
func attendeeStatus(code string) string {
	return first(map[string]string{"ACCEPTED": "Принято", "DECLINED": "Отклонено", "TENTATIVE": "Возможно", "DELEGATED": "Делегировано", "COMPLETED": "Выполнено", "IN-PROCESS": "В работе"}[strings.ToUpper(code)], "Нет ответа")
}
func eventPerson(a calGuest, organizer bool) obj {
	state := attendeeStatus(a.Partstat)
	var fg, bg color.Color = slate600, slate100
	if organizer {
		state = "Организатор"
	} else if state == "Принято" {
		fg, bg = emerald800, emerald100
	} else if state == "Отклонено" {
		fg, bg = color.NRGBA{153, 27, 27, 255}, color.NRGBA{254, 226, 226, 255}
	}
	badge := eventBox(bg, 12, pad(10, 4, txt(state, 12, fg, true)))
	name := first(a.Name, a.Email, "Участник")
	person := mailBlock(line(name, true))
	if a.Name != "" && a.Email != "" && a.Name != a.Email {
		person = mailBlock(line(name, true), muted(a.Email))
	}
	avatar := container.NewCenter(sized(36, 36, initialBadge(monogram(name), 14)))
	return pad(0, 3, border(nil, nil, avatar, container.NewCenter(badge), person))
}
func (p *calendarPage) showEvent(e calEvent) {
	tools := row()
	if e.Calendar.Writable && e.CanEdit && !e.Busy {
		edit, remove := "Изменить", "Удалить событие"
		if e.Recurrence != "" {
			edit = "Изменить повтор"
			remove = "Отменить этот повтор"
		}
		tools.Add(button(edit, theme.DocumentCreateIcon(), func() { p.editEvent(e) }))
		tools.Add(button("", theme.DeleteIcon(), func() {
			endpoint := calAPI + "events/" + recordPath(first(e.Object, e.ID))
			p.d.confirmChange(remove+"?", e.Summary+" · "+e.when()+"\nУчастники могут получить уведомление.", func() error {
				if e.Recurrence != "" {
					return p.c.call("POST", endpoint+"/occurrences", map[string]string{"recurrence_id": e.Recurrence, "etag": e.ETag, "action": "cancel"}, nil)
				}
				return p.c.call("DELETE", endpoint, nil, nil)
			}, p.refresh)
		}))
	}
	top := border(nil, nil, button("", theme.NavigateBackIcon(), p.refresh), tools, line(e.Calendar.label(), true))
	if e.Busy {
		e.Summary = "Занято"
	}
	body := col(eventHeader(e))
	set(p.body, border(top, nil, nil, nil, container.NewVScroll(pad(4, 0, body))))
	if e.Busy {
		return
	}
	if room := meetingCode(e.Video); room != "" {
		body.Add(row(action("Войти во встречу", theme.MediaVideoIcon(), func() { p.d.join(meeting{Title: e.Summary, Room: room}) })))
	}
	if place := strings.TrimSpace(first(e.Location, e.Geo)); place != "" {
		address := wrap(place)
		address.Selectable = true
		var show obj
		if point, ok := parsePoint(first(e.Geo, e.Location)); ok {
			show = button("Карта", locationPin, func() { p.askMap(point, nil) })
		} else if e.Location != "" {
			show = button("Найти на карте", locationPin, func() {
				p.findPlace(place, func(m calendarPlace) {
					if point, ok := parsePoint(m.Geo); ok {
						p.askMap(point, nil)
					}
				})
			})
		}
		body.Add(pad(8, 8, border(nil, nil, nil, show, mailBlock(txt("Место", 15, slate900, true), address))))
	}
	if text := strings.TrimSpace(e.Description); text != "" {
		description := wrap(text)
		description.Selectable = true
		body.Add(widget.NewSeparator())
		body.Add(pad(8, 9, col(txt("Описание", 15, slate900, true), mailBlock(description))))
	}
	if e.Organizer.Email != "" || e.Organizer.Name != "" || len(e.Attendees) > 0 {
		body.Add(widget.NewSeparator())
		people := col(txt("Участники", 15, slate900, true))
		if e.Organizer.Email != "" || e.Organizer.Name != "" {
			people.Add(eventPerson(e.Organizer, true))
		}
		for _, a := range e.Attendees {
			if a.Email != "" && strings.EqualFold(a.Email, e.Organizer.Email) {
				continue
			}
			people.Add(eventPerson(a, false))
		}
		body.Add(pad(8, 9, people))
	}
}
