package main

import (
	"errors"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
)

var mailFlagIcon = theme.NewThemedResource(fyne.NewStaticResource("mail-flag.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M4 3h10l1 2h6v11h-8l-1-2H6v8H4Z"/></svg>`)))

const mailMessages = api + "mail/messages/"

func (m message) flagged() bool {
	for _, f := range strings.Fields(m.Flags) {
		if strings.EqualFold(f, `\Flagged`) {
			return true
		}
	}
	return false
}

// The server checks the source mailbox inside its message lock. This prevents
// a stale delete from permanently removing an item already moved to Trash.
func (c *client) mailAction(m message, b mailbox, op string) error {
	if b.Shared || m.ID == "" || b.ID == "" || (op == "delete" && b.Role == "trash") {
		return errors.New("Обновите список писем")
	}
	var reply struct {
		Results []struct {
			ID    string
			OK    bool
			Error string
		}
	}
	payload := map[string]any{"action": op, "items": []map[string]string{{"id": m.ID, "mailbox_id": b.ID}}}
	if err := c.call("POST", mailMessages+"batch", payload, &reply); err != nil {
		return err
	}
	if len(reply.Results) != 1 || reply.Results[0].ID != m.ID || !reply.Results[0].OK {
		if len(reply.Results) == 1 && reply.Results[0].Error == "message_changed" {
			return errors.New("Письмо уже перемещено. Обновите папку.")
		}
		return errors.New("Сервер не подтвердил действие с письмом. Обновите папку.")
	}
	return nil
}

func menuCommand(text string, icon fyne.Resource, job func()) *fyne.MenuItem {
	item := fyne.NewMenuItem(text, job)
	item.Icon = icon
	return item
}

func (d *desk) mailItems(m message, b mailbox, boxes []mailbox, open, refresh func()) []*fyne.MenuItem {
	c := d.c
	path := mailMessages + recordPath(m.ID)
	sender := first(m.Sender, m.From)
	address, err := emailAddress(sender)
	items := []*fyne.MenuItem{menuCommand("Открыть письмо", envelopeIcon, open)}
	if !c.offline {
		draftFor := func(kind string) func() {
			return func() {
				d.request++
				rev := d.request
				work(d, func() (message, error) { var full message; err := c.get(path, &full); return full, err }, func(full message) {
					if rev != d.request {
						return
					}
					draft := messageDraft(full, kind)
					d.compose(draft)
				}, nil)
			}
		}
		responses := []*fyne.MenuItem{menuCommand("Ответить", theme.MailReplyIcon(), draftFor("reply")), menuCommand("Ответить всем", theme.MailReplyAllIcon(), draftFor("all")), menuCommand("Переслать текст", theme.MailForwardIcon(), draftFor("forward"))}
		if d.w != nil && d.w.Canvas().Size().Height < 640 {
			sub := menuCommand("Ответить или переслать", theme.MailReplyIcon(), nil)
			sub.ChildMenu = fyne.NewMenu("", responses...)
			items = append(items, sub)
		} else {
			items = append(items, responses...)
		}
		if !b.Shared {
			run := func(job func() error) func() { return func() { d.change(job, refresh) } }
			batch := func(op string) func() { return run(func() error { return c.mailAction(m, b, op) }) }
			read, op := "Пометить прочитанным", "read"
			if m.Seen {
				read, op = "Пометить непрочитанным", "unread"
			}
			flag := "Поставить флажок"
			if m.flagged() {
				flag = "Снять флажок"
			}
			items = append(items, fyne.NewMenuItemSeparator(), menuCommand(read, theme.MailComposeIcon(), batch(op)), menuCommand(flag, mailFlagIcon, run(func() error { return c.call("PATCH", path, map[string]bool{"flagged": !m.flagged()}, nil) })))
			if b.Role == "inbox" {
				snooze := menuCommand("Отложить", theme.HistoryIcon(), nil)
				later := func(tomorrow bool) func() {
					return run(func() error {
						t := time.Now()
						until := t.Add(time.Hour)
						if tomorrow {
							until = time.Date(t.Year(), t.Month(), t.Day()+1, 9, 0, 0, 0, t.Location())
						}
						return c.call("POST", path+"/snooze", map[string]time.Time{"until": until.UTC()}, nil)
					})
				}
				snooze.ChildMenu = fyne.NewMenu("", fyne.NewMenuItem("На час", later(false)), fyne.NewMenuItem("До завтра, 09:00", later(true)))
				items = append(items, snooze)
			}
			if b.Name == "Scheduled" {
				items = append(items, menuCommand("Вернуть во входящие", theme.HistoryIcon(), run(func() error { return c.call("DELETE", path+"/snooze", nil, nil) })))
			}
			if err == nil {
				items = append(items, menuCommand("Правило для отправителя…", theme.ListIcon(), func() { d.rulesFrom(address) }))
			}
			items = append(items, fyne.NewMenuItemSeparator())
			var targets []mailbox
			for _, box := range boxes {
				if box.Shared || box.ID == b.ID || box.Name == "Scheduled" || box.Role == "trash" {
					continue
				}
				targets = append(targets, box)
				if box.Role == "inbox" && b.Role == "junk" {
					items = append(items, menuCommand("Не спам · во входящие", theme.ConfirmIcon(), run(func() error { return c.moveTo(path, box) })))
				}
			}
			if len(targets) > 0 {
				items = append(items, menuCommand("Переместить в папку…", theme.FolderOpenIcon(), func() {
					d.pickMailFolder(targets, func(dst mailbox) { d.change(func() error { return c.moveTo(path, dst) }, refresh) })
				}))
			}
			if b.Role != "archive" {
				items = append(items, menuCommand("Архивировать", theme.StorageIcon(), batch("archive")))
			}
			if b.Role != "junk" {
				items = append(items, menuCommand("Переместить в спам", theme.WarningIcon(), batch("spam")))
			}
			if b.Role != "trash" {
				items = append(items, menuCommand("В корзину…", theme.DeleteIcon(), func() {
					d.confirmChange("Переместить в корзину?", first(one(m.Subject), "Без темы"), func() error { return c.mailAction(m, b, "delete") }, refresh)
				}))
			}
		}
	}
	copyMenu := menuCommand("Копировать", theme.ContentCopyIcon(), nil)
	copyMenu.ChildMenu = fyne.NewMenu("", copyItem("Тему", m.Subject), copyItem("Адрес отправителя", first(address, sender)))
	return append(items, fyne.NewMenuItemSeparator(), copyMenu)
}

func (c *client) moveTo(path string, dst mailbox) error {
	if dst.Shared || dst.ID == "" || dst.Role == "trash" {
		return errors.New("Выберите личную папку")
	}
	return c.call("POST", path+"/move", map[string]string{"mailbox_id": dst.ID}, nil)
}

func (d *desk) pickMailFolder(boxes []mailbox, pick func(mailbox)) {
	var dlg dialog.Dialog
	search := input("Найти папку")
	tree := newFolderTree(boxes, nil)
	tree.open = func(i int) { dlg.Hide(); pick(boxes[i]) }
	area := container.NewStack(tree.list)
	search.OnChanged = func(q string) {
		tree.filter(q)
		if len(tree.visible) == 0 {
			set(area, container.NewCenter(hint("Папка не найдена")))
		} else {
			set(area, tree.list)
			tree.list.ScrollToTop()
		}
	}
	dlg = dialog.NewCustom("Переместить в папку", "Отмена", col(search, sized(360, 285, area)), d.w)
	dlg.Show()
}

func messageDraft(m message, kind string) draft {
	result := replyDraft(m)
	switch kind {
	case "all":
		if len(m.ReplyAllTo)+len(m.ReplyAllCC) > 0 {
			result.To = strings.Join(append(append([]string{}, m.ReplyAllTo...), m.ReplyAllCC...), ", ")
		}
	case "forward":
		body, _, _ := mailVersions(m)
		result = draft{Subject: "Fwd: " + one(m.Subject), Text: "\n\n—— Пересланное письмо ——\nОт " + one(m.From) + "\n" + one(m.Date) + "\n\n" + body}
	}
	return result
}
