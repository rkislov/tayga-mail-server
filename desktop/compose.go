package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type draft struct{ To, Subject, Text string }
type fileData struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

// The optional local adapter reads the exact bytes being sent or saved.
// It must wait for the endpoint verdict and exit zero only for clean content.
func scan(ctx context.Context, file fileData) error {
	return scanReader(ctx, file.Name, bytes.NewReader(file.Data), 3*time.Second)
}

func scanReader(ctx context.Context, name string, data io.Reader, budget time.Duration) error {
	adapter := os.Getenv("TAYGA_KES_ADAPTER")
	if adapter == "" {
		return nil
	}
	if !filepath.IsAbs(adapter) {
		return errors.New("Укажите полный путь к адаптеру KES")
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	cmd := exec.CommandContext(ctx, adapter)
	cmd.Stdin = data
	cmd.Env = append(os.Environ(), "TAYGA_FILENAME="+filepath.Base(name))
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return errors.New("Файл заблокирован или локальная проверка KES не завершилась")
	}
	return nil
}
func attachmentName(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || r == ':' {
			return '_'
		}
		return r
	}, name))
	if name == "" || name == "." || name == ".." || name == "/" || name == "\\" {
		return "attachment"
	}
	return name
}
func (d *desk) download(mid, id, name string) {
	rev := d.request
	name = attachmentName(name)
	c := d.c
	path := api + "mail/messages/" + url.PathEscape(mid) + "/attachments/" + url.PathEscape(id)
	d.notice("Получение вложения…")
	work(d, func() ([]byte, error) {
		var b []byte
		var e error
		if c.offline {
			if !c.cacheValid() {
				return nil, noCache
			}
			b, e = c.vault.get(c.scope(path))
			if e != nil {
				return nil, noCache
			}
		} else {
			b, e = c.authorized("GET", path, nil)
			if e == statusError(403) || e == statusError(404) {
				_ = c.vault.forget(c.scope(path))
			}
			if e != nil {
				return nil, e
			}
		}
		if e = scan(c.ctx, fileData{name, b}); e != nil {
			return nil, e
		}
		if !c.offline {
			e = c.vault.put(c.scope(path), b)
		}
		return b, e
	}, func(data []byte) {
		if d.request != rev {
			return
		}
		d.notice("Копия сохранена в хранилище. Экспортированный файл не будет зашифрован.")
		f := dialog.NewFileSave(func(dst fyne.URIWriteCloser, e error) {
			if e != nil {
				d.fail(e)
				return
			}
			if dst == nil {
				return
			}
			work(d, func() (int, error) {
				n, e := dst.Write(data)
				if e == nil && n != len(data) {
					e = io.ErrShortWrite
				}
				if err := dst.Close(); e == nil {
					e = err
				}
				return n, e
			}, func(_ int) { d.notice("Вложение экспортировано") }, nil)
		}, d.w)
		f.SetFileName(name)
		f.SetConfirmText("Экспортировать")
		f.SetDismissText("Отмена")
		f.Show()
	}, func(e error) {
		if d.request == rev {
			d.fail(e)
		}
	})
}
func recipients(s string) ([]string, error) {
	addrs, e := mail.ParseAddressList(strings.ReplaceAll(s, ";", ","))
	if e != nil || len(addrs) == 0 {
		return nil, errors.New("Проверьте адреса получателей")
	}
	var out []string
	for _, a := range addrs {
		out = append(out, a.Address)
	}
	return out, nil
}
func (c *client) sendMail(data draft, files []fileData) error {
	list, err := recipients(data.To)
	if err != nil {
		return err
	}
	if strings.ContainsAny(data.Subject, "\r\n") {
		return errors.New("Тема должна быть в одну строку")
	}
	if len(files) > 20 {
		return errors.New("К письму можно прикрепить до 20 файлов")
	}
	free := 10 << 20
	for _, f := range files {
		free -= len(f.Data)
		if free < 0 {
			return errors.New("Суммарный размер превышает 10 МиБ")
		}
		if err := scan(c.ctx, f); err != nil {
			return err
		}
	}
	req := map[string]any{"to": list, "subject": data.Subject, "text": data.Text, "attachments": files}
	var reply struct {
		Status    string
		MessageID string `json:"message_id"`
	}
	err = c.call("POST", api+"mail/send", req, &reply)
	if errors.Is(err, unavailable) || err == nil && (reply.Status != "accepted" || reply.MessageID == "") {
		return errors.New("Нет подтверждения отправки. Проверьте отправленные письма перед повтором")
	}
	if err == statusError(413) {
		return errors.New("Письмо превышает лимит сервера. Уменьшите размер вложений или текста")
	}
	return err
}
func (d *desk) compose(initial draft) {
	c := d.c
	if c.offline {
		return
	}
	d.shell("")
	key := c.scope("draft")
	var saved draft
	if e := c.vault.load(key, &saved); e != nil && !errors.Is(e, os.ErrNotExist) {
		d.fail(e)
		return
	}
	if initial == (draft{}) {
		initial = saved
	} else if saved != (draft{}) && initial != saved {
		dialog.ShowConfirm("Заменить текущий черновик?", "Текст старого черновика будет удалён.", func(ok bool) {
			if c != d.c {
				return
			}
			if ok {
				if e := c.vault.save(key, initial); e != nil {
					d.compose(saved)
					d.fail(e)
					return
				}
				d.compose(initial)
			} else {
				d.compose(saved)
			}
		}, d.w)
		return
	}
	to, subject, body := input("Кому · адреса через запятую"), input("Тема"), widget.NewMultiLineEntry()
	body.SetPlaceHolder("Текст письма")
	body.Wrapping = fyne.TextWrapWord
	to.SetText(initial.To)
	subject.SetText(initial.Subject)
	body.SetText(initial.Text)
	var timer *time.Timer
	page := d.page
	save := func() bool {
		if timer != nil {
			timer.Stop()
		}
		data := draft{to.Text, subject.Text, body.Text}
		if data == saved {
			return true
		}
		if err := c.vault.save(key, data); err != nil {
			d.fail(err)
			return false
		}
		saved = data
		d.notice("Текст черновика зашифрован на этом компьютере. Вложения нужно выбрать заново.")
		return true
	}
	d.draft = save
	for _, field := range []*widget.Entry{to, subject, body} {
		field.OnChanged = func(string) {
			if timer != nil {
				timer.Stop()
			}
			timer = time.AfterFunc(700*time.Millisecond, func() {
				fyne.Do(func() {
					if d.page == page && d.draft != nil {
						save()
					}
				})
			})
		}
	}
	var files []fileData
	summary := line("Вложения до 10 МиБ", false)
	add := button("Прикрепить", theme.MailAttachmentIcon(), nil)
	clearFiles := button("", theme.ContentClearIcon(), func() { files = nil; summary.SetText("Вложения до 10 МиБ") })
	send := action("Отправить", theme.MailSendIcon(), nil)
	add.OnTapped = func() {
		if len(files) >= 20 {
			d.fail(errors.New("К письму можно прикрепить до 20 файлов"))
			return
		}
		f := dialog.NewFileOpen(func(src fyne.URIReadCloser, e error) {
			if e != nil {
				d.fail(e)
				return
			}
			if src == nil {
				return
			}
			add.Disable()
			send.Disable()
			clearFiles.Disable()
			free := 10 << 20
			for _, a := range files {
				free -= len(a.Data)
			}
			work(d, func() (fileData, error) {
				defer src.Close()
				b, e := io.ReadAll(io.LimitReader(src, int64(free)+1))
				if len(b) > free {
					return fileData{}, errors.New("Суммарный размер превышает 10 МиБ")
				}
				return fileData{src.URI().Name(), b}, e
			}, func(file fileData) {
				add.Enable()
				send.Enable()
				clearFiles.Enable()
				files = append(files, file)
				summary.SetText(fmt.Sprintf("%d · %s", len(files), file.Name))
			}, func(e error) { add.Enable(); send.Enable(); clearFiles.Enable(); d.fail(e) })
		}, d.w)
		f.SetConfirmText("Выбрать")
		f.SetDismissText("Отмена")
		f.Show()
	}
	send.OnTapped = func() {
		if d.sending || send.Disabled() {
			return
		}
		if !save() {
			return
		}
		outgoing := saved
		summary.SetText("Отправка…")
		busy := func(b bool) {
			for _, w := range []fyne.Disableable{add, clearFiles, send, to, subject, body} {
				if b {
					w.Disable()
				} else {
					w.Enable()
				}
			}
		}
		busy(true)
		d.sending = true
		work(d, func() (bool, error) {
			err := c.sendMail(outgoing, files)
			return err == nil, err
		}, func(_ bool) {
			d.sending = false
			d.draft = nil
			forgetErr := c.vault.forget(key)
			d.mail()
			if forgetErr != nil {
				dialog.ShowInformation("Письмо отправлено", "Не удалось удалить локальный черновик. Не отправляйте его повторно.", d.w)
				return
			}
			dialog.ShowInformation("Письмо отправлено", "Сервер принял письмо.", d.w)
		}, func(e error) {
			d.sending = false
			busy(false)
			summary.SetText(fmt.Sprintf("Отправка не завершена · вложений %d", len(files)))
			d.fail(e)
		})
	}
	discard := button("Удалить черновик", theme.DeleteIcon(), func() {
		if d.sending {
			return
		}
		dialog.ShowConfirm("Удалить черновик?", "Отменить удаление нельзя.", func(ok bool) {
			if ok && d.page == page {
				if e := c.vault.forget(key); e != nil {
					d.fail(e)
					return
				}
				d.draft = nil
				d.mail()
			}
		}, d.w)
	})
	set(d.pane, tile(border(col(row(title("Новое письмо"), stretch(), discard), line("От   "+c.Email, false), to, subject), border(nil, nil, row(add, clearFiles), sendControl(send), summary), nil, nil, body)))
}
