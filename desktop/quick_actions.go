package main

import (
	"fmt"
	"net/url"
	"sort"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/widget"
)

type menuSurface struct {
	widget.BaseWidget
	body obj
	show func(fyne.Position)
}

func (s *menuSurface) CreateRenderer() fyne.WidgetRenderer { return widget.NewSimpleRenderer(s.body) }
func (s *menuSurface) TappedSecondary(e *fyne.PointEvent)  { s.show(e.AbsolutePosition) }
func contextSurface(body obj, show func(fyne.Position)) obj {
	s := &menuSurface{body: body, show: show}
	s.ExtendBaseWidget(s)
	return s
}
func (d *desk) popup(pos fyne.Position, items ...*fyne.MenuItem) {
	widget.ShowPopUpMenuAtPosition(fyne.NewMenu("", items...), d.w.Canvas(), pos)
}
func copyItem(name, value string) *fyne.MenuItem {
	return fyne.NewMenuItem(name, func() { fyne.CurrentApp().Clipboard().SetContent(value) })
}

// The desktop driver targets the innermost widget that handles either
// mouse button. Forward primary clicks to the list even when the row
// supplies its own secondary menu. Rebind the index on every row reuse.
type listClicks struct {
	list  *widget.List
	index int
	menu  func(fyne.Position)
}

func (r *listClicks) Tapped(*fyne.PointEvent) {
	if r.list == nil {
		return
	}
	list, i := r.list, r.index
	if c := fyne.CurrentApp().Driver().CanvasForObject(list); c != nil {
		c.Focus(list)
	}
	list.Select(i)
}

func (r *listClicks) TappedSecondary(e *fyne.PointEvent) {
	if r.menu != nil {
		r.menu(e.AbsolutePosition)
	}
}
func clickableList(length func() int, create func() obj, update func(int, obj)) *widget.List {
	list := widget.NewList(length, create, nil)
	list.UpdateItem = func(i int, o obj) {
		r := o.(interface{ clicks() *listClicks }).clicks()
		*r = listClicks{list: list, index: i}
		update(i, o)
	}
	return list
}
func (r *listClicks) clicks() *listClicks { return r }

type reaction struct {
	User  string `json:"user_id"`
	Emoji string `json:"emoji_name"`
}

func (p post) rootID() string { return first(p.Root, p.ID) }
func (p post) hasReaction(me, emoji string) bool {
	for _, r := range p.Metadata.Reactions {
		if r.User == me && r.Emoji == emoji {
			return true
		}
	}
	return false
}

var reactionNames = map[string]string{"+1": "Нравится", "heart": "Сердце", "tada": "Ура", "eyes": "Смотрю", "white_check_mark": "Готово"}

func (p post) reactions() string {
	counts := map[string]int{}
	for _, r := range p.Metadata.Reactions {
		counts[r.Emoji]++
	}
	labels := []string{}
	for e, n := range counts {
		labels = append(labels, fmt.Sprintf("%s · %d", first(reactionNames[e], e), n))
	}
	sort.Strings(labels)
	return strings.Join(labels, "     ")
}
func (c *client) react(p post, me, emoji string) error {
	if p.hasReaction(me, emoji) {
		return c.call("DELETE", mm+"users/"+url.PathEscape(me)+"/posts/"+url.PathEscape(p.ID)+"/reactions/"+url.PathEscape(emoji), nil, nil)
	}
	return c.call("POST", mm+"reactions", map[string]string{"post_id": p.ID, "user_id": me, "emoji_name": emoji}, nil)
}
func (c *client) follow(p post, team string, on bool) error {
	method := "DELETE"
	if on {
		method = "PUT"
	}
	return c.call(method, mm+"users/me/teams/"+url.PathEscape(team)+"/threads/"+url.PathEscape(p.rootID())+"/following", nil, nil)
}
func (d *desk) postMenu(pos fyne.Position, p post, me, team string, reply func(), reload func()) {
	c, rev := d.c, d.request
	copyText := copyItem("Копировать сообщение", p.Message)
	if c.offline {
		d.popup(pos, copyText)
		return
	}
	run := func(job func() error, label string) func() {
		return func() {
			if rev != d.request {
				return
			}
			work(d, func() (string, error) { return label, job() }, func(s string) {
				if rev == d.request {
					d.notice(s)
					reload()
				}
			}, func(err error) {
				if rev == d.request {
					d.fail(err)
				}
			})
		}
	}
	reactions := fyne.NewMenuItem("Реакция", nil)
	var options []*fyne.MenuItem
	for _, e := range []string{"+1", "heart", "tada", "eyes", "white_check_mark"} {
		label := reactionNames[e]
		if p.hasReaction(me, e) {
			label = "Убрать · " + label
		}
		options = append(options, fyne.NewMenuItem(label, run(func() error { return c.react(p, me, e) }, "Реакция обновлена")))
	}
	reactions.ChildMenu = fyne.NewMenu("", options...)
	d.popup(pos, fyne.NewMenuItem("Ответить", reply), reactions, copyText, fyne.NewMenuItemSeparator(),
		fyne.NewMenuItem("Следить за веткой", run(func() error { return c.follow(p, team, true) }, "Подписка на ветку включена")),
		fyne.NewMenuItem("Не следить за веткой", run(func() error { return c.follow(p, team, false) }, "Подписка на ветку отключена")))
}
