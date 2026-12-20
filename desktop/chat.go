package main

import (
	"crypto/rand"
	"errors"
	"maps"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type person struct {
	ID, Username, Nickname, Email string
	First                         string `json:"first_name"`
	Last                          string `json:"last_name"`
}

func (p person) name() string {
	return first(p.Nickname, p.First+" "+p.Last, p.Email, p.Username, "Коллега")
}

type channel struct {
	ID, Name, Type string
	Display        string `json:"display_name"`
	Last           int64  `json:"last_post_at"`
}
type post struct {
	Root     string `json:"root_id"`
	Metadata struct{ Reactions []reaction }

	ID, Message string
	Props       struct {
		Link string `json:"tms_meeting_url"`
	}
	User  string   `json:"user_id"`
	Time  int64    `json:"create_at"`
	Files []string `json:"file_ids"`
}
type chats struct {
	Team  string
	Me    person
	Rooms []channel
}

func (c *client) people(ids []string) map[string]string {
	names := map[string]string{}
	var missing []string
	for _, id := range ids {
		if id == "" || names[id] != "" {
			continue
		}
		var name string
		if e := c.vault.load(c.scope("user/"+id), &name); e != nil {
			missing = append(missing, id)
			name = "Коллега"
		}
		names[id] = name
	}
	for len(missing) > 0 && !c.offline {
		n := min(len(missing), 200)
		var users []person
		if e := c.call("POST", mm+"users/ids", missing[:n], &users); e != nil {
			break
		}
		for _, u := range users {
			names[u.ID] = u.name()
			_ = c.vault.save(c.scope("user/"+u.ID), u.name())
		}
		missing = missing[n:]
	}
	return names
}
func (c *client) chats() (chats, error) {
	var r chats
	if err := c.get(mm+"users/me", &r.Me); err != nil {
		return r, err
	}
	var teams []struct{ ID string }
	if err := c.get(mm+"users/me/teams", &teams); err != nil {
		return r, err
	}
	if len(teams) == 0 {
		return r, errors.New("Нет доступных команд")
	}
	r.Team = teams[0].ID
	if err := c.get(mm+"users/me/teams/"+url.PathEscape(teams[0].ID)+"/channels", &r.Rooms); err != nil {
		return r, err
	}
	var ids []string
	for _, room := range r.Rooms {
		if room.Type == "D" {
			ids = append(ids, strings.Split(room.Name, "__")...)
		}
	}
	people := c.people(ids)
	for i, room := range r.Rooms {
		name := first(room.Display, room.Name)
		if room.Type == "D" {
			name = "Избранное"
			for _, id := range strings.Split(room.Name, "__") {
				if id != r.Me.ID {
					name = first(people[id], "Коллега")
				}
			}
		}
		r.Rooms[i].Display = name
	}
	sort.SliceStable(r.Rooms, func(i, j int) bool { return r.Rooms[i].Last > r.Rooms[j].Last })
	return r, nil
}

type history struct {
	Posts []post
	Names map[string]string
}

// A stable final ID does not imply a stable page. A changed reply, deleted
// message or resolved author may affect older rows in the same window.
func (h history) equal(other history) bool {
	return maps.Equal(h.Names, other.Names) && slices.EqualFunc(h.Posts, other.Posts, func(a, b post) bool {
		return a.ID == b.ID && a.Root == b.Root && slices.Equal(a.Metadata.Reactions, b.Metadata.Reactions) && a.User == b.User && a.Time == b.Time && a.Message == b.Message && a.Props == b.Props && slices.Equal(a.Files, b.Files)
	})
}

func chatPollDelay(err error) time.Duration {
	var status statusError
	switch {
	case err == nil, errors.Is(err, unavailable):
		return 6 * time.Second
	case errors.Is(err, statusError(429)):
		return 30 * time.Second
	case errors.As(err, &status) && (status == 408 || status >= 500 && status < 600):
		return 12 * time.Second
	default:
		return 0
	}
}

func (c *client) history(id string) (history, error) {
	var result struct {
		Order []string
		Posts map[string]post
	}
	var h history
	path := mm + "channels/" + url.PathEscape(id) + "/posts?per_page=50&page=0"
	if e := c.get(path, &result); e != nil {
		if errors.Is(e, statusError(401)) {
			_ = c.vault.forget(c.scope(path))
		}
		return h, e
	}
	var ids []string
	for _, k := range result.Order {
		p, ok := result.Posts[k]
		if !ok {
			continue
		}
		ids = append(ids, p.User)
		h.Posts = append(h.Posts, p)
	}
	sort.SliceStable(h.Posts, func(i, j int) bool { return h.Posts[i].Time < h.Posts[j].Time })
	h.Names = c.people(ids)
	return h, nil
}
func (r channel) peerID(me string) string {
	if r.Type != "D" {
		return ""
	}
	a, b, ok := strings.Cut(r.Name, "__")
	if !ok {
		return ""
	}
	if a == me {
		return b
	}
	if b == me {
		return a
	}
	return ""
}

func (d *desk) roomPhoto(r channel, me string, size float32) obj {
	if r.Type != "D" {
		return initialBadge("#", size*.50)
	}
	return d.peerPhoto(chatPhotoPath(r.peerID(me)), r.Display, size)
}

type chatRow struct {
	listClicks
	widget.BaseWidget
	badge        *fyne.Container
	name, detail *widget.Label
}

func (r *chatRow) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(border(nil, nil, container.NewCenter(sized(38, 38, r.badge)), nil, col(r.name, r.detail)))
}
func newChatRow() *chatRow {
	r := &chatRow{badge: container.NewStack(), name: line("", true), detail: line("", false)}
	r.detail.Importance = widget.LowImportance
	r.ExtendBaseWidget(r)
	return r
}
func (d *desk) fillChatRow(row *chatRow, r channel, me string) {
	label := "Канал"
	switch r.Type {
	case "D":
		label = "Личный чат"
	case "P":
		label = "Закрытый канал"
	case "G":
		label = "Групповой чат"
	}
	row.name.SetText(r.Display)
	row.detail.SetText(label)
	set(row.badge, d.roomPhoto(r, me, 38))
}

