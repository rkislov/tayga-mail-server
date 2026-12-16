package main

import (
	"errors"
	"strings"

	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type calPermission struct {
	Email, Rights string
	User          string `json:"user_id"`
}
type calDelegate struct {
	ID          string `json:"delegate_id,omitempty"`
	Email       string `json:"email"`
	ReadMail    bool   `json:"can_read"`
	ManageMail  bool   `json:"can_manage_mail"`
	SendAs      bool   `json:"can_send_as"`
	SendFor     bool   `json:"can_send_on_behalf"`
	Read        bool   `json:"can_read_calendar"`
	Manage      bool   `json:"can_manage_calendar"`
	Respond     bool   `json:"can_respond_invites"`
	EWSMail     string `json:"ews_inbox_permission,omitempty"`
	EWSCalendar string `json:"ews_calendar_permission,omitempty"`
	EWSMeetings bool   `json:"ews_receive_meetings,omitempty"`
}
type delegateList struct{ Delegates []calDelegate }

const delegateAPI = api + "mail/delegates"

func (c *client) updateCalendarDelegate(before, next calDelegate) error {
	current, err := live[delegateList](c, delegateAPI)
	if err != nil {
		return err
	}
	for _, v := range current.Delegates {
		if strings.EqualFold(v.Email, next.Email) || v.ID == before.ID && v.ID != "" {
			if v != before || !strings.EqualFold(v.Email, next.Email) {
				return statusError(409)
			}
			if !next.Read && !next.Manage && !next.Respond && !v.ReadMail && !v.ManageMail && !v.SendAs && !v.SendFor && v.EWSMail == "" && v.EWSCalendar == "" && !v.EWSMeetings {
				return c.call("DELETE", delegateAPI+"/"+recordPath(v.ID), nil, nil)
			}
			v.Read, v.Manage, v.Respond = next.Read, next.Manage, next.Respond
			return c.call("POST", delegateAPI, v, nil)
		}
	}
	if before.ID != "" {
		return statusError(409)
	}
	if !next.Read && !next.Manage && !next.Respond {
		return errors.New("Выберите права делегата")
	}
	return c.call("POST", delegateAPI, calDelegate{Email: next.Email, Read: next.Read, Manage: next.Manage, Respond: next.Respond}, nil)
}
func (p *calendarPage) editDelegate(item calDelegate) {
	email := input("Почта коллеги")
	email.SetText(item.Email)
	if item.ID != "" {
		email.Disable()
	}
	read := widget.NewCheck("Читать календари", nil)
	read.SetChecked(item.Read)
	edit := widget.NewCheck("Управлять событиями", nil)
	edit.SetChecked(item.Manage)
	respond := widget.NewCheck("Отвечать на приглашения от моего имени", nil)
	respond.SetChecked(item.Respond)
	p.d.editor("Делегирование календарей", "Далее", col(email, read, edit, respond, wrap("Эти полномочия действуют на уровне учётной записи. Почтовые права сохраняются.")), func(close func()) {
		addr, err := emailAddress(email.Text)
		if err != nil {
			p.d.fail(err)
			return
		}
		next := calDelegate{Email: addr, Read: read.Checked, Manage: edit.Checked, Respond: respond.Checked}
		if item.ID == "" && !next.Read && !next.Manage && !next.Respond {
			p.d.fail(errors.New("Выберите права делегата"))
			return
		}
		p.d.confirmChange("Изменить полномочия?", addr+"\n"+next.description(), func() error { return p.c.updateCalendarDelegate(item, next) }, func() { close(); p.delegates() })
	})
}
func (v calDelegate) description() string {
	var rights []string
	if v.Read {
		rights = append(rights, "Чтение")
	}
	if v.Manage {
		rights = append(rights, "Управление событиями")
	}
	if v.Respond {
		rights = append(rights, "Ответы на приглашения")
	}
	return first(strings.Join(rights, " · "), "Без делегирования календаря")
}
func (p *calendarPage) delegates() {
	readPane(p.d, p.body, func() (delegateList, error) { return live[delegateList](p.c, delegateAPI) }, func(data delegateList) {
		body := col(p.back("Делегирование"), wrap("Здесь задаются полномочия для календарей учётной записи. Для доступа к одному календарю нажмите шестерёнку рядом с его названием."), option("Добавить делегата", theme.ContentAddIcon(), func() { p.editDelegate(calDelegate{}) }))
		for _, v := range data.Delegates {
			info := col(line(v.Email, true), wrap(v.description()))
			if v.EWSCalendar != "" {
				info.Add(wrap("Дополнительные права EWS · " + v.EWSCalendar))
			}
			buttons := row(button("Изменить", theme.DocumentCreateIcon(), func() { p.editDelegate(v) }))
			if v.Read || v.Manage || v.Respond {
				buttons.Add(button("Отозвать", theme.CancelIcon(), func() {
					p.d.confirmChange("Отозвать делегирование календарей?", v.Email+"\nОтдельные права на папки, календари и EWS сохранятся.", func() error { return p.c.updateCalendarDelegate(v, calDelegate{Email: v.Email}) }, p.delegates)
				}))
			}
			body.Add(tile(col(info, buttons)))
		}
		set(p.body, container.NewVScroll(body))
	})
}

// Leave display_name out of a description-only PATCH so a translated
// label never renames the CalDAV collection on other devices.
func (c calendarInfo) propertiesPayload(name, description string) map[string]string {
	data := map[string]string{"description": description}
	if name = strings.TrimSpace(name); c.ID == "" || name != c.label() {
		data["display_name"] = name
	}
	return data
}

func (p *calendarPage) editCalendar(cal calendarInfo) {
	name := input("Название календаря")
	if cal.ID != "" {
		name.SetText(cal.label())
	}
	desc := input("Описание")
	desc.SetText(cal.Description)
	label, method, endpoint := "Новый календарь", "POST", calAPI+"calendars"
	if cal.ID != "" {
		label, method, endpoint = "Свойства календаря", "PATCH", cal.endpoint()
	}
	p.d.editor(label, "Сохранить", col(name, desc), func(close func()) {
		if strings.TrimSpace(name.Text) == "" {
			p.d.fail(errors.New("Введите название календаря"))
			return
		}
		data := cal.propertiesPayload(name.Text, desc.Text)
		p.d.change(func() error { return p.c.call(method, endpoint, data, nil) }, func() { close(); p.load() })
	})
}
func (p *calendarPage) properties(cal calendarInfo) {
	body := col(p.back(cal.label()), wrap(cal.Description))
	if !cal.Owned {
		p.d.request++
		note := "Вам разрешено чтение"
		if cal.Writable {
			note = "Вам разрешено изменять события"
		}
		body.Add(wrap(note))
		set(p.body, container.NewVScroll(body))
		return
	}
	readPane(p.d, p.body, func() (struct{ ACL []calPermission }, error) {
		return live[struct{ ACL []calPermission }](p.c, cal.endpoint()+"/acl")
	}, func(data struct{ ACL []calPermission }) {
		body.Add(option("Изменить календарь", theme.DocumentCreateIcon(), func() { p.editCalendar(cal) }))
		if !cal.Default {
			body.Add(option("Использовать по умолчанию", theme.ConfirmIcon(), func() {
				p.d.change(func() error { return p.c.call("PUT", calAPI+"default", map[string]string{"calendar_id": cal.ID}, nil) }, p.load)
			}))
		}
		body.Add(widget.NewSeparator())
		body.Add(title("Доступ к календарю"))
		email := input("Почта коллеги")
		role := choice("Чтение", "Изменение")
		if cal.Name == "personal" {
			role.Disable()
			body.Add(wrap("Другие пользователи увидят только время занятости."))
		}
		body.Add(email)
		body.Add(border(nil, nil, nil, action("Дать доступ", theme.AccountIcon(), func() {
			address, err := emailAddress(email.Text)
			if err != nil {
				p.d.fail(err)
				return
			}
			rights := []string{"read", "write"}[role.SelectedIndex()]
			p.d.confirmChange("Изменить доступ к календарю?", cal.label()+"\n"+address+" · "+role.Selected, func() error {
				return p.c.call("PUT", cal.endpoint()+"/acl", map[string]string{"email": address, "rights": rights}, nil)
			}, func() { p.properties(cal) })
		}), role))
		for _, a := range data.ACL {
			body.Add(border(nil, nil, nil, row(button("", theme.DocumentCreateIcon(), func() {
				email.SetText(a.Email)
				role.SetSelectedIndex(0)
				if a.Rights == "write" && cal.Name != "personal" {
					role.SetSelectedIndex(1)
				}
			}), button("Отозвать", nil, func() {
				p.d.confirmChange("Отозвать доступ?", cal.label()+" · "+a.Email, func() error { return p.c.call("DELETE", cal.endpoint()+"/acl/"+recordPath(a.User), nil, nil) }, func() { p.properties(cal) })
			})), col(line(a.Email, true), muted(fileRole(a.Rights)))))
		}
		if cal.Deletable {
			body.Add(widget.NewSeparator())
			body.Add(option("Удалить календарь", theme.DeleteIcon(), func() {
				p.d.confirmChange("Удалить календарь со всеми событиями?", cal.label()+"\nЭто действие нельзя отменить.", func() error { return p.c.call("DELETE", cal.endpoint(), nil, nil) }, p.load)
			}))
		}
		set(p.body, container.NewVScroll(body))
	})
}
