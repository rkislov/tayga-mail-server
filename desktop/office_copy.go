package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
)

// The version must come from the very GET that returned the document.
// Normal uploads still use If-None-Match and cannot replace a file.
type officeTransfer struct {
	data       []byte
	match, tag string
}

func validOfficeTag(s string) bool {
	return len(s) > 2 && len(s) <= 128 && s[0] == '"' && s[len(s)-1] == '"' && !strings.ContainsAny(s[1:len(s)-1], "\r\n\x00\"")
}

// Only the working document is exposed to Office. Keep the association with
// a remote path and its original version inside the account's encrypted vault.
type officeCopy struct {
	Directory string
	Tag       string
	Original  [32]byte
}

func (c *client) editKey(target string) string { return c.scope("office-copy/" + target) }
func (c *client) editBase() string             { return filepath.Join(filepath.Dir(c.vault.dir), "Office") }
func (c *client) editPath(copy officeCopy, name string) string {
	return filepath.Join(c.editBase(), copy.Directory, attachmentName(path.Base(name)))
}

func (c *client) pendingCopy(target string) (officeCopy, error) {
	var copy officeCopy
	err := c.vault.load(c.editKey(target), &copy)
	if errors.Is(err, os.ErrNotExist) {
		return officeCopy{}, nil
	}
	if err != nil {
		return officeCopy{}, err
	}
	if !validOfficeTag(copy.Tag) || !strings.HasPrefix(copy.Directory, "edit-") || filepath.Base(copy.Directory) != copy.Directory {
		return officeCopy{}, errCorrupt
	}
	return copy, nil
}

func canEditCopy(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".docx", ".xlsx", ".pptx":
		return true
	}
	return false
}

func (c *client) beginCopy(target, name string) (officeCopy, error) {
	c.officeMu.Lock()
	defer c.officeMu.Unlock()
	var empty officeCopy
	if c.ID == "" || c.offline || !validCloudPath(name) || !canEditCopy(name) || !filepath.IsLocal(attachmentName(path.Base(name))) {
		return empty, errors.New("Проверьте имя документа")
	}
	if current, err := c.pendingCopy(target); err != nil || current.Directory != "" {
		return current, err
	}
	transfer := &officeTransfer{}
	b, err := c.authorized("GET", target, transfer)
	if err != nil {
		return empty, err
	}
	if !validOfficeTag(transfer.tag) || len(b) == 0 {
		return empty, errors.New("Пустой документ или сервер не сообщил версию. Правка недоступна.")
	}
	if err = scan(c.ctx, fileData{path.Base(name), b}); err != nil {
		return empty, err
	}
	base := c.editBase()
	if err = os.MkdirAll(base, 0700); err != nil {
		return empty, err
	}
	if info, e := os.Lstat(base); e != nil || !info.IsDir() {
		return empty, errors.New("Недоступна папка рабочих копий")
	}
	dir, err := os.MkdirTemp(base, "edit-")
	if err != nil {
		return empty, err
	}
	copy := officeCopy{filepath.Base(dir), transfer.tag, sha256.Sum256(b)}
	local := c.editPath(copy, name)
	err = os.WriteFile(local, b, 0600)
	if err == nil {
		err = c.vault.save(c.editKey(target), copy)
	}
	if err != nil {
		os.Remove(local)
		os.Remove(dir)
		return empty, err
	}
	return copy, nil
}

func (c *client) readCopy(copy officeCopy, name string) ([]byte, error) {
	root, err := os.OpenRoot(c.editBase())
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file := filepath.Join(copy.Directory, attachmentName(path.Base(name)))
	st, err := root.Lstat(file)
	if err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("Рабочая копия недоступна. Проверьте папку на компьютере.")
	}
	f, err := root.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxRecord+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxRecord {
		return nil, statusError(413)
	}
	if len(b) == 0 {
		return nil, errors.New("Рабочая копия пуста. Закончите сохранение в редакторе.")
	}
	return b, nil
}

