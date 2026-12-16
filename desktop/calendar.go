package main

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

const calAPI = api + "calendar/"

type calendarInfo struct {
	ID, Name, Description, Color       string
	Display                            string `json:"display_name"`
	Owned, Writable, Deletable, Shared bool
	Default                            bool `json:"is_default"`
}

// Match both the DAV collection and its stock title. Shared calendars
// carry the owner's name after the title in the API response.
func (c calendarInfo) label() string {
	display := strings.TrimSpace(c.Display)
	title, owner := display, ""
	if c.Shared {
		if i := strings.Index(display, " · "); i >= 0 {
			title, owner = display[:i], display[i:]
		}
	}
	switch c.Name {
	case "personal":
		if title == "" || strings.EqualFold(title, "Personal calendar") {
			return "Личный календарь" + owner
		}
	case "work":
		if title == "" || strings.EqualFold(title, "Work calendar") {
			return "Рабочий календарь" + owner
		}
	case "default":
		if title == "" || strings.EqualFold(title, "Calendar") {
			return "Календарь" + owner
		}
	}
	return first(display, c.Name, "Календарь")
}

func (c calendarInfo) endpoint() string { return calAPI + "calendars/" + recordPath(c.ID) }

type calGuest struct {
	Email    string `json:"email"`
	Name     string `json:"name,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Partstat string `json:"partstat,omitempty"`
}
type calEvent struct {
	ID, Summary, Description, Location, Geo, ETag, Status string
	Start, End                                            time.Time
	Object                                                string `json:"object_id"`
	Recurrence                                            string `json:"recurrence_id"`
	AllDay                                                bool   `json:"all_day"`
	Busy                                                  bool   `json:"busy_only"`
	CanEdit                                               bool   `json:"occurrence_organizer"`
	Video                                                 string `json:"video_meeting_url"`
	Organizer                                             calGuest
	Attendees                                             []calGuest
	Calendar                                              calendarInfo `json:"-"`
}
type calendarPage struct {
	d          *desk
	c          *client
	date       time.Time
	mode       int
	calendars  []calendarInfo
	visible    map[string]bool
	side, body *fyne.Container
}
type agenda struct {
	Events   []calEvent
	Warnings []string
}

func midnight(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}
func calendarRange(t time.Time, mode int) (time.Time, time.Time) {
	start := midnight(t)
	switch mode {
	case 0:
		start = start.AddDate(0, 0, 1-start.Day())
		return start, start.AddDate(0, 1, 0)
	case 1:
		start = start.AddDate(0, 0, -(int(start.Weekday())+6)%7)
		return start, start.AddDate(0, 0, 7)
	default:
		return start, start.AddDate(0, 0, 1)
	}
}
func calendarQuery(from, to time.Time) url.Values {
	return url.Values{"from": {from.UTC().Format(time.RFC3339)}, "to": {to.UTC().Format(time.RFC3339)}}
}
func (c *client) agenda(list []calendarInfo, from, to time.Time) (agenda, error) {
	var result agenda
	for _, cal := range list {
		events, err := live[struct {
			Events   []calEvent
			Warnings []struct{ Error string }
		}](c, cal.endpoint()+"/events?expand=true&"+calendarQuery(from, to).Encode())
		if err != nil {
			if len(list) == 1 {
				return result, err
			}
			result.Warnings = append(result.Warnings, cal.label()+" · "+errorLabel(err))
			continue
		}
		for _, e := range events.Events {
			if e.Start.IsZero() || e.Status == "CANCELLED" {
				continue
			}
			e.Calendar = cal
			if e.AllDay {
				// Date-only events have floating dates, not instants in UTC.
				e.Start = time.Date(e.Start.Year(), e.Start.Month(), e.Start.Day(), 0, 0, 0, 0, time.Local)
				e.End = time.Date(e.End.Year(), e.End.Month(), e.End.Day(), 0, 0, 0, 0, time.Local)
			} else {
				e.Start = e.Start.Local()
				e.End = e.End.Local()
			}
			result.Events = append(result.Events, e)
		}
		if len(events.Warnings) > 0 {
			result.Warnings = append(result.Warnings, cal.label()+" · не удалось показать часть повторов")
		}
	}
	sort.SliceStable(result.Events, func(i, j int) bool { return result.Events[i].Start.Before(result.Events[j].Start) })
	return result, nil
}
func (d *desk) calendar() {
	d.shell("Календарь")
	if d.c.offline {
		set(d.pane, tile(wrap("Для работы с календарями подключитесь к серверу.")))
		return
	}
	p := &calendarPage{d: d, c: d.c, date: midnight(time.Now()), visible: map[string]bool{}, side: container.NewStack(), body: container.NewStack()}
	p.layout()
	p.load()
}
func (p *calendarPage) layout() {
	top := col(row(title("Календари"), stretch(), button("", theme.ContentAddIcon(), func() { p.editCalendar(calendarInfo{}) }), button("", theme.ViewRefreshIcon(), p.load)), action("Новое событие", theme.CalendarIcon(), func() { p.editEvent(calEvent{}) }))
	bottom := col(widget.NewSeparator(), option("Приглашения", envelopeIcon, p.invites), option("Делегирование", theme.AccountIcon(), p.delegates))
	set(p.d.pane, p.d.split("calendar", .26, tile(sized(206, 1, border(top, bottom, nil, nil, container.NewVScroll(p.side)))), tile(sized(410, 1, p.body))))
}
func (p *calendarPage) load() {
	waiting := container.NewCenter(hint("Загрузка…"))
	set(p.body, waiting)
	readPane(p.d, p.side, func() (struct{ Calendars []calendarInfo }, error) {
		return live[struct{ Calendars []calendarInfo }](p.c, calAPI+"calendars")
	}, func(data struct{ Calendars []calendarInfo }) {
		p.calendars = data.Calendars
		p.renderSide()
		if len(p.body.Objects) == 1 && p.body.Objects[0] == waiting {
			p.refresh()
		}
	})
}
func (p *calendarPage) renderSide() {
	body := col()
	for _, shared := range []bool{false, true} {
		shown := false
		for _, c := range p.calendars {
			if shared != c.Shared {
				continue
			}
			if !shown {
				label := "Мои"
				if shared {
					label = "Общие"
				}
				body.Add(muted(label))
				shown = true
			}
			if _, ok := p.visible[c.ID]; !ok {
				p.visible[c.ID] = true
			}
			check := widget.NewCheck("", nil)
			check.SetChecked(p.visible[c.ID])
			check.OnChanged = func(v bool) { p.visible[c.ID] = v; p.refresh() }
			actions := button("", theme.SettingsIcon(), func() { p.properties(c) })
			label := line(c.label(), c.Default)
			body.Add(border(nil, nil, check, actions, label))
		}
	}
	set(p.side, body)
}
func (p *calendarPage) refresh() {
	var list []calendarInfo
	for _, c := range p.calendars {
		if p.visible[c.ID] {
			list = append(list, c)
		}
	}
	from, to := calendarRange(p.date, p.mode)
	readPane(p.d, p.body, func() (agenda, error) { return p.c.agenda(list, from, to) }, p.render)
}

var months = []string{"Январь", "Февраль", "Март", "Апрель", "Май", "Июнь", "Июль", "Август", "Сентябрь", "Октябрь", "Ноябрь", "Декабрь"}

func (p *calendarPage) step(n int) {
	from, _ := calendarRange(p.date, p.mode)
	switch p.mode {
	case 0:
		p.date = from.AddDate(0, n, 0)
	case 1:
		p.date = from.AddDate(0, 0, 7*n)
	case 2:
		p.date = from.AddDate(0, 0, n)
	}
	p.refresh()
}
func (e calEvent) occurs(day time.Time) bool {
	return e.Start.Before(day.AddDate(0, 0, 1)) && (e.End.After(day) || !e.Start.Before(day))
}
func (e calEvent) when() string {
	if e.AllDay {
		return e.Start.Format("02.01.06") + " · весь день"
	}
	end := "15:04"
	if !midnight(e.End).Equal(midnight(e.Start)) {
		end = "02.01 15:04"
	}
	return e.Start.Format("02.01 15:04") + "–" + e.End.Format(end)
}
func (p *calendarPage) render(a agenda) {
	from, to := calendarRange(p.date, p.mode)
	label := fmt.Sprintf("%s %d", months[int(from.Month())-1], from.Year())
	if p.mode == 1 {
		label = from.Format("02.01") + " – " + to.AddDate(0, 0, -1).Format("02.01.2006")
	}
	if p.mode == 2 {
		label = from.Format("02.01.2006")
	}
	modes := choice("Месяц", "Неделя", "День")
	modes.SetSelectedIndex(p.mode)
	modes.OnChanged = func(string) { p.mode = modes.SelectedIndex(); p.refresh() }
	header := col(border(nil, nil, row(button("", theme.NavigateBackIcon(), func() { p.step(-1) }), button("", theme.NavigateNextIcon(), func() { p.step(1) })), row(button("Сегодня", nil, func() { p.date = midnight(time.Now()); p.refresh() }), modes), line(label, true)))
	for _, warning := range a.Warnings {
		header.Add(wrap(warning))
	}
	if p.mode == 0 {
		grid := container.NewGridWithColumns(7)
		for _, name := range []string{"Пн", "Вт", "Ср", "Чт", "Пт", "Сб", "Вс"} {
			grid.Add(container.NewCenter(hint(name)))
		}
		for i := 0; i < (int(from.Weekday())+6)%7; i++ {
			grid.Add(blank(1, 1))
		}
		for date := from; date.Before(to); date = date.AddDate(0, 0, 1) {
			day := date
			text := fmt.Sprint(date.Day())
			for _, e := range a.Events {
				if e.occurs(day) {
					text += " •"
					break
				}
			}
			b := button(text, nil, func() { p.date = day; p.render(a) })
			if day.Equal(p.date) {
				b.Importance = widget.HighImportance
			} else if day.Equal(midnight(time.Now())) {
				b.Importance = widget.MediumImportance
			}
			grid.Add(b)
		}
		header.Add(container.NewThemeOverride(grid, compactPhoneTheme{fyne.CurrentApp().Settings().Theme()}))
		header.Add(line("События · "+p.date.Format("02.01.2006"), true))
	}
	var rows []entryRow
	for _, e := range a.Events {
		if p.mode == 0 && !e.occurs(p.date) {
			continue
		}
		open := func() { p.showEvent(e) }
		rows = append(rows, entryRow{first(e.Summary, "Без названия"), e.when() + " · " + e.Calendar.label() + "  " + e.Location, theme.CalendarIcon(), open, open, func(pos fyne.Position) {
			p.d.popup(pos, fyne.NewMenuItem("Открыть", open), copyItem("Копировать название", e.Summary))
		}})
	}
	area := recordList(rows)
	if len(rows) == 0 {
		area = container.NewCenter(hint("Нет событий"))
	}
	set(p.body, border(header, nil, nil, nil, area))
}
func (p *calendarPage) back(name string) obj {
	return border(nil, nil, button("", theme.NavigateBackIcon(), p.refresh), nil, line(name, true))
}
