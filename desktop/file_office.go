package main

import (
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path"
	"runtime"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type officeApp struct{ name, scheme string }

func editorFor(name string) officeApp {
	switch strings.ToLower(path.Ext(name)) {
	case ".docx", ".doc", ".odt", ".rtf", ".docm":
		return officeApp{"Word", "ms-word"}
	case ".xlsx", ".xls", ".xlsb", ".ods", ".xlsm", ".csv":
		return officeApp{"Excel", "ms-excel"}
	case ".pptx", ".ppt", ".odp", ".pptm":
		return officeApp{"PowerPoint", "ms-powerpoint"}
	}
	return officeApp{}
}

func (app officeApp) uri(dav string, write bool) *url.URL {
	mode := "ofv"
	if write {
		mode = "ofe"
	}
	return &url.URL{Scheme: app.scheme, Opaque: mode + "|u|" + dav}
}
func (app officeApp) open(dav string, write bool) error {
	if runtime.GOOS == "linux" {
		mode := "--view"
		if write {
			mode = "--edit"
		}
		cmd := exec.Command("libreoffice", mode, "davs://"+strings.TrimPrefix(dav, "https://"))
		if err := cmd.Start(); err != nil {
			return errors.New("LibreOffice не найден. Скопируйте адрес WebDAV для другого редактора.")
		}
		go cmd.Wait()
		return nil
	}
	if err := fyne.CurrentApp().OpenURL(app.uri(dav, write)); err != nil {
		return errors.New("Проверьте установку " + app.name + " или скопируйте адрес WebDAV")
	}
	return nil
}

func davURL(origin string, f filePlace, name, ownerEmail string) (string, error) {
	base, err := normalize(origin)
	if err != nil || !strings.HasPrefix(base, "https://") || !validCloudPath(name) || strings.ContainsAny(name, "|\t") {
		return "", errors.New("Для WebDAV нужен адрес сервера HTTPS и корректный путь")
	}
	prefix := "/dav/files/"
	if f.owner != "" {
		if f.root != "" {
			owner, err := emailAddress(ownerEmail)
			if err != nil || strings.ContainsAny(owner, "/\\|") || (name != f.root && !strings.HasPrefix(name, f.root+"/")) {
				return "", errors.New("Не удалось определить владельца общей папки")
			}
			prefix = "/dav/shared/" + owner + "/"
		} else {
			if recordPath(f.owner) == "_invalid_" {
				return "", errors.New("Неизвестное пространство")
			}
			prefix = "/dav/spaces/" + f.owner + "/"
		}
	}
	u, _ := url.Parse(base)
	u.Path = prefix + name
	return u.String(), nil
}

// In shared-with-me, access.email identifies the grantee, not the owner.
// Resolve the exact owner/path through the authenticated file index.
func (c *client) sharedOwner(f filePlace, name string) (string, error) {
	q := url.Values{"mode": {"name"}, "scope": {"accessible"}, "q": {path.Base(name)}}
	for page := 1; page <= 10; page++ {
		q.Set("page", strconv.Itoa(page))
		result, err := live[struct {
			Total   int
			Entries []struct {
				Path  string
				Owner string `json:"owner_id"`
				Email string `json:"owner_email"`
				Space bool
			}
		}](c, filesAPI+"/library/search?"+q.Encode())
		if err != nil {
			return "", err
		}
		for _, item := range result.Entries {
			if !item.Space && item.Owner == f.owner && item.Path == name && item.Email != "" {
				return item.Email, nil
			}
		}
		if page*50 >= result.Total {
			break
		}
	}
	return "", errors.New("Не удалось проверить владельца документа")
}
func (c *client) officeLink(f filePlace, name string, opening bool) (string, error) {
	var owner string
	var err error
	if f.root != "" && f.owner != "" {
		owner, err = c.sharedOwner(f, name)
		if err != nil {
			return "", err
		}
	}
	dav, err := davURL(c.Origin, f, name, owner)
	if err != nil {
		return "", err
	}
	if opening && os.Getenv("TAYGA_KES_ADAPTER") != "" {
		data, e := c.authorized("GET", f.endpoint("/content", name), nil)
		if e != nil {
			return "", e
		}
		if e = scan(c.ctx, fileData{path.Base(name), data}); e != nil {
			return "", e
		}
	}
	return dav, nil
}
func (p *filePage) office(f filePlace, card fileCard, copyOnly bool) {
	app := editorFor(card.Path)
	writable := f.write() && (card.Effective == "owner" || card.Effective == "write" || card.Effective == "manage")
	run := func() {
		work(p.d, func() (string, error) { return p.c.officeLink(f, card.Path, !copyOnly) }, func(dav string) {
			if copyOnly {
				fyne.CurrentApp().Clipboard().SetContent(dav)
				p.d.notice("Адрес WebDAV скопирован")
				return
			}
			if err := app.open(dav, writable); err != nil {
				p.d.fail(err)
				return
			}
			p.d.notice("После сохранения в редакторе обновите список файлов")
		}, nil)
	}
	if copyOnly {
		run()
		return
	}
	detail := "Доступ только для чтения."
	if writable {
		detail = "Обычное сохранение в редакторе обновляет оригинал на сервере. Проверьте, что файл открыт для изменения."
	}
	label := app.name
	if runtime.GOOS == "linux" {
		label = "LibreOffice"
	}
	dialog.ShowCustomConfirm("Открыть в "+label+"?", "Открыть", "Отмена", sized(410, 1, col(line(path.Base(card.Path), true), wrap(detail), wrap("Редактор получит адрес WebDAV и может запросить вход в Тайгу. Пароль и токен в ссылку не включаются."))), func(ok bool) {
		if ok {
			run()
		}
	}, p.d.w)
}

func (p *filePage) documentActions(f filePlace, card fileCard) obj {
	actions := col()
	if app := editorFor(card.Path); app.name != "" {
		label := app.name
		if runtime.GOOS == "linux" {
			label = "LibreOffice"
		}
		if f.write() && (card.Effective == "owner" || card.Effective == "write" || card.Effective == "manage") && canEditCopy(card.Path) {
			actions.Add(p.copyActions(f, card, app))
		}
		actions.Add(button("Открыть в "+label+" по WebDAV", theme.DocumentCreateIcon(), func() { p.office(f, card, false) }))
	}
	actions.Add(button("Скопировать ссылку WebDAV", theme.ContentCopyIcon(), func() { p.office(f, card, true) }))
	return actions
}

func (d *desk) attachmentPreview(mid, id, name string) *widget.Button {
	if d.c == nil || d.c.offline || !canPreview(name) {
		return nil
	}
	return button("Просмотр", theme.VisibilityIcon(), func() { d.preview(name, mailMessages+recordPath(mid)+"/attachments/"+recordPath(id)) })
}