func (c *client) finishCopy(target, name string, copy officeCopy, discard bool) error {
	c.officeMu.Lock()
	defer c.officeMu.Unlock()
	current, err := c.pendingCopy(target)
	if err != nil {
		return err
	}
	if current != copy || current.Directory == "" {
		return errors.New("Рабочая копия изменилась. Снова откройте карточку файла.")
	}
	local := c.editPath(copy, name)
	if discard {
		if e := os.Remove(local); e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
		_ = os.Remove(filepath.Dir(local))
		return c.vault.forget(c.editKey(target))
	}
	b, err := c.readCopy(copy, name)
	if err != nil {
		return err
	}

	if sha256.Sum256(b) == copy.Original {
		return errors.New("В копии пока нет изменений. Сохраните файл в редакторе и закройте его.")
	}
	if err = scan(c.ctx, fileData{path.Base(name), b}); err != nil {
		return err
	}
	// An ambiguous network failure may have happened after the PUT was committed.
	// Recognize an identical server copy before retrying against an old ETag.
	snapshot := &officeTransfer{}
	remote, err := c.authorized("GET", target, snapshot)
	if err != nil {
		return err
	}
	conflict := errors.New("На сервере уже другая версия. Рабочая копия осталась на компьютере. Сохраните её под другим именем.")
	if !bytes.Equal(b, remote) {
		if snapshot.tag != copy.Tag || sha256.Sum256(remote) != copy.Original {
			return conflict
		}
		_, err = c.authorized("PUT", target, &officeTransfer{data: b, match: copy.Tag})
		switch err {
		case statusError(409), statusError(412):
			return conflict
		case statusError(423):
			return errors.New("Документ заблокирован. Закройте его в других редакторах и повторите отправку.")
		case nil:
		default:
			return err
		}
		check, e := c.authorized("GET", target, nil)
		if e != nil || !bytes.Equal(b, check) {
			return errors.New("Не удалось подтвердить сохранение. Рабочая копия оставлена на компьютере.")
		}
	}
	if again, e := c.readCopy(copy, name); e != nil || !bytes.Equal(again, b) {
		return errors.New("Во время отправки копия изменилась. Она оставлена на компьютере.")
	}
	if err = os.Remove(local); err != nil {
		return err
	}
	_ = os.Remove(filepath.Dir(local))
	return c.vault.forget(c.editKey(target))
}

func (app officeApp) openCopy(local string) error {
	switch runtime.GOOS {
	case "darwin":
		bundle := app.name
		if bundle == "PowerPoint" {
			bundle = "Powerpoint"
		}
		return exec.Command("/usr/bin/open", "-b", "com.microsoft."+bundle, local).Run()
	case "linux":
		cmd := exec.Command("libreoffice", "--edit", local)
		if err := cmd.Start(); err != nil {
			return err
		}
		go cmd.Wait()
		return nil
	default:
		return fyne.CurrentApp().OpenURL(&url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(local)})
	}
}

func (p *filePage) copyActions(f filePlace, card fileCard, app officeApp) obj {
	c, name := p.c, card.Path
	target := f.endpoint("/content", name)
	copy, err := c.pendingCopy(target)
	if err != nil {
		return wrap("Не удалось прочитать сведения о рабочей копии.")
	}
	launch := func() {
		var prepared officeCopy
		p.d.change(func() error {
			var e error
			prepared, e = c.beginCopy(target, name)
			if e != nil {
				return e
			}
			b, e := c.readCopy(prepared, name)
			if e != nil {
				return e
			}
			return scan(c.ctx, fileData{path.Base(name), b})
		}, func() {
			p.showCard(f, card)
			if e := app.openCopy(c.editPath(prepared, name)); e != nil {
				p.d.fail(errors.New("Редактор не открыл документ. Проверьте установку приложения или откройте рабочую копию из указанной папки."))
			}
		})
	}
	if copy.Directory == "" {
		return action("Править через Тайгу", theme.DocumentCreateIcon(), func() {
			dialog.ShowCustomConfirm("Открыть рабочую копию?", "Открыть", "Отмена", sized(410, 1, col(line(path.Base(name), true), wrap("Повторный вход не нужен. Файл до 32 МиБ будет на этом компьютере вне зашифрованного хранилища, в том числе при блокировке Тайги."), wrap("Сохраните изменения в редакторе и закройте документ. В его карточке нажмите «Сохранить в Тайгу». После проверки копия удалится."))), func(ok bool) {
				if ok && p.d.c == c {
					launch()
				}
			}, p.d.w)
		})
	}
	local := c.editPath(copy, name)
	finish := func(discard bool) {
		title, note := "Сохранить в Тайгу?", "Сохраните и закройте файл в редакторе. Если исходная версия не менялась, Тайга обновит документ на сервере и удалит проверенную рабочую копию."
		if discard {
			title, note = "Удалить рабочую копию?", "Закройте документ. Изменения на компьютере будут потеряны. Файл на сервере останется прежним."
		}
		p.d.confirmChange(title, name+"\n"+note, func() error { return c.finishCopy(target, name, copy, discard) }, func() {
			p.refresh()
			if discard {
				p.d.notice("Рабочая копия удалена")
			} else {
				p.d.notice("Документ сохранён в Тайге и проверен")
			}
		})
	}
	return col(line("Рабочая копия на компьютере", true), wrap("Сохраните и закройте документ в редакторе перед отправкой."), action("Сохранить в Тайгу", theme.DocumentSaveIcon(), func() { finish(false) }), option("Открыть рабочую копию", theme.DocumentCreateIcon(), launch), option("Скопировать путь к копии", theme.ContentCopyIcon(), func() {
		fyne.CurrentApp().Clipboard().SetContent(local)
		p.d.notice("Путь к рабочей копии скопирован")
	}), option("Удалить рабочую копию…", theme.DeleteIcon(), func() { finish(true) }))
}
