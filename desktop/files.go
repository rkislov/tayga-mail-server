package main

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

const filesAPI = api + "files"

type fileUpload []byte
type fileItem struct {
	Name, Path, Email, Rights, ID, Description string
	Size                                       int64
	Mtime                                      time.Time
	Dir                                        bool   `json:"is_dir"`
	Owner                                      string `json:"owner_id"`
	Grantee                                    string `json:"grantee_id"`
	Inherited                                  bool
}
type fileShare struct {
	ID, Path, URL, Rights string
	Expires               time.Time `json:"expires_at"`
	Password              bool      `json:"password_protected"`
	Downloads             int       `json:"download_count"`
	Max                   int       `json:"max_downloads"`
	Inherited             bool
}
type fileCard struct {
	fileItem
	Manage    bool   `json:"can_manage"`
	Effective string `json:"effective_rights"`
	Access    []fileItem
	Shares    []fileShare
}
type fileResult struct {
	Entries, Access, Spaces []fileItem
	Shares                  []fileShare
}
type filePlace struct{ owner, root, folder, rights, label string }

func (f filePlace) endpoint(op, target string) string {
	q := url.Values{}
	if target != "" {
		q.Set("path", target)
	}
	if f.owner != "" {
		q.Set("owner_id", f.owner)
	}
	result := filesAPI + op
	if len(q) > 0 {
		result += "?" + q.Encode()
	}
	return result
}
func validCloudPath(name string) bool {
	return name != "" && name != "." && path.Clean(name) == name && !path.IsAbs(name) && name != ".." && !strings.HasPrefix(name, "../") && !strings.ContainsAny(name, "\\\x00\r\n") && name == strings.TrimSpace(name)
}
func (f filePlace) write() bool { return f.owner == "" || f.rights == "manage" || f.rights == "write" }
func fileRole(s string) string {
	return first(map[string]string{"read": "Чтение", "write": "Изменение", "manage": "Управление", "owner": "Владелец", "upload": "Приём файлов"}[s], s)
}
func prettySize(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d Б", n)
	}
	if n < 1<<20 {
		return fmt.Sprintf("%.1f КиБ", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f МиБ", float64(n)/(1<<20))
}

type filePage struct {
	d                          *desk
	c                          *client
	list, detail, tools, panel *fyne.Container
	place                      filePlace
	mode                       int
}

func (d *desk) files() {
	d.shell("Файлы")
	if d.c.offline {
		set(d.pane, tile(wrap("Для работы с файлами подключитесь к серверу.")))
		return
	}
	p := &filePage{d: d, c: d.c, list: container.NewStack(), detail: container.NewStack(), tools: container.NewStack()}
	p.layout()
	p.refresh()
}

var fileModes = []string{"Мои файлы", "Доступные мне", "Я поделился", "Ссылки", "Пространства"}

func (p *filePage) layout() {
	modes := choice(fileModes...)
	modes.OnChanged = func(string) { p.mode = modes.SelectedIndex(); p.place = filePlace{}; p.refresh() }
	top := col(border(nil, nil, title("Файлы"), button("", theme.ViewRefreshIcon(), p.refresh), modes), p.tools)
	p.panel = border(top, nil, nil, nil, p.list)
	left := tile(sized(300, 1, p.panel))
	set(p.d.pane, p.d.split("files.list", .48, left, tile(sized(310, 1, p.detail))))
}
func (p *filePage) refresh() {
	f := p.place
	set(p.detail, container.NewCenter(hint("Выберите файл или папку")))
	endpoint := f.endpoint("", f.folder)
	if f.owner == "" && f.folder == "" && p.mode != 0 {
		endpoint = filesAPI + []string{"", "/access?shared=1", "/access", "/shares", "/spaces"}[p.mode]
	}
	p.toolbar()
	readPane(p.d, p.list, func() (fileResult, error) { return live[fileResult](p.c, endpoint) }, p.render)
}
func (p *filePage) toolbar() {
	defer p.panel.Refresh()
	f := p.place
	if p.mode != 0 && f.owner == "" && f.folder == "" {
		set(p.tools, blank(1, 1))
		return
	}
	up := button("", theme.NavigateBackIcon(), func() {
		if f.folder == f.root {
			p.place = filePlace{}
		} else {
			p.place.folder = path.Dir(f.folder)
			if p.place.folder == "." {
				p.place.folder = ""
			}
		}
		p.refresh()
	})
	if p.mode == 0 && f.folder == "" {
		up.Disable()
	}
	actions := row()
	if f.write() {
		actions.Add(button("Папка", theme.FolderNewIcon(), func() { p.editPath(f, "") }))
		actions.Add(button("Загрузить", theme.UploadIcon(), func() { p.upload(f) }))
	}
	set(p.tools, col(border(nil, nil, up, nil, line(first(f.folder, f.label, "Мои файлы"), true)), actions))
}
func (p *filePage) render(data fileResult) {
	f := p.place
	var rows []entryRow
	sort.SliceStable(data.Entries, func(i, j int) bool { return data.Entries[i].Dir && !data.Entries[j].Dir })
	add := func(target filePlace, name, note string, dir bool) {
		if !validCloudPath(name) {
			return
		}
		pick := func() { p.card(target, name) }
		open := pick
		ic := theme.DocumentIcon()
		if !dir && canPreview(name) {
			open = func() { p.d.preview(name, target.endpoint("/content", name)) }
		}
		if dir {
			ic = theme.FolderIcon()
			open = func() { target.folder = name; p.place = target; p.refresh() }
		}
		rows = append(rows, entryRow{path.Base(name), note, ic, pick, open, func(pos fyne.Position) {
			items := []*fyne.MenuItem{fyne.NewMenuItem("Свойства и доступ", pick), fyne.NewMenuItem("Скачать", func() { p.download(target, name, dir) }), copyItem("Копировать путь", name)}
			if !dir && canPreview(name) {
				items = append([]*fyne.MenuItem{menuCommand("Просмотр", theme.VisibilityIcon(), open)}, items...)
			}
			if dir {
				items = append([]*fyne.MenuItem{fyne.NewMenuItem("Открыть папку", open)}, items...)
			}
			if target.write() && name != target.root {
				items = append(items, fyne.NewMenuItem("Переименовать или переместить", func() { p.editPath(target, name) }))
			}
			p.d.popup(pos, items...)
		}})
	}
	for _, e := range data.Entries {
		if path.Base(e.Name) != e.Name || !validCloudPath(e.Name) {
			continue
		}
		note := prettySize(e.Size)
		if e.Dir {
			note = "Папка"
		}
		add(f, path.Join(f.folder, e.Name), note+"  ·  "+e.Mtime.Local().Format("02.01.06 15:04"), e.Dir)
	}
	for _, e := range data.Access {
		target := filePlace{}
		note := e.Email + "  ·  " + fileRole(e.Rights)
		if p.mode == 1 {
			if e.Owner == "" {
				continue
			}
			target = filePlace{owner: e.Owner, root: e.Path, rights: e.Rights}
			note = fileRole(e.Rights) + "  ·  " + e.Path
		}
		add(target, e.Path, note, e.Dir)
	}
	for _, s := range data.Shares {
		show := func() {
			p.d.request++
			set(p.detail, container.NewVScroll(col(title("Ссылка"), wrap(s.Path), p.link(filePlace{}, s), button("Свойства и доступ", theme.InfoIcon(), func() { p.card(filePlace{}, s.Path) }))))
		}
		rows = append(rows, entryRow{s.Path, s.note(), theme.MailAttachmentIcon(), show, show, nil})
	}
	for _, s := range data.Spaces {
		if s.ID == "" {
			continue
		}
		enter := func() { p.place = filePlace{owner: s.ID, label: s.Name, rights: s.Rights}; p.refresh() }
		rows = append(rows, entryRow{s.Name, fileRole(s.Rights) + "  " + s.Description, theme.FolderOpenIcon(), enter, enter, nil})
	}
	set(p.list, searchable(rows))
}
func (p *filePage) card(f filePlace, name string) {
	readPane(p.d, p.detail, func() (fileCard, error) { return live[fileCard](p.c, f.endpoint("/card", name)) }, func(card fileCard) {
		if card.Path != name || f.owner != "" && card.Owner != f.owner {
			set(p.detail, wrap("Объект изменился. Обновите список."))
			return
		}
		p.showCard(f, card)
	})
}
func (p *filePage) showCard(f filePlace, card fileCard) {
	name := card.Path
	kind := prettySize(card.Size)
	buttons := row()
	if card.Dir {
		kind = "Папка"
		buttons.Add(action("Открыть", theme.FolderOpenIcon(), func() { f.folder = name; p.place = f; p.refresh() }))
	}
	if !card.Dir && canPreview(name) {
		buttons.Add(action("Просмотр", theme.VisibilityIcon(), func() { p.d.preview(name, f.endpoint("/content", name)) }))
	}
	buttons.Add(button("Скачать", theme.DownloadIcon(), func() { p.download(f, name, card.Dir) }))
	body := col(line(path.Base(name), true), wrap(name), muted(kind+"  ·  "+fileRole(card.Effective)+"  ·  "+card.Mtime.Local().Format("02.01.06 15:04")), buttons)
	if !card.Dir {
		body.Add(p.documentActions(f, card))
	}
	if f.write() && name != f.root {
		body.Add(row(button("Имя и путь", theme.DocumentCreateIcon(), func() { p.editPath(f, name) }), button("В корзину", theme.DeleteIcon(), func() {
			p.d.confirmChange("Переместить в корзину?", name, func() error { return p.c.call("DELETE", f.endpoint("", name), nil, nil) }, p.refresh)
		})))
	}
	body.Add(widget.NewSeparator())
	body.Add(title("Общий доступ"))
	if card.Manage {
		body.Add(option("Дать доступ коллеге", theme.AccountIcon(), func() { p.grant(f, name, fileItem{}) }))
		body.Add(option("Создать ссылку", theme.MailAttachmentIcon(), func() { p.createLink(f, card) }))
	}
	for _, a := range card.Access {
		note := fileRole(a.Rights)
		if a.Inherited {
			note += " · из " + a.Path
		}
		var edit obj
		if card.Manage && !a.Inherited {
			edit = row(button("", theme.DocumentCreateIcon(), func() { p.grant(f, name, a) }), button("", theme.CancelIcon(), func() {
				p.d.confirmChange("Отозвать доступ?", a.Email+" · "+name, func() error {
					return p.c.call("DELETE", f.endpoint("/access", ""), map[string]string{"path": name, "grantee_id": a.Grantee}, nil)
				}, p.refresh)
			}))
		}
		body.Add(border(nil, nil, nil, edit, col(line(a.Email, true), muted(note))))
	}
	for _, s := range card.Shares {
		body.Add(p.link(f, s))
	}
	if card.Manage && len(card.Access)+len(card.Shares) == 0 {
		body.Add(muted("Нет персональных разрешений и ссылок"))
	}
	set(p.detail, container.NewVScroll(body))
}
func (p *filePage) editPath(f filePlace, old string) {
	field := input("Название папки")
	label := "Новая папка"
	if old != "" {
		label = "Переименовать или переместить"
		field.SetText(old)
	}
	p.d.editor(label, "Сохранить", col(wrap(first(f.label, "Путь от корня хранилища")), field), func(close func()) {
		target := strings.TrimSpace(field.Text)
		op := "/move"
		data := map[string]string{"from": old, "to": target}
		if old == "" {
			if path.Base(target) != target || !validCloudPath(target) {
				p.d.fail(errors.New("Укажите название без пути"))
				return
			}
			target = path.Join(f.folder, target)
			op = "/mkdir"
			data = map[string]string{"path": target}
		}
		if !validCloudPath(target) || f.root != "" && !strings.HasPrefix(target, f.root+"/") {
			p.d.fail(errors.New("Проверьте путь внутри папки"))
			return
		}
		p.d.change(func() error { return p.c.call("POST", f.endpoint(op, ""), data, nil) }, func() { close(); p.refresh() })
	})
}
func (p *filePage) upload(f filePlace) {
	picker := dialog.NewFileOpen(func(src fyne.URIReadCloser, e error) {
		if e != nil {
			p.d.fail(e)
			return
		}
		if src == nil {
			return
		}
		name := src.URI().Name()
		if !validCloudPath(name) || path.Base(name) != name {
			src.Close()
			p.d.fail(errors.New("Недопустимое имя файла"))
			return
		}
		target := path.Join(f.folder, name)
		dialog.ShowCustomConfirm("Загрузить в Тайгу?", "Загрузить", "Отмена", sized(410, 1, wrap(target+"\nФайлы до 32 МиБ. Существующий файл не заменяется.")), func(ok bool) {
			if !ok || p.c != p.d.c {
				src.Close()
				return
			}
			p.d.change(func() error {
				defer src.Close()
				data, e := io.ReadAll(io.LimitReader(src, maxRecord+1))
				if e != nil {
					return e
				}
				if len(data) > maxRecord {
					return statusError(413)
				}
				if e = scan(p.c.ctx, fileData{name, data}); e != nil {
					return e
				}
				return p.c.call("PUT", f.endpoint("/content", target), fileUpload(data), nil)
			}, p.refresh)
		}, p.d.w)
	}, p.d.w)
	picker.Show()
}
func (p *filePage) download(f filePlace, target string, dir bool) {
	op, name := "/content", path.Base(target)
	if dir {
		op = "/archive"
		name += ".zip"
	}
	p.d.notice("Загрузка файла…")
	work(p.d, func() ([]byte, error) {
		b, e := p.c.authorized("GET", f.endpoint(op, target), nil)
		if e == nil {
			e = scan(p.c.ctx, fileData{name, b})
		}
		return b, e
	}, func(data []byte) {
		p.d.notice("")
		picker := dialog.NewFileSave(func(dst fyne.URIWriteCloser, e error) {
			if e != nil {
				p.d.fail(e)
				return
			}
			if dst == nil {
				return
			}
			p.d.change(func() error {
				n, e := dst.Write(data)
				err := dst.Close()
				if e != nil {
					return e
				}
				if n != len(data) {
					return io.ErrShortWrite
				}
				return err
			}, func() { p.d.notice("Файл сохранён") })
		}, p.d.w)
		picker.SetFileName(name)
		picker.Show()
	}, nil)
}
