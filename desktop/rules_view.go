package main

import (
	"fmt"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"slices"
	"strings"
)

type rulePage struct {
	d       *desk
	before  ruleSnapshot
	rules   []mailRule
	folders []string
	busy    bool
}

func (d *desk) rules() { d.rulesFrom("") }
func (d *desk) rulesFrom(sender string) {
	d.shell("Настройки")
	c := d.c
	if c.offline {
		set(d.pane, tile(col(title("Правила почты"), wrap("Для управления правилами подключитесь к серверу."), button("К настройкам", theme.NavigateBackIcon(), d.settings))))
		return
	}
	set(d.pane, tile(hint("Загружаем правила…")))
	work(d, func() (*rulePage, error) {
		s, err := c.ruleState()
		if err != nil {
			return nil, err
		}
		rules, err := s.parse()
		if err != nil {
			return nil, err
		}
		p := &rulePage{d: d, before: s, rules: rules}
		var boxes folderIndex
		if c.get(api+"mail/mailboxes", &boxes) == nil {
			for _, b := range boxes.Mailboxes {
				if !b.Shared && b.Name != "" {
					p.folders = append(p.folders, b.Name)
				}
			}
		}
		return p, nil
	}, func(p *rulePage) {
		p.render()
		if sender != "" {
			p.editFrom(-1, sender)
		}
	}, func(err error) {
		set(d.pane, tile(col(title("Правила почты"), wrap(err.Error()), row(button("К настройкам", theme.NavigateBackIcon(), d.settings), button("Повторить", theme.ViewRefreshIcon(), d.rules)))))
	})
}
func (p *rulePage) render() {
	d := p.d
	header := row(button("", theme.NavigateBackIcon(), d.settings), title("Правила почты"), stretch(), button("", theme.ViewRefreshIcon(), d.rules), action("Создать правило", theme.ContentAddIcon(), func() { p.edit(-1) }))
	top := col(header, wrap("Правила применяются к новым письмам сверху вниз. Изменения сохраняются на сервере."))
	if p.before.Active != "" && p.before.Active != visualName {
		top.Add(wrap("Сейчас работает другой сценарий «" + p.before.Active + "». Эти правила неактивны."))
	} else if p.before.Script != "" && p.before.Active == "" {
		top.Add(wrap("Сценарий отключён. Сохранение активирует список."))
	}
	list := col()
	if len(p.rules) == 0 {
		list.Add(tile(col(title("Пока нет правил"), wrap("Например, можно перемещать все письма с темой «Отчёт» в рабочую папку."))))
	}
	for i, r := range p.rules {
		toggle := widget.NewCheck("", nil)
		toggle.SetChecked(r.Enabled)
		toggle.OnChanged = func(enabled bool) {
			next := slices.Clone(p.rules)
			next[i].Enabled = enabled
			p.commit(next, "")
		}
		move := func(offset int) func() {
			return func() {
				next := slices.Clone(p.rules)
				next[i], next[i+offset] = next[i+offset], next[i]
				p.commit(next, "")
			}
		}
		up := button("", theme.MoveUpIcon(), move(-1))
		if i == 0 {
			up.Disable()
		}
		down := button("", theme.MoveDownIcon(), move(1))
		if i == len(p.rules)-1 {
			down.Disable()
		}
		edit := button("", theme.DocumentCreateIcon(), func() { p.edit(i) })
		remove := button("", theme.DeleteIcon(), func() {
			p.commit(slices.Delete(slices.Clone(p.rules), i, i+1), "Удалить правило «"+r.Name+"»?")
		})
		var cond []string
		for _, c := range r.Conditions {
			cond = append(cond, ruleFields[c.Field]+" "+ruleOps[c.Op]+" «"+c.Value+"»")
		}
		sep := " и "
		if r.Match == "any" {
			sep = " или "
		}
		actionText := ruleActions[r.Action]
		if r.Action == "fileinto" {
			actionText += " «" + r.Folder + "»"
		}
		if r.Stop {
			actionText += "   ·   Остановить обработку"
		}
		note := line(actionText, false)
		note.Importance = widget.MediumImportance
		state := ""
		if !r.Enabled {
			state = "   ·   выключено"
		}
		list.Add(tile(border(nil, nil, row(toggle, txt(fmt.Sprintf("%02d", i+1), 14, slate500, true)), row(up, down, edit, remove), col(line(r.Name+state, true), wrap(strings.Join(cond, sep)), note))))
	}
	set(d.pane, border(tile(top), nil, nil, nil, container.NewVScroll(list)))
}
func (p *rulePage) commit(next []mailRule, question string) {
	if p.busy {
		return
	}
	d := p.d
	c := d.c
	page := d.page
	if p.before.Active != "" && p.before.Active != visualName {
		question += "\nСценарий «" + p.before.Active + "» будет отключён. Вместо него начнут работать эти правила."
	}
	for _, r := range next {
		if r.Enabled && r.Action == "discard" {
			question += "\nВ списке есть безвозвратное удаление писем. Применить правила?"
			break
		}
	}
	save := func(ok bool) {
		if page != d.page {
			return
		}
		if !ok {
			p.render()
			return
		}
		p.busy = true
		set(d.pane, tile(hint("Сохраняем правила…")))
		work(d, func() (ruleSnapshot, error) { return c.putRules(p.before, next) }, func(s ruleSnapshot) {
			p.busy = false
			p.before = s
			p.rules = next
			p.render()
			d.notice("Правила сохранены")
		}, func(err error) { p.busy = false; p.render(); d.fail(err) })
	}
	if question != "" {
		dialog.ShowConfirm("Изменить правила?", strings.TrimSpace(question), save, d.w)
	} else {
		save(true)
	}
}

