package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type productEntry struct {
	ID, Title, Description, Type string
	Checklists                   []struct {
		Title string
		Items []struct{ Title, Description string }
	}
}
type productPage struct {
	d                          *desk
	c                          *client
	kind, name, base, team, me string
	list, detail               *fyne.Container
}
type productSpec struct {
	ID, URL string
	User    string `json:"user_id"`
}

var productRoot = regexp.MustCompile(`^/mm/[a-z0-9]{26}/(boards|playbooks)$`)

func (c *client) productScope(kind string) (productPage, error) {
	catalog, e := live[[]productSpec](c, mm+"tms/products")
	if e != nil {
		return productPage{}, e
	}
	for _, item := range catalog {
		if item.ID != kind || !productRoot.MatchString(item.URL) || !strings.HasSuffix(item.URL, "/"+kind) {
			continue
		}
		prefix := strings.TrimSuffix(item.URL, "/"+kind)
		teams, e := live[[]struct{ ID string }](c, mm+"users/me/teams")
		if e != nil {
			return productPage{}, e
		}
		if len(teams) == 0 || !chatUserID.MatchString(teams[0].ID) {
			return productPage{}, errors.New("Нет доступной команды")
		}
		base := prefix + "/plugins/focalboard/api/v2"
		if kind == "playbooks" {
			base = prefix + "/plugins/playbooks/api/v0"
		}
		return productPage{c: c, base: base, team: teams[0].ID, kind: kind, me: item.User}, nil
	}
	return productPage{}, errors.New("Модуль недоступен для этой учётной записи. Проверьте подключение модуля в настройках домена.")
}
func (d *desk) products(kind string) {
	name := map[string]string{"boards": "Доски", "playbooks": "Плейбуки"}[kind]
	d.shell(name)
	c := d.c
	if c.offline {
		set(d.pane, tile(wrap("Для работы с разделом подключитесь к серверу.")))
		return
	}
	area := container.NewStack()
	set(d.pane, tile(border(title(name), nil, nil, nil, area)))
	readPane(d, area, func() (productPage, error) { return c.productScope(kind) }, func(p productPage) {
		p.d = d
		p.name = name
		p.list = container.NewStack()
		p.detail = container.NewStack()
		top := row(title(name), stretch(), button("", theme.ContentAddIcon(), p.create), button("", theme.ViewRefreshIcon(), p.refresh))
		set(d.pane, d.split(kind, .34, tile(sized(214, 1, border(top, nil, nil, nil, p.list))), tile(p.detail)))
		p.refresh()
	})
}
func (p *productPage) entries() ([]productEntry, error) {
	if p.kind == "boards" {
		return live[[]productEntry](p.c, p.base+"/teams/"+p.team+"/boards")
	}
	var output []productEntry
	for page := 0; page < 100; page++ {
		data, e := live[struct {
			Items   []productEntry
			HasMore bool `json:"has_more"`
		}](p.c, fmt.Sprintf("%s/playbooks?team_id=%s&page=%d&per_page=50", p.base, p.team, page))
		if e != nil {
			return nil, e
		}
		output = append(output, data.Items...)
		if !data.HasMore || len(data.Items) == 0 {
			break
		}
	}
	return output, nil
}
func (p *productPage) refresh() {
	set(p.detail, container.NewCenter(hint("Выберите элемент слева")))
	readPane(p.d, p.list, p.entries, func(entries []productEntry) {
		rows := []entryRow{}
		for _, e := range entries {
			open := func() { p.open(e) }
			ic := theme.GridIcon()
			if p.kind == "playbooks" {
				ic = theme.ContentPasteIcon()
			}
			rows = append(rows, entryRow{first(e.Title, "Без названия"), first(e.Description, "Открыть"), ic, open, open, nil})
		}
		set(p.list, searchable(rows))
	})
}
func (p *productPage) open(item productEntry) {
	endpoint := p.base + "/" + p.kind + "/" + recordPath(item.ID)
	if p.kind == "boards" {
		readPane(p.d, p.detail, func() ([]productEntry, error) { return live[[]productEntry](p.c, endpoint+"/blocks") }, func(blocks []productEntry) {
			body := col(line(item.Title, true), wrap(item.Description), widget.NewSeparator())
			body.Add(option("Добавить карточку", theme.ContentAddIcon(), func() {
				t := input("Название карточки")
				p.d.editor("Новая карточка", "Создать", t, func(close func()) {
					if strings.TrimSpace(t.Text) == "" {
						return
					}
					now := time.Now().UnixMilli()
					data := []map[string]any{{"id": productID("c"), "boardId": item.ID, "parentId": item.ID, "type": "card", "title": t.Text, "schema": 1, "createAt": now, "updateAt": now, "fields": map[string]any{"properties": map[string]string{}}}}
					p.d.change(func() error { return p.c.call("POST", endpoint+"/blocks", data, nil) }, func() { close(); p.open(item) })
				})
			}))
			for _, b := range blocks {
				if b.Type == "card" {
					body.Add(tile(wrap(first(b.Title, "Без названия"))))
				}
			}
			set(p.detail, container.NewVScroll(body))
		})
		return
	}
	readPane(p.d, p.detail, func() (productEntry, error) { return live[productEntry](p.c, endpoint) }, func(e productEntry) {
		body := col(line(e.Title, true), wrap(e.Description))
		for _, cl := range e.Checklists {
			body.Add(widget.NewSeparator())
			body.Add(line(cl.Title, true))
			for i, t := range cl.Items {
				body.Add(wrap(fmt.Sprintf("%d. %s", i+1, t.Title)))
				if t.Description != "" {
					body.Add(wrap(t.Description))
				}
			}
		}
		body.Add(action("Запустить", theme.MediaPlayIcon(), func() {
			name := input("Название запуска")
			name.SetText(e.Title)
			p.d.editor("Запуск плейбука", "Далее", name, func(close func()) {
				data := map[string]string{"team_id": p.team, "owner_user_id": p.me, "playbook_id": item.ID, "name": strings.TrimSpace(name.Text)}
				p.d.confirmChange("Запустить плейбук?", name.Text+"\nСервер может создать канал и уведомить участников.", func() error { return p.c.call("POST", p.base+"/runs", data, nil) }, func() { close(); p.d.notice("Плейбук запущен") })
			})
		}))
		set(p.detail, container.NewVScroll(body))
	})
}
func productID(prefix string) string {
	var b [26]byte
	rand.Read(b[:])
	for i, v := range b {
		b[i] = "abcdefghijklmnopqrstuvwxyz234567"[v&31]
	}
	return prefix + string(b[:])
}
func (p *productPage) create() {
	titleField, desc := input("Название"), input("Описание")
	items := widget.NewMultiLineEntry()
	items.SetPlaceHolder("По одной задаче на строку")
	items.SetMinRowsVisible(4)
	form := col(titleField, desc)
	if p.kind == "playbooks" {
		form.Add(items)
	}
	p.d.editor(p.name, "Создать", form, func(close func()) {
		label := strings.TrimSpace(titleField.Text)
		if label == "" {
			p.d.fail(errors.New("Введите название"))
			return
		}
		endpoint := p.base + "/playbooks"
		tasks := []map[string]string{}
		for _, s := range strings.Split(items.Text, "\n") {
			if s = strings.TrimSpace(s); s != "" {
				tasks = append(tasks, map[string]string{"title": s})
			}
		}
		data := map[string]any{"team_id": p.team, "title": label, "description": desc.Text, "public": false, "reminder_timer_default_seconds": 86400, "checklists": []any{map[string]any{"title": "Задачи", "items": tasks}}}
		if p.kind == "boards" {
			endpoint = p.base + "/boards-and-blocks"
			board, status := productID("b"), productID("a")
			now := time.Now().UnixMilli()
			data = map[string]any{"boards": []any{map[string]any{"id": board, "title": label, "teamId": p.team, "description": desc.Text, "showDescription": desc.Text != "", "type": "P", "isTemplate": false, "properties": map[string]string{}, "cardProperties": []any{map[string]any{"id": status, "name": "Статус", "type": "select", "options": []any{}}}}}, "blocks": []any{map[string]any{"id": productID("v"), "boardId": board, "parentId": board, "schema": 1, "type": "view", "title": "Доска", "createAt": now, "updateAt": now, "fields": map[string]string{"viewType": "board", "groupById": status}}}}
		}
		p.d.change(func() error { return p.c.call("POST", endpoint, data, nil) }, func() { close(); p.refresh() })
	})
}
