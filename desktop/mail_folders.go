package main

import (
	"fmt"
	"image/color"
	"slices"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// The API returns flat IMAP names. A grouping node may have no mailbox of
// its own (e.g. only a subfolder was shared). Only real nodes have an index.
type folderNode struct {
	key, name    string
	index, depth int
	parent       *folderNode
	children     []*folderNode
}

func (n *folderNode) breadcrumb() string {
	var names []string
	for ; n != nil; n = n.parent {
		names = append(names, n.name)
	}
	slices.Reverse(names)
	return strings.Join(names, " › ")
}

type folderTree struct {
	boxes                 []mailbox
	roots, nodes, visible []*folderNode
	closed                map[string]bool
	active                *folderNode
	list                  *widget.List
	open                  func(int)
	remember              func()
	query                 string
}

func (t *folderTree) build() {
	byKey := map[string]*folderNode{}
	t.nodes = make([]*folderNode, len(t.boxes))
	for i, b := range t.boxes {
		path := b.Name
		owner := "me"
		if b.Shared {
			path = strings.TrimSuffix(path, " (shared)")
			owner = "shared:" + first(b.OwnerID, b.Owner, b.ID)
		}
		path = first(path, b.Role, b.ID)
		parts := strings.Split(path, "/")
		if slices.Contains(parts, "") {
			parts = []string{path}
		}
		var parent *folderNode
		key := owner + "\x00"
		for depth, part := range parts {
			key += "/" + part
			node := byKey[key]
			if node == nil {
				label := part
				if depth == 0 && b.Shared {
					label += " · " + first(b.Owner, "Общая")
				}
				node = &folderNode{key: key, name: label, index: -1, parent: parent, depth: depth}
				if parent == nil {
					t.roots = append(t.roots, node)
				} else {
					parent.children = append(parent.children, node)
				}
				byKey[key] = node
			}
			parent = node
		}
		parent.index = i
		if parent.depth == 0 {
			parent.name = b.label()
		}
		t.nodes[i] = parent
	}
}
func (t *folderTree) rebuild() {
	t.visible = nil
	var walk func(*folderNode)
	walk = func(n *folderNode) {
		if t.query != "" {
			if n.index >= 0 && strings.Contains(strings.ToLower(n.breadcrumb()+" "+t.boxes[n.index].Name), t.query) {
				t.visible = append(t.visible, n)
			}
		} else {
			t.visible = append(t.visible, n)
			if t.closed[n.key] {
				return
			}
		}
		for _, child := range n.children {
			walk(child)
		}
	}
	for _, root := range t.roots {
		walk(root)
	}
}

// List indices change on disclosure. Keep the same mailbox and reading
// pane without re-running its network request or selecting its neighbour.
func (t *folderTree) redraw() {
	offset := t.list.GetScrollOffset()
	t.list.UnselectAll()
	t.rebuild()
	t.list.Refresh()
	if i := slices.Index(t.visible, t.active); i >= 0 {
		selectRow := t.list.OnSelected
		t.list.OnSelected = nil
		t.list.Select(i)
		t.list.OnSelected = selectRow
	}
	t.list.ScrollToOffset(offset)
}
func (t *folderTree) toggle(n *folderNode) {
	if len(n.children) == 0 || t.query != "" {
		return
	}
	if t.closed[n.key] {
		delete(t.closed, n.key)
	} else {
		t.closed[n.key] = true
	}
	t.redraw()
	if t.remember != nil {
		t.remember()
	}
}
func (t *folderTree) filter(q string) {
	t.query = strings.ToLower(strings.TrimSpace(q))
	t.redraw()
}
func (t *folderTree) selectFolder(index int) {
	n := t.nodes[index]
	if slices.Index(t.visible, n) < 0 {
		for p := n.parent; p != nil; p = p.parent {
			delete(t.closed, p.key)
		}
		t.redraw()
	}
	if i := slices.Index(t.visible, n); i >= 0 {
		t.list.Select(i)
	}
}

type folderRow struct {
	listClicks
	widget.BaseWidget
	name, count *widget.Label
	icon        *widget.Icon
	indent      *canvas.Rectangle
	arrow       *widget.Button
}

func (r *folderRow) CreateRenderer() fyne.WidgetRenderer {
	gutter := container.NewStack(blank(22, 22), r.arrow)
	return widget.NewSimpleRenderer(mailBlock(pad(2, 3, border(nil, nil, container.New(layout.NewCustomPaddedHBoxLayout(1), r.indent, gutter, r.icon), pad(4, 0, r.count), r.name))))
}
func newFolderRow() obj {
	r := &folderRow{name: line("", false), count: widget.NewLabel("0"), icon: widget.NewIcon(theme.FolderIcon()), indent: canvas.NewRectangle(color.Transparent), arrow: button("", theme.MenuExpandIcon(), nil)}
	r.ExtendBaseWidget(r)
	return r
}
func folderList(boxes []mailbox) *widget.List { return newFolderTree(boxes, nil).list }
func newFolderTree(boxes []mailbox, closed map[string]bool) *folderTree {
	if closed == nil {
		closed = map[string]bool{}
	}
	t := &folderTree{boxes: boxes, closed: closed}
	t.build()
	t.rebuild()
	t.list = clickableList(func() int { return len(t.visible) }, newFolderRow, t.update)
	t.list.HideSeparators = true
	t.list.OnSelected = func(i int) {
		if i < 0 || i >= len(t.visible) {
			return
		}
		n := t.visible[i]
		if n.index < 0 {
			t.toggle(n)
			return
		}
		t.active = n
		if t.open != nil {
			t.open(n.index)
		}
	}
	return t
}
func (t *folderTree) update(i int, o obj) {
	r, n := o.(*folderRow), t.visible[i]
	b := mailbox{}
	if n.index >= 0 {
		b = t.boxes[n.index]
	}
	name, depth := n.name, n.depth
	if t.query != "" {
		name, depth = n.breadcrumb(), 0
	}
	r.indent.SetMinSize(fyne.NewSize(float32(min(depth, 5))*14, 1))
	label := "Раскрыть"
	if len(n.children) > 0 && t.query == "" {
		r.arrow.OnTapped = func() { t.toggle(n) }
		if t.closed[n.key] {
			r.arrow.SetIcon(theme.MenuExpandIcon())
		} else {
			r.arrow.SetIcon(theme.MenuDropDownIcon())
			label = "Свернуть"
		}
		r.arrow.Show()
	} else {
		r.arrow.Hide()
		r.arrow.OnTapped = nil
	}
	r.menu = func(pos fyne.Position) {
		if c := fyne.CurrentApp().Driver().CanvasForObject(r); c != nil {
			var items []*fyne.MenuItem
			if n.index >= 0 {
				items = append(items, menuCommand("Открыть папку", theme.FolderOpenIcon(), func() { t.selectFolder(n.index) }))
			}
			if len(n.children) > 0 && t.query == "" {
				items = append(items, fyne.NewMenuItem(label, func() { t.toggle(n) }))
			}
			items = append(items, copyItem("Копировать путь", first(b.Name, n.breadcrumb())))
			widget.ShowPopUpMenuAtPosition(fyne.NewMenu("", items...), c, pos)
		}
	}
	r.name.TextStyle.Bold = b.Unread > 0
	r.name.SetText(name)
	ic := map[string]fyne.Resource{"inbox": envelopeIcon, "sent": theme.MailSendIcon(), "drafts": theme.MailComposeIcon(), "trash": theme.DeleteIcon(), "archive": theme.StorageIcon(), "junk": theme.WarningIcon()}[b.Role]
	if ic == nil {
		ic = theme.FolderIcon()
	}
	if b.Shared && depth == 0 {
		ic = theme.AccountIcon()
	}
	r.icon.SetResource(ic)
	r.count.Importance = widget.HighImportance
	if b.Unread > 0 {
		r.count.SetText(fmt.Sprint(b.Unread))
	} else {
		r.count.SetText("")
	}
	r.Refresh()
}