func (d *desk) chat() {
	if !d.me.Features["mattermost"] {
		return
	}
	d.shell("Чаты")
	d.resetPhotos()
	c := d.c
	area := container.NewStack(hint("Загрузка…"))
	newDM := button("", theme.ContentAddIcon(), nil)
	newDM.Disable()
	conversation := container.NewStack(container.NewCenter(hint("Выберите диалог или канал")))
	q := input("Найти чат")
	set(d.pane, d.split("chat.rooms", .28, tile(sized(168, 1, border(col(row(title("Чаты"), stretch(), newDM, button("", theme.ViewRefreshIcon(), d.chat)), q), nil, nil, nil, area))), tile(sized(310, 1, conversation))))
	work(d, c.chats, func(ch chats) {
		var rooms []channel
		list := clickableList(func() int { return len(rooms) }, func() obj { return newChatRow() }, func(i int, o obj) {
			r, room := o.(*chatRow), rooms[i]
			d.fillChatRow(r, room, ch.Me.ID)
			r.menu = func(pos fyne.Position) {
				d.popup(pos, fyne.NewMenuItem("Открыть чат", func() { r.list.Select(i) }), copyItem("Копировать название", room.Display))
			}
		})
		q.OnChanged = func(s string) {
			s = strings.ToLower(strings.TrimSpace(s))
			list.UnselectAll()
			rooms = nil
			for _, r := range ch.Rooms {
				if strings.Contains(strings.ToLower(r.Display), s) {
					rooms = append(rooms, r)
				}
			}
			list.Refresh()
			if len(rooms) == 0 {
				set(area, hint("Чаты не найдены"))
			} else {
				set(area, list)
			}
		}
		list.OnSelected = func(i int) {
			if i >= 0 && i < len(rooms) {
				d.thread(conversation, rooms[i], ch.Me.ID, ch.Team)
			}
		}
		if !c.offline {
			newDM.OnTapped = func() {
				list.UnselectAll()
				d.newChat(conversation, ch.Me.ID, func(room channel) {
					ch.Rooms = slices.DeleteFunc(ch.Rooms, func(r channel) bool { return room.ID == r.ID })
					ch.Rooms = append([]channel{room}, ch.Rooms...)
					if q.Text != "" {
						q.SetText("")
					} else {
						q.OnChanged("")
					}
					list.Select(0)
				})
			}
			newDM.Enable()
		}
		q.OnChanged(q.Text)
	}, func(e error) { set(area, wrap(e.Error())) })
}
func (d *desk) thread(panel *fyne.Container, r channel, me, team string) {
	d.request++
	rev, page := d.request, d.page
	c := d.c
	field := input("Сообщение")
	send := action("Отправить", theme.MailSendIcon(), nil)
	feed := col()
	scroll := container.NewVScroll(feed)
	var bottom obj
	var replyID string
	quoted := container.NewStack()
	quoted.Hide()
	if !c.offline {
		bottom = col(quoted, border(nil, nil, nil, sendControl(send), field))
	}
	var call obj
	if !c.offline {
		call = button("Встреча", theme.MediaVideoIcon(), func() { d.startCall(r) })
	}
	set(panel, border(col(border(nil, nil, container.NewCenter(sized(34, 34, d.roomPhoto(r, me, 34))), call, line(r.Display, true)), widget.NewSeparator()), bottom, nil, nil, scroll))
	d.notice("")
	var last *history
	var load func()
	poll := 0
	schedule := func(err error) {
		ticket := poll
		if delay := chatPollDelay(err); delay > 0 && !c.offline && c.ctx.Err() == nil {
			time.AfterFunc(delay, func() {
				if c.ctx.Err() == nil {
					fyne.Do(func() {
						if ticket == poll {
							load()
						}
					})
				}
			})
		}
	}
	load = func() {
		if rev != d.request || page != d.page || c.ctx.Err() != nil {
			return
		}
		poll++
		ticket := poll
		work(d, func() (history, error) { return c.history(r.ID) }, func(h history) {
			if rev != d.request || ticket != poll {
				return
			}
			items := h.Posts
			if last != nil && last.equal(h) {
				d.notice("")
				schedule(nil)
				return
			}
			last = &h
			if len(items) == 0 {
				set(feed, hint("Нет сообщений"))
			} else {
				rows := make([]obj, 0, len(items))
				for _, p := range items {
					author := h.Names[p.User]
					clr := slate600
					if p.User == me {
						author = "Вы"
						clr = emerald800
					}
					text := p.Message
					if len(p.Files) > 0 {
						text += "\n[Вложение]"
					}

					name := txt(one(author), 13, clr, true)
					if len([]rune(name.Text)) > 32 {
						name.Text = string([]rune(name.Text)[:32]) + "…"
					}
					var content obj
					if room := meetingCode(p.Props.Link); room != "" && !c.offline {
						content = action("Войти во встречу", theme.MediaVideoIcon(), func() { d.join(meeting{Title: r.Display, Room: room}) })
					}
					showActions := func(pos fyne.Position) {
						d.postMenu(pos, p, me, team, func() {
							if rev != d.request || send.Disabled() {
								return
							}
							replyID = p.rootID()
							set(quoted, border(nil, nil, nil, button("", theme.CancelIcon(), func() { replyID = ""; quoted.Hide() }), line("Ответ · "+author+"   "+one(p.Message), false)))
							quoted.Show()
							d.w.Canvas().Focus(field)
						}, load)
					}
					more := button("", theme.MoreHorizontalIcon(), nil)
					more.OnTapped = func() {
						pos := fyne.CurrentApp().Driver().AbsolutePositionForObject(more)
						showActions(pos.Add(fyne.NewPos(0, more.Size().Height)))
					}
					authorLine := row(container.NewCenter(sized(28, 28, d.peerPhoto(chatPhotoPath(p.User), author, 28))), container.NewCenter(name), more)
					postBody := d.chatPost(authorLine, time.UnixMilli(p.Time).Format("02.01 15:04"), text, content)
					if p.Root != "" {
						quote := "Ответ в ветке"
						for _, root := range items {
							if root.ID == p.Root {
								quote = "↳  " + one(root.Message)
								break
							}
						}
						contextLine := line(quote, false)
						contextLine.Importance = widget.LowImportance
						postBody = col(contextLine, postBody)
					}
					if s := p.reactions(); s != "" {
						postBody = col(postBody, line(s, false))
					}
					rows = append(rows, contextSurface(postBody, showActions))
				}
				set(feed, col(rows...))
				scroll.ScrollToBottom()
				if !c.offline {
					go func() { _ = c.call("POST", mm+"channels/members/me/view", map[string]string{"channel_id": r.ID}, nil) }()
				}
			}
			d.notice("")
			schedule(nil)
		}, func(e error) {
			if rev != d.request || ticket != poll || c.ctx.Err() != nil {
				return
			}
			if chatPollDelay(e) == 0 {
				// Revoked access must also remove the visible messages and disable
				// pending compose actions. Ignore a late send completion in this room.
				d.request++
				field.Disable()
				send.Disable()
				set(panel, container.NewCenter(sized(285, 85, wrap(e.Error()))))
				d.notice("")
				return
			}
			d.notice(e.Error() + ". Повторим подключение автоматически")
			schedule(e)
		})
	}
	var pending, content string
	send.OnTapped = func() {
		text := strings.TrimSpace(field.Text)
		if text == "" || send.Disabled() || rev != d.request || c.ctx.Err() != nil {
			return
		}
		key := replyID + "\x00" + text
		if content != key {
			pending = me + ":" + rand.Text()
			content = key
		}
		data := map[string]string{"channel_id": r.ID, "message": text, "pending_post_id": pending}
		if replyID != "" {
			data["root_id"] = replyID
		}
		field.Disable()
		send.Disable()
		work(d, func() (bool, error) { return true, c.call("POST", mm+"posts", data, nil) }, func(_ bool) {
			if rev == d.request {
				d.thread(panel, r, me, team)
			}
		}, func(e error) {
			if rev == d.request {
				field.Enable()
				send.Enable()
				d.fail(e)
			}
		})
	}
	field.OnSubmitted = func(string) { send.OnTapped() }
	if !c.offline {
		d.w.Canvas().Focus(field)
	}
	load()
}