func ruleChoice(keys []string, names map[string]string, value *string) *widget.Select {
	labels := make([]string, len(keys))
	for i, k := range keys {
		labels[i] = names[k]
	}
	s := &widget.Select{Options: labels, PlaceHolder: "Выберите"}
	s.ExtendBaseWidget(s)
	s.SetSelected(names[*value])
	s.OnChanged = func(v string) {
		if i := slices.Index(labels, v); i >= 0 {
			*value = keys[i]
		}
	}
	return s
}
func (p *rulePage) edit(index int) { p.editFrom(index, "") }
func (p *rulePage) editFrom(index int, sender string) {
	r := mailRule{Enabled: true, Match: "all", Action: "fileinto", Stop: true}
	heading := "Новое правило"
	if sender != "" {
		r.Name = "От " + sender
		r.Conditions = []ruleCondition{{Field: "From", Op: "contains", Value: sender}}
	}
	if index >= 0 {
		r = p.rules[index]
		r.Conditions = slices.Clone(r.Conditions)
		heading = "Изменить правило"
	}
	name := input("Название правила")
	name.SetText(r.Name)
	match := ruleChoice([]string{"all", "any"}, map[string]string{"all": "Все условия", "any": "Любое условие"}, &r.Match)
	conditions := col()
	var rows []*ruleCondition
	add := func(v ruleCondition) {
		rows = append(rows, &v)
		value := input("Значение")
		value.SetText(v.Value)
		value.OnChanged = func(s string) { v.Value = s }
		var view obj
		remove := button("", theme.ContentRemoveIcon(), func() {
			if len(rows) > 1 {
				rows = slices.DeleteFunc(rows, func(q *ruleCondition) bool { return q == &v })
				conditions.Remove(view)
			}
		})
		view = border(nil, nil, row(sized(160, 1, ruleChoice([]string{"From", "To", "Cc", "Subject"}, ruleFields, &v.Field)), sized(165, 1, ruleChoice([]string{"contains", "is", "not_contains"}, ruleOps, &v.Op))), remove, value)
		conditions.Add(view)
	}
	more := func() { add(ruleCondition{Field: "From", Op: "contains"}) }
	for _, v := range r.Conditions {
		add(v)
	}
	if len(rows) == 0 {
		more()
	}
	folder := widget.NewSelectEntry(p.folders)
	folder.SetPlaceHolder("Папка на сервере")
	folder.SetText(r.Folder)
	what := ruleChoice([]string{"fileinto", "keep", "discard"}, ruleActions, &r.Action)
	apply := what.OnChanged
	what.OnChanged = func(v string) {
		apply(v)
		if r.Action == "fileinto" {
			folder.Show()
		} else {
			folder.Hide()
		}
	}
	what.OnChanged(what.Selected)
	stop := widget.NewCheck("Не применять следующие правила", nil)
	stop.SetChecked(r.Stop)
	warning := wrap("")
	warning.Importance = widget.DangerImportance
	warning.Hide()
	var box dialog.Dialog
	save := action("Сохранить", theme.DocumentSaveIcon(), func() {
		r.Name = strings.TrimSpace(name.Text)
		r.Folder = strings.TrimSpace(folder.Text)
		r.Stop = stop.Checked
		r.Conditions = nil
		for _, v := range rows {
			r.Conditions = append(r.Conditions, *v)
		}
		next := slices.Clone(p.rules)
		if index < 0 {
			next = append(next, r)
		} else {
			next[index] = r
		}
		if _, err := ruleScript(next); err != nil {
			warning.SetText(err.Error())
			warning.Show()
			return
		}
		box.Hide()
		p.commit(next, "")
	})
	content := col(name, row(sized(200, 1, match), stretch(), button("Условие", theme.ContentAddIcon(), more)), sized(600, 132, container.NewVScroll(conditions)), widget.NewSeparator(), border(nil, nil, sized(236, 1, what), nil, folder), stop, warning, save)
	box = dialog.NewCustom(heading, "Отмена", content, p.d.w)
	box.Show()
	p.d.w.Canvas().Focus(name)
}
