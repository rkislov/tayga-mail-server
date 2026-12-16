package main

import (
	"errors"
	"fmt"
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"strconv"
	"strings"
	"time"
)

const eventTime = "02.01.2006 15:04"

func eventInterval(start, end string, allDay bool) (time.Time, time.Time, error) {
	a, e := time.ParseInLocation(eventTime, start, time.Local)
	b, err := time.ParseInLocation(eventTime, end, time.Local)
	if e != nil || err != nil {
		return a, b, errors.New("Укажите дату и время в формате ДД.ММ.ГГГГ ЧЧ:ММ")
	}
	if allDay {
		a = time.Date(a.Year(), a.Month(), a.Day(), 0, 0, 0, 0, time.UTC)
		b = time.Date(b.Year(), b.Month(), b.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)
	}
	if !b.After(a) {
		return a, b, errors.New("Окончание должно быть позже начала")
	}
	return a, b, nil
}
func guestList(raw string, previous []calGuest) ([]calGuest, error) {
	var guests []calGuest
	for _, s := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' || r == '\n' }) {
		email, e := emailAddress(s)
		if e != nil {
			return nil, e
		}
		g := calGuest{Email: email}
		for _, old := range previous {
			if strings.EqualFold(old.Email, email) {
				g = old
				break
			}
		}
		guests = append(guests, g)
	}
	return guests, nil
}
func (p *calendarPage) editEvent(e calEvent) {
	fresh := e.ID == ""
	var choices []calendarInfo
	var names []string
	selected := 0
	for _, cal := range p.calendars {
		if !cal.Writable || !fresh && cal.ID != e.Calendar.ID {
			continue
		}
		if p.visible[cal.ID] && (cal.Default || !p.visible[choicesID(choices, selected)]) {
			selected = len(names)
		}
		choices = append(choices, cal)
		names = append(names, fmt.Sprintf("%d · %s", len(names)+1, cal.label()))
	}
	if len(choices) == 0 {
		p.d.fail(errors.New("Нет календарей с правами на запись"))
		return
	}
	calendar := choice(names...)
	calendar.SetSelectedIndex(selected)
	summary, location, who := input("Название события"), input("Место"), input("Адреса участников через запятую")
	desc := widget.NewMultiLineEntry()
	desc.SetPlaceHolder("Описание")
	desc.SetMinRowsVisible(2)
	desc.Wrapping = fyne.TextWrapWord
	summary.SetText(e.Summary)
	location.SetText(e.Location)
	geo := input("")
	geo.SetText(e.Geo)
	placeEditor := p.locationEditor(location, geo)
	desc.SetText(e.Description)
	var addresses []string
	for _, a := range e.Attendees {
		addresses = append(addresses, a.Email)
	}
	who.SetText(strings.Join(addresses, ", "))
	start, end := input("Начало"), input("Окончание")
	if fresh {
		e.Start = p.date.AddDate(0, 0, 0).Add(10 * time.Hour)
		e.End = e.Start.Add(time.Hour)
	}
	start.SetText(e.Start.Format(eventTime))
	last := e.End
	if e.AllDay {
		last = last.AddDate(0, 0, -1)
	}
	end.SetText(last.Format(eventTime))
	day := widget.NewCheck("Весь день", nil)
	day.SetChecked(e.AllDay)
	video := widget.NewCheck("Создать видеовстречу Тайги", nil)
	repeat := choice("Без повтора", "Каждый день", "Каждую неделю", "Каждый месяц", "Каждый год")
	count := input("Количество")
	count.SetText("10")
	count.Disable()
	repeat.OnChanged = func(string) {
		if repeat.SelectedIndex() > 0 {
			count.Enable()
		} else {
			count.Disable()
		}
	}
	validate := func() (time.Time, time.Time, []calGuest, bool) {
		a, b, err := eventInterval(start.Text, end.Text, day.Checked)
		if err != nil {
			p.d.fail(err)
			return a, b, nil, false
		}
		guests, err := guestList(who.Text, e.Attendees)
		if err != nil {
			p.d.fail(err)
			return a, b, nil, false
		}
		return a, b, guests, true
	}
	busy := button("Занятость", theme.CalendarIcon(), func() {
		a, b, guests, ok := validate()
		if !ok {
			return
		}
		addresses := []string{}
		for _, g := range guests {
			addresses = append(addresses, g.Email)
		}
		if len(addresses) == 0 {
			addresses = append(addresses, p.d.me.Email)
		}
		query := calendarQuery(a, b)
		query.Set("emails", strings.Join(addresses, ","))
		work(p.d, func() (string, error) {
			data, err := live[struct {
				Users []struct {
					Email, Available string
					Busy             []struct{ Start, End time.Time }
				}
			}](p.c, calAPI+"freebusy?"+query.Encode())
			var lines []string
			for _, u := range data.Users {
				state := "Свободно"
				if u.Available != "local" {
					state = "Нет данных"
				} else if len(u.Busy) > 0 {
					state = "Занято"
				}
				lines = append(lines, u.Email+" · "+state)
				for _, slot := range u.Busy {
					lines = append(lines, slot.Start.Local().Format(eventTime)+" – "+slot.End.Local().Format(eventTime))
				}
			}
			return strings.Join(lines, "\n"), err
		}, func(s string) {
			dialog.ShowCustom("Занятость", "Закрыть", sized(390, 215, container.NewVScroll(wrap(s))), p.d.w)
		}, nil)
	})
	form := col(calendar, summary, muted("Начало и конец · местное время · даты включительно"), container.NewGridWithColumns(2, start, end), day, placeEditor, border(nil, nil, nil, busy, who), desc)
	label := "Изменить событие"
	if fresh {
		label = "Новое событие"
		form.Add(video)
		form.Add(border(nil, nil, nil, sized(110, 1, count), repeat))
	}
	if e.Recurrence != "" {
		label = "Изменить один повтор"
		who.Disable()
		day.Disable()
	}
	p.d.editor(label, "Сохранить", sized(435, 416, container.NewVScroll(form)), func(close func()) {
		a, b, guests, ok := validate()
		if !ok {
			return
		}
		name := strings.TrimSpace(summary.Text)
		if name == "" {
			p.d.fail(errors.New("Укажите название"))
			return
		}
		coordinates := strings.TrimSpace(geo.Text)
		if coordinates != "" {
			m, valid := parsePoint(coordinates)
			if !valid {
				p.d.fail(errors.New("Проверьте широту от −90 до 90 и долготу от −180 до 180"))
				return
			}
			if coordinates != e.Geo {
				coordinates = m.geo()
			}
		} else if m, valid := parsePoint(location.Text); valid {
			coordinates = m.geo()
		}
		cal := choices[calendar.SelectedIndex()]
		data := map[string]any{"summary": name, "start": a.Format(time.RFC3339), "end": b.Format(time.RFC3339), "location": location.Text, "geo": coordinates, "description": desc.Text}
		endpoint, method := cal.endpoint()+"/events", "POST"
		if e.Recurrence != "" {
			endpoint = calAPI + "events/" + recordPath(e.Object) + "/occurrences"
			data["recurrence_id"] = e.Recurrence
			data["action"] = "update"
			data["etag"] = e.ETag
		} else {
			data["all_day"] = day.Checked
			data["attendees"] = guests
			data["create_video_meeting"] = video.Checked
			if !fresh {
				data["id"] = e.ID
				data["etag"] = e.ETag
				method = "PUT"
			}
			if i := repeat.SelectedIndex(); i > 0 {
				n, err := strconv.Atoi(count.Text)
				if err != nil || n < 1 || n > 1000 {
					p.d.fail(errors.New("Количество повторов от 1 до 1000"))
					return
				}
				data["recurrence"] = map[string]any{"frequency": []string{"", "DAILY", "WEEKLY", "MONTHLY", "YEARLY"}[i], "interval": 1, "count": n}
			}
		}
		save := func() error { return p.c.call(method, endpoint, data, nil) }
		done := func() { close(); p.visible[cal.ID] = true; p.date = midnight(a.Local()); p.renderSide(); p.refresh() }
		if len(guests)+len(e.Attendees) > 0 || cal.Shared {
			p.d.confirmChange("Сохранить событие?", name+" · "+cal.label()+"\n"+who.Text+"\nУчастники могут получить приглашение или обновление.", save, done)
		} else {
			p.d.change(save, done)
		}
	})
}
func choicesID(list []calendarInfo, i int) string {
	if i < len(list) {
		return list[i].ID
	}
	return ""
}

