package main

import (
	"fmt"
	"net/mail"
	"net/url"
	"slices"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type mailbox struct {
	OwnerID          string `json:"owner_id"`
	ID, Role, Name   string
	Owner            string `json:"owner_email"`
	Shared           bool
	Unread, Messages int
}
type message struct {
	ID, Subject, From, To, Date, Text, HTML, Snippet string
	Internal                                         string `json:"internal_date"`
	ReplyTo                                          string `json:"reply_to"`
	Sender                                           string `json:"sender_email"`
	Seen                                             bool
	Flags                                            string
	ReplyAllTo                                       []string `json:"reply_all_to"`
	ReplyAllCC                                       []string `json:"reply_all_cc"`
	Attachments                                      []struct {
		ID, Filename string
		Size         int
	}
}
type inbox struct {
	Total    int
	Messages []message
}

func (b mailbox) label() string {
	if !b.Shared && b.Name == "Scheduled" {
		return "Отложенные"
	}
	s := first(map[string]string{"inbox": "Входящие", "trash": "Корзина", "drafts": "Черновики", "sent": "Отправленные", "archive": "Архив", "junk": "Спам"}[b.Role], b.Name)
	if b.Shared {
		s = strings.TrimSuffix(s, " (shared)") + " · " + first(b.Owner, "Общая")
	}
	return s
}
func display(s string) string {
	if a, e := mail.ParseAddress(s); e == nil {
		return first(a.Name, a.Address)
	}
	return one(s)
}

type folderIndex struct {
	Mailboxes []mailbox
	Order     []string
}

func (f folderIndex) arrange(saved string) int {
	rank := map[string]int{}
	for i, id := range f.Order {
		rank[id] = i + 1
	}
	priority := func(b mailbox) int {
		if b.Shared {
			return len(rank) + 10
		}
		if b.Role == "inbox" {
			return 0
		}
		if n := rank[b.ID]; n > 0 {
			return n
		}
		n := slices.Index([]string{"sent", "drafts", "archive", "junk", "trash"}, b.Role)
		if n < 0 {
			n = 6
		}
		return len(f.Order) + 1 + n
	}
	slices.SortStableFunc(f.Mailboxes, func(a, b mailbox) int { return priority(a) - priority(b) })
	for i, b := range f.Mailboxes {
		if b.ID == saved {
			return i
		}
	}
	return 0
}

func (d *desk) mailPanel(listArea, reading *fyne.Container, folders obj, filter *widget.Entry) *widget.Label {
	name := line("Почта", true)
	name.SizeName = theme.SizeNameSubHeadingText
	top := col(border(nil, nil, nil, button("", theme.ViewRefreshIcon(), d.mail), name), filter)
	set(d.folders, border(widget.NewSeparator(), nil, nil, nil, folders))
	set(d.pane, d.split("mail.messages", .36, tile(sized(188, 1, border(top, nil, nil, nil, listArea))), tile(sized(265, 1, reading))))
	return name
}

func (d *desk) mail() { d.mailAt(0, "") }
func (d *desk) mailAt(start int, query string) {
	d.shell("Почта")
	c := d.c
	listArea, reading := container.NewStack(), container.NewStack()
	empty := func() {
		d.closeLetter()
		set(reading, container.NewCenter(col(container.NewCenter(title("Почта")), hint("Выберите письмо из списка"))))
	}
	empty()
	var boxes folderIndex
	var b *mailbox
	var folders *widget.List
	area := container.NewStack()
	filter := input("Поиск на странице")
	heading := d.mailPanel(listArea, reading, area, filter)
	var load func(int)
	load = func(offset int) {
		d.request++
		rev := d.request
		empty()
		filter.OnChanged = nil
		set(listArea, hint("Загрузка…"))
		path := fmt.Sprintf("%smail/mailboxes/%s/messages?limit=30&offset=%d", api, url.PathEscape(b.ID), offset)
		work(d, func() (inbox, error) { var result inbox; err := c.get(path, &result); return result, err }, func(data inbox) {
			if d.request != rev {
				return
			}
			if offset > 0 && len(data.Messages) == 0 && data.Total <= offset && !c.offline {
				// A concurrent deletion can remove the last page.
				load(max(0, (data.Total-1)/30*30))
				return
			}
			visible := data.Messages
			var list *widget.List
			list = mailList(func() []message { return visible }, b.Role == "sent", func(i int, pos fyne.Position) {
				if i >= 0 && i < len(visible) {
					m := visible[i]
					items := d.mailItems(m, *b, boxes.Mailboxes, func() { list.UnselectAll(); list.Select(i) }, func() { d.mailAt(offset, filter.Text) })
					d.popup(pos, items...)
				}
			})
			list.OnSelected = func(id int) {
				if id < 0 || id >= len(visible) {
					return
				}
				m := visible[id]
				d.closeLetter()
				d.request++
				req := d.request
				set(reading, container.NewCenter(hint("Загрузка письма…")))
				work(d, func() (mailDocument, error) {
					var body message
					err := c.get(api+"mail/messages/"+url.PathEscape(m.ID), &body)
					if err != nil {
						return mailDocument{}, err
					}
					return prepareMail(body), nil
				}, func(body mailDocument) {
					if d.request != req {
						return
					}
					if !c.offline {
						if !m.Seen && b.Unread > 0 {
							b.Unread--
							folders.Refresh()
						}
						for i := range data.Messages {
							if data.Messages[i].ID == m.ID {
								data.Messages[i].Seen = true
							}
						}
						for i := range visible {
							if visible[i].ID == m.ID {
								visible[i].Seen = true
							}
						}
						list.Refresh()
					}
					body.permission = newSenderPermission(body, b.Role)
					d.showMail(reading, body)
				}, func(e error) {
					if d.request == req {
						list.UnselectAll()
						set(reading, wrap(e.Error()))
					}
				})
			}
			result := container.NewStack(list)
			filter.OnChanged = func(q string) {
				d.request++
				empty()
				list.UnselectAll()
				visible = nil
				q = strings.ToLower(strings.TrimSpace(q))
				for _, m := range data.Messages {
					if strings.Contains(strings.ToLower(m.Subject+" "+m.From+" "+m.To+" "+m.Snippet), q) {
						visible = append(visible, m)
					}
				}
				list.Refresh()
				if len(visible) == 0 {
					set(result, container.NewCenter(hint("На странице нет совпадений")))
				} else {
					set(result, list)
					list.ScrollToTop()
				}
			}
			filter.OnChanged(filter.Text)
			prev := button("", theme.NavigateBackIcon(), func() { load(offset - 30) })
			next := button("", theme.NavigateNextIcon(), func() { load(offset + 30) })
			if offset == 0 {
				prev.Disable()
			}
			if offset+30 >= data.Total {
				next.Disable()
			}
			pages := row(prev, stretch(), hint(fmt.Sprintf("%d–%d из %d", offset+1, offset+len(data.Messages), data.Total)), stretch(), next)
			if len(data.Messages) == 0 {
				set(listArea, container.NewCenter(hint("В папке нет писем")))
			} else {
				set(listArea, border(nil, pages, nil, nil, result))
			}
		}, func(e error) {
			if d.request == rev {
				set(listArea, wrap(e.Error()))
			}
		})
	}
	d.notice("Загрузка папок…")
	work(d, func() (folderIndex, error) { err := c.get(api+"mail/mailboxes", &boxes); return boxes, err }, func(index folderIndex) {
		d.notice("")
		if len(index.Mailboxes) == 0 {
			set(listArea, hint("Нет доступных папок"))
			return
		}
		initial := index.arrange(d.folder)
		closed := map[string]bool{}
		key := c.scope("desktop/mail/collapsed-folders")
		if d.v != nil {
			_ = d.v.load(key, &closed)
		}
		tree := newFolderTree(index.Mailboxes, closed)
		tree.remember = func() {
			if d.v != nil {
				if err := d.v.save(key, tree.closed); err != nil {
					d.fail(err)
				}
			}
		}
		folders = tree.list
		tree.open = func(i int) {
			b = &index.Mailboxes[i]
			if b.ID != d.folder {
				start, query = 0, ""
			}
			d.folder = b.ID
			heading.SetText(tree.nodes[i].breadcrumb())
			filter.OnChanged = nil
			filter.SetText(query)
			offset := start
			start, query = 0, ""
			load(offset)
		}
		set(area, folders)
		tree.selectFolder(initial)
	}, func(err error) {
		d.notice("")
		set(listArea, col(wrap(err.Error()), button("Повторить", theme.ViewRefreshIcon(), d.mail)))
	})
}
func replyDraft(m message) draft {
	target := first(m.ReplyTo, m.Sender, m.From)
	if parsed, e := mail.ParseAddress(target); e == nil {
		target = parsed.Address
	}
	sub := one(m.Subject)
	if !strings.HasPrefix(strings.ToLower(sub), "re:") {
		sub = "Re: " + sub
	}
	return draft{To: target, Subject: sub}
}
