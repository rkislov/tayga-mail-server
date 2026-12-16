package main

import (
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

type desk struct {
	splits        map[string]*container.Split
	photos        *peerPhotos
	avatar        image.Image
	avatarVersion int
	portraits     map[*fyne.Container]float32
	sending       bool
	w             fyne.Window
	dir           string
	v             *vault
	c             *client
	stop          context.CancelFunc
	me            profile
	page, request int
	status        *widget.Label
	pane          *fyne.Container
	folder        string
	folders       *fyne.Container
	draft         func() bool
	endMeeting    context.CancelFunc
	stopProbe     context.CancelFunc
	letterVersion uint64
	stopLetter    func()
	phone         *phonePanel
}

func main() {
	a := app.NewWithID("ru.tayga.workspace.desktop")
	a.Settings().SetTheme(desktopTheme{theme.DefaultTheme()})
	a.SetIcon(asset("tayga.png"))
	w := a.NewWindow("Тайга")
	w.SetPadded(false)
	w.Resize(fyne.NewSize(1230, 780))
	w.CenterOnScreen()
	dir, err := os.UserConfigDir()
	if err != nil {
		panic(err)
	}
	d := &desk{w: w, dir: filepath.Join(dir, "TaygaDesktop", "vault-v1")}
	w.SetCloseIntercept(func() { d.close(); w.Close() })
	w.Canvas().AddShortcut(&desktop.CustomShortcut{KeyName: fyne.KeyL, Modifier: fyne.KeyModifierShortcutDefault}, func(fyne.Shortcut) {
		if d.v != nil {
			d.lock()
		}
	})
	d.unlock()
	w.ShowAndRun()
}
func (d *desk) leave() {
	d.saveColumns()
	d.clearPhotos()
	d.closeLetter()
	if d.phone != nil {
		d.phone.close()
		d.phone = nil
	}
	if d.stopProbe != nil {
		d.stopProbe()
		d.stopProbe = nil
	}
	if d.endMeeting != nil {
		d.endMeeting()
		d.endMeeting = nil
	}
	d.page++
	d.request++
	if d.draft != nil {
		d.draft()
		d.draft = nil
	}
}
func (d *desk) close() {
	d.leave()
	if d.stop != nil {
		d.stop()
		d.stop = nil
	}
	if d.v != nil {
		d.v.lock()
	}
	d.v = nil
	d.c = nil
	d.me = profile{}
	d.avatar = nil
	d.portraits = nil
	d.pane = nil
	d.status = nil
	d.folder = ""
	d.sending = false
}
func (d *desk) lock() {
	d.close()
	for d.w.Canvas().Overlays().Top() != nil {
		d.w.Canvas().Overlays().Remove(d.w.Canvas().Overlays().Top())
	}
	d.unlock()
}
func (d *desk) session(a account) {
	if d.stop != nil {
		d.stop()
	}
	ctx, cancel := context.WithCancel(context.Background())
	d.stop = cancel
	d.c = newClient(ctx, d.v, a)
}

// Only the sign-in worker uses the client until it hands a profile to enter.
// Drop late progress updates if the vault was closed in the meantime.
func (d *desk) signInProgress(msg *widget.Label) {
	c, page := d.c, d.page
	c.onRetry = func(attempt int) {
		fyne.Do(func() {
			if d.page == page && d.c == c {
				msg.Importance = widget.LowImportance
				msg.SetText(fmt.Sprintf("Восстанавливаем соединение. Попытка %d…", attempt))
			}
		})
	}
}
func (d *desk) notice(text string) {
	if d.status != nil {
		d.status.SetText(text)
		if text == "" {
			d.status.Hide()
		} else {
			d.status.Show()
		}
	}
}
func (d *desk) fail(err error) {
	d.notice("")
	dialog.ShowError(err, d.w)
}

// UI state belongs to the event loop. Late responses cannot update another page.
func work[T any](d *desk, task func() (T, error), done func(T), failed func(error)) {
	page := d.page
	go func() {
		data, err := task()
		fyne.Do(func() {
			if page != d.page {
				return
			}
			if err != nil {
				if failed != nil {
					failed(err)
				} else {
					d.fail(err)
				}
				return
			}
			done(data)
		})
	}()
}
func (d *desk) cover(heading, desc string, form ...obj) {
	d.leave()
	bg := canvas.NewImageFromResource(asset("forest.jpg"))
	bg.FillMode = canvas.ImageFillCover
	content := col(logo(), blank(1, 6), title(heading), sized(370, 76, wrap(desc)), blank(1, 2))
	for _, o := range form {
		content.Add(o)
	}
	d.w.SetContent(container.NewStack(bg, container.NewCenter(tile(pad(13, 10, content)))))
}
func (d *desk) unlock() {
	_, err := os.Stat(filepath.Join(d.dir, "vault.v1"))
	create := errors.Is(err, os.ErrNotExist)
	key, repeat := secret("Пароль хранилища"), secret("Повторите пароль")
	msg := wrap("")
	msg.Importance = widget.DangerImportance
	label, desc, submit := "Разблокировка", "Откройте зашифрованные данные этого компьютера.", "Разблокировать"
	if create {
		label = "Личное хранилище"
		desc = "Придумайте пароль от 10 символов. Он останется на компьютере. Восстановить пароль нельзя."
		submit = "Создать хранилище"
	} else {
		repeat.Hide()
	}
	b := action(submit, theme.StorageIcon(), nil)
	b.OnTapped = func() {
		if b.Disabled() {
			return
		}
		password, dir := key.Text, d.dir
		if create && password != repeat.Text {
			msg.SetText("Пароли не совпадают")
			return
		}
		b.Disable()
		msg.SetText("")
		work(d, func() (*vault, error) { return openVault(dir, password, create) }, func(v *vault) {
			key.SetText("")
			repeat.SetText("")
			d.v = v
			d.resume()
		}, func(e error) { b.Enable(); msg.SetText(e.Error()) })
	}
	repeat.OnSubmitted = func(string) { b.OnTapped() }
	key.OnSubmitted = func(string) {
		if create {
			d.w.Canvas().Focus(repeat)
		} else {
			b.OnTapped()
		}
	}
	d.cover(label, desc, key, repeat, sized(370, 76, msg), b)
	d.w.Canvas().Focus(key)
}
func (d *desk) resume() {
	var a account
	err := d.v.load("session", &a)
	if errors.Is(err, os.ErrNotExist) {
		d.login("", "")
		return
	}
	if err != nil {
		d.login("", "")
		d.fail(err)
		return
	}
	origin, e := normalize(a.Origin)
	if e != nil || origin != a.Origin || a.ID == "" {
		d.login("", "")
		d.fail(errCorrupt)
		return
	}
	d.session(a)
	c := d.c
	msg := wrap("Загружаем профиль…")
	d.cover("Подключаемся", a.Email, sized(370, 68, msg), button("Закрыть хранилище", theme.VisibilityOffIcon(), d.lock))
	d.signInProgress(msg)
	work(d, func() (profile, error) {
		defer func() { c.onRetry = nil }()
		return c.verify()
	}, d.enter, func(e error) {
		if errors.Is(e, unavailable) {
			p, offlineErr := c.useOffline()
			if offlineErr == nil {
				d.cover("Нет связи с сервером", "Зашифрованные копии доступны только для чтения. Последняя проверка в "+a.Verified.Local().Format("15:04")+".",
					action("Работать без сети", theme.StorageIcon(), func() { d.enter(p) }),
					button("Повторить", theme.ViewRefreshIcon(), d.resume), button("Другой аккаунт", theme.AccountIcon(), func() { d.login("", "") }))
				return
			}
		}
		if e == statusError(401) || e == statusError(403) {
			_ = d.v.forget("session")
		}
		d.login(a.Origin, a.Email)
		d.fail(e)
	})
}
func (d *desk) login(origin, email string) {
	server, user, pass, code := input("Сервер · mail.example.ru"), input("Почта"), secret("Пароль учётной записи"), input("Код подтверждения")
	server.SetText(origin)
	user.SetText(email)
	code.Hide()
	b := action("Войти", theme.LoginIcon(), nil)
	challenge := ""
	msg := wrap("")
	msg.Importance = widget.DangerImportance
	probe := button("Проверить связь", theme.ViewRefreshIcon(), nil)
	report := func(text string, importance widget.Importance) {
		msg.Importance = importance
		msg.SetText(text)
		msg.Refresh()
	}
	probe.OnTapped = func() {
		if probe.Disabled() || b.Disabled() {
			return
		}
		host := server.Text
		probe.Disable()
		server.Disable()
		b.Disable()
		report("Проверяем связь без отправки пароля…", widget.LowImportance)
		ctx, cancel := context.WithTimeout(context.Background(), signInBudget)
		d.stopProbe = cancel
		reset := func() { cancel(); d.stopProbe = nil; probe.Enable(); server.Enable(); b.Enable() }
		work(d, func() (bool, error) { return true, probeServer(ctx, host) }, func(bool) {
			reset()
			report("Сервер отвечает. Можно входить в Тайгу.", widget.SuccessImportance)
		}, func(e error) { reset(); report(e.Error(), widget.DangerImportance) })
	}
	server.OnChanged = func(string) { report("", widget.DangerImportance) }
	b.OnTapped = func() {
		if b.Disabled() {
			return
		}
		base, err := normalize(server.Text)
		if err != nil {
			report(err.Error(), widget.DangerImportance)
			return
		}
		email, pw, otp, ch := strings.TrimSpace(user.Text), pass.Text, strings.TrimSpace(code.Text), challenge
		if email == "" || ch == "" && pw == "" || ch != "" && otp == "" {
			report("Заполните все поля", widget.DangerImportance)
			return
		}
		if ch == "" {
			d.session(account{Origin: base})
		}
		c := d.c
		b.Disable()
		probe.Disable()
		b.SetText("Выполняется вход…")
		report("", widget.DangerImportance)
		server.Disable()
		user.Disable()
		pass.Disable()
		code.Disable()
		type auth struct {
			challenge string
			p         profile
		}
		d.signInProgress(msg)
		work(d, func() (auth, error) {
			defer func() { c.onRetry = nil }()
			next, e := c.login(email, pw, ch, otp)
			if next != "" || e != nil {
				return auth{challenge: next}, e
			}
			p, e := c.verify()
			return auth{p: p}, e
		}, func(a auth) {
			pass.SetText("")
			if a.challenge != "" {
				report("", widget.LowImportance)
				challenge = a.challenge
				pass.Hide()
				probe.Hide()
				code.SetText("")
				code.Enable()
				code.Show()
				b.Enable()
				b.SetText("Подтвердить")
				d.w.Canvas().Focus(code)
				return
			}
			d.enter(a.p)
		}, func(e error) {
			b.Enable()
			b.SetText("Войти")
			probe.Show()
			probe.Enable()
			code.SetText("")
			code.Enable()
			server.Enable()
			user.Enable()
			pass.Enable()
			pass.Show()
			code.Hide()
			challenge = ""
			report(e.Error(), widget.DangerImportance)
		})
	}
	for _, entry := range []*widget.Entry{server, user, pass, code} {
		entry.OnSubmitted = func(_ string) { b.OnTapped() }
	}
	d.cover("Вход в Тайгу", "Укажите адрес сервера вашей организации.", server, user, pass, code, sized(370, 76, msg), b, probe, button("Закрыть хранилище", theme.VisibilityOffIcon(), d.lock))
	d.w.Canvas().Focus(server)
}
func (d *desk) enter(p profile) {
	d.me = p
	d.avatar = nil
	d.loadAvatar()
	d.folder = ""
	d.mail()
	if d.c.offline {
		client := d.c
		time.AfterFunc(time.Until(client.Verified.Add(8*time.Hour)), func() {
			fyne.Do(func() {
				if d.c == client {
					d.lock()
				}
			})
		})
	}
}
func (d *desk) navigate(next func()) func() {
	return func() {
		if d.sending {
			d.notice("Дождитесь подтверждения отправки письма")
			return
		}
		if d.draft != nil && !d.draft() {
			return
		}
		if p := d.phone; p != nil && (p.state.Session != "" || p.busy) {
			dialog.ShowConfirm("Выключить телефон?", "При выходе из раздела текущий звонок завершится. Входящие здесь приниматься не будут.", func(ok bool) {
				if ok && d.phone == p {
					next()
				}
			}, d.w)
			return
		}
		if d.endMeeting == nil {
			next()
			return
		}
		page := d.page
		dialog.ShowConfirm("Выйти из встречи?", "При переходе в другой раздел звонок завершится.", func(ok bool) {
			if ok && d.page == page {
				next()
			}
		}, d.w)
	}
}
func (d *desk) shell(section string) {
	d.leave()
	d.status = line("", false)
	d.status.Hide()
	d.pane = container.NewStack()
	d.portraits = make(map[*fyne.Container]float32)
	nav, hints := d.navigation(section)
	d.folders = container.NewStack()
	var body obj = border(nil, d.status, nil, nil, d.pane)
	if section == "Почта" {
		status := "На связи"
		if d.c.offline {
			status = "Без сети"
		}
		write := action("Новое письмо", theme.MailComposeIcon(), d.navigate(func() { d.compose(draft{}) }))
		if d.c.offline {
			write.Disable()
		}
		top := col(row(title("Почта"), stretch(), hint(status)), write, blank(1, 3), mailBlock(line(d.me.Email, true)))
		sidebar := tile(sized(155, 1, border(top, button("Правила почты", theme.ListIcon(), d.navigate(d.rules)), nil, nil, d.folders)))
		body = d.split("mail.folders", .204, sidebar, body)
	} else if d.c.offline {
		d.notice("Без сети")
	}
	d.w.SetContent(container.NewStack(pad(9, 9, border(nil, nil, nav, nil, body)), hints))
}
func (d *desk) settings() {
	d.shell("Настройки")
	c := d.c
	name := input("Отображаемое имя")
	name.SetText(d.me.Name)
	save := action("Сохранить имя", theme.DocumentSaveIcon(), nil)
	save.OnTapped = func() {
		n := strings.TrimSpace(name.Text)
		save.Disable()
		work(d, func() (profile, error) {
			if err := c.call("PATCH", api+"me", map[string]string{"display_name": n}, nil); err != nil {
				return profile{}, err
			}
			var p profile
			err := c.get(api+"me", &p)
			if err == nil {
				err = c.vault.save(c.scope("profile"), p)
			}
			return p, err
		}, func(p profile) { d.me = p; d.settings(); d.notice("Имя сохранено") }, func(e error) { save.Enable(); d.fail(e) })
	}
	if c.offline {
		save.Disable()
	}
	quota := fmt.Sprintf("Занято %.1f МБ", float64(d.me.Used)/(1<<20))
	if d.me.Quota > 0 {
		quota += fmt.Sprintf(" из %.1f МБ", float64(d.me.Quota)/(1<<20))
	}
	chat := "Чаты отключены администратором"
	if d.me.Features["mattermost"] {
		chat = "Чаты разрешены сервером"
	}
	signOut := button("Выйти из аккаунта", theme.LogoutIcon(), func() {
		dialog.ShowConfirm("Выйти из аккаунта?", "На этом компьютере будут удалены сохранённая сессия и почтовый черновик.", func(ok bool) {
			if !ok || d.c != c {
				return
			}
			d.stop()
			c.auth.Lock()
			e := c.vault.forget("session")
			if e == nil {
				e = c.vault.forget(c.scope("draft"))
			}
			c.auth.Unlock()
			if e != nil {
				d.fail(e)
				return
			}
			d.login(c.Origin, c.Email)
		}, d.w)
	})
	prefs := container.NewStack()
	if d.me.Features["mattermost"] && !c.offline {
		prefs.Add(d.chatSettings())
	}
	accountCard := tile(col(
		border(nil, nil, d.portrait(74), nil, col(line(first(d.me.Name, d.me.Email), true), line(d.me.Email, false))),
		widget.NewSeparator(), line(c.Origin, false), line(quota, false), line(chat, false),
	))
	profileCard := tile(col(title("Профиль"), d.photoTools(), line("Отображаемое имя", true), border(nil, nil, nil, save, name)))
	rulesCard := tile(col(row(title("Правила почты"), stretch(), button("Управлять", theme.NavigateNextIcon(), d.rules)), wrap("Автоматически раскладывайте новые письма по папкам по отправителю, получателю или теме.")))
	localCard := tile(col(title("Хранилище на компьютере"), wrap("Сессия, черновик, открытые письма и чаты защищены AES-256-GCM. Пароль почты не сохраняется. Блокировка — Ctrl+L или ⌘L."),
		line("Тайга для компьютера  "+appVersion, false), row(button("Переподключиться", theme.ViewRefreshIcon(), d.resume), signOut)))
	set(d.pane, container.NewVScroll(col(pad(14, 8, title("Настройки")), container.NewGridWithColumns(2, accountCard, profileCard), rulesCard, d.imageSettings(), prefs, localCard)))
}