type calendarInvite struct {
	ID, Summary, ETag    string
	Attendee             string `json:"attendee_email"`
	Reply                bool   `json:"can_reply"`
	Recurring, Delegated bool
	Start                time.Time
	Organizer            calGuest
}

func (p *calendarPage) invites() {
	readPane(p.d, p.body, func() (struct{ Invites []calendarInvite }, error) {
		return live[struct{ Invites []calendarInvite }](p.c, calAPI+"invites")
	}, func(data struct{ Invites []calendarInvite }) {
		body := col(p.back("Приглашения"))
		if len(data.Invites) == 0 {
			body.Add(muted("Нет новых приглашений"))
		}
		for _, item := range data.Invites {
			event := col(line(item.Summary, true), wrap(item.Start.Local().Format(eventTime)+" · "+item.Organizer.Email), wrap("Ответ от "+item.Attendee))
			if item.Reply {
				choices := row()
				for _, opt := range [][2]string{{"Принять", "accept"}, {"Возможно", "tentative"}, {"Отклонить", "decline"}} {
					choices.Add(button(opt[0], nil, func() {
						note := item.Summary + "\n" + item.Attendee + " · " + opt[0]
						if item.Recurring {
							note += " · вся серия"
						}
						p.d.confirmChange("Отправить ответ организатору?", note, func() error {
							return p.c.call("POST", calAPI+"invites/"+recordPath(item.ID)+"/reply", map[string]string{"action": opt[1], "etag": item.ETag}, nil)
						}, p.invites)
					}))
				}
				event.Add(choices)
			}
			body.Add(tile(event))
		}
		set(p.body, container.NewVScroll(body))
	})
}
