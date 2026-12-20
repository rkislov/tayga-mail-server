package main

import (
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
)

func TestDesktopViews(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	a.Settings().SetTheme(desktopTheme{theme.DefaultTheme()})
	w := a.NewWindow("Тайга")
	defer w.Close()
	w.SetPadded(false)
	w.Resize(fyne.NewSize(1230, 780))
	d := &desk{w: w, dir: t.TempDir()}
	capture := func(view string) {
		t.Helper()
		w.Resize(fyne.NewSize(1230, 780))
		sz := w.Content().MinSize()
		if sz.Width > 1230 || sz.Height > 780 {
			t.Errorf("%s is too large %v", view, sz)
		}
		if dir := os.Getenv("TAYGA_DESKTOP_SCREENSHOTS"); dir != "" {
			f, e := os.Create(filepath.Join(dir, view+".png"))
			if e != nil {
				t.Fatal(e)
			}
			defer f.Close()
			if err := png.Encode(f, w.Canvas().Capture()); err != nil {
				t.Fatal(err)
			}
		}
	}
	d.unlock()
	capture("welcome")
	d.login("", "")
	capture("login")
	d.v = testVault(t)
	d.session(account{ID: "test", Email: "a.orlova@desktop.test", Origin: "https://mail.desktop.test"})
	d.me = profile{Email: d.c.Email, Name: "Анна Орлова", Features: map[string]bool{"mattermost": true}}
	d.shell("Почта")
	rows := []message{
		{From: "Клуб путешествий <club@desktop.test>", To: d.me.Email, Subject: "Маршруты выходного дня", Seen: true,
			Text: "На прогулку всей семьёй" + strings.Repeat("\u034f\u200c\u00a0", 150),
			HTML: `<div class="preheader">Скрытый анонс</div><img src="https://example.test/forest.png" alt="Зимняя прогулка"><p>Анна, добрый день!</p><p>В субботу идём по берегу озера и через сосновый лес. По пути остановимся в домике лесника на чай.</p><p>Что взять с собой</p><ul><li>Тёплые перчатки и запасные носки</li><li>Термос с горячим чаем</li><li>Удобную обувь для ходьбы по снегу</li></ul><p>Сбор у станции в 10:30. Обратно вернёмся к 16:00.</p><p>До встречи на тропе!<br>Клуб путешествий</p>`},
		{From: "Мария Соколова", Subject: "Обновлённый план проекта", Snippet: "Анна, во вложении график работ"},
		{From: "Кирилл Егоров", Subject: "Материалы к совещанию", Snippet: "Сводка и презентация за декабрь", Seen: true},
		{From: "Отдел кадров", Subject: "График отпусков", Snippet: "Проверьте даты до пятницы"},
		{From: "Ольга Морозова", Subject: "Встреча в четверг", Snippet: "Удобно перенести на 14:30?", Seen: true},
		{From: "Служба поддержки", Subject: "Заявка выполнена", Snippet: "Доступ к папке восстановлен", Seen: true},
	}
	rows[0].Snippet = rows[0].Text
	for i := range rows {
		rows[i].Internal = time.Date(2026, 12, 16, 15, 44-28*i, 0, 0, time.Local).Format(time.RFC3339)
	}
	mailboxList := mailList(func() []message { return rows }, false)
	folders := folderList([]mailbox{{Role: "inbox", Unread: 2}, {Role: "sent"}, {Role: "drafts", Unread: 1}, {Name: "Проекты", Unread: 3}, {Name: "Команда", Shared: true, Owner: "office@desktop.test"}, {Role: "archive", Name: "Archive", Unread: 14}, {Name: "Archive/2023"}, {Name: "Archive/2024", Unread: 3}, {Name: "Archive/2025"}, {Role: "junk"}, {Role: "trash"}})
	folders.Select(0)
	reading := container.NewStack()
	pages := row(button("", theme.NavigateBackIcon(), nil), stretch(), hint("1–30 из 86"), stretch(), button("", theme.NavigateNextIcon(), nil))
	d.mailPanel(container.NewStack(border(nil, pages, nil, nil, mailboxList)), reading, folders, input("Поиск на странице")).SetText("Входящие")
	mailboxList.Select(0)
	d.showMail(reading, prepareMail(rows[0]))
	capture("mail")
	d.popup(fyne.NewPos(442, 115), d.mailItems(rows[0], mailbox{ID: "in", Role: "inbox"}, []mailbox{{ID: "project", Name: "Проекты"}}, func() {}, func() {})...)
	capture("mail-menu")
	d.w.Canvas().Overlays().Remove(d.w.Canvas().Overlays().Top())
	d.shell("Чаты")
	d.resetPhotos()
	demoPic := circlePhoto(asset("tayga.png").Content())
	d.photos.cache[chatPhotoPath("bot")] = demoPic
	d.photos.cache[chatPhotoPath("me")] = nil
	room := channel{Type: "D", Name: "me__bot", Display: "Помощник"}
	bot := newChatRow()
	d.fillChatRow(bot, room, "me")
	botPic := func(n float32) obj { return container.NewCenter(sized(n, n, d.roomPhoto(room, "me", n))) }

	demo := col(d.chatPost(txt("Вы", 13, emerald800, true), "16.12  14:02", "Что проверить перед встречей?", nil),
		d.chatPost(row(botPic(28), container.NewCenter(txt("Помощник", 13, slate600, true))), "16.12  14:03", "## Подготовка к встрече\n\n**Прежде всего** проверьте, что всем участникам пришло приглашение.\n\n1. **Материалы.** Подготовьте презентацию и краткое описание.\n2. **Связь.** Проверьте микрофон и камеру.\n3. **Время.** Уточните часовой пояс.\n\n> Совет: войдите за *пять минут* до начала.\n\nДля справки введите `/help`.\n\n- [**Итоги недели**](https://desktop.test/news/december/weekly) — обзор за декабрь\n- [План на январь](https://desktop.test/files/plan)", nil))
	for i, b := range demo.Objects {
		demo.Objects[i] = contextSurface(b, func(pos fyne.Position) { d.postMenu(pos, post{ID: "test"}, "me", "team", nil, nil) })
	}
	set(d.pane, d.split("chat", .28, tile(sized(204, 1, col(title("Чаты"), input("Найти чат"), bot))), tile(border(row(botPic(34), container.NewCenter(title("Помощник")), stretch(), button("Встреча", theme.MediaVideoIcon(), nil)), border(nil, nil, nil, sendControl(action("Отправить", theme.MailSendIcon(), nil)), input("Сообщение")), nil, nil, container.NewVScroll(demo)))))
	capture("chat-markdown")
	d.shell("Телефон")
	d.resetPhotos()
	d.photos.cache[directoryPhotoPath("b.leskov@desktop.test")] = demoPic
	d.photos.cache[directoryPhotoPath("m.sokolova@desktop.test")] = nil
	d.photos.cache[directoryPhotoPath("support@desktop.test")] = nil
	panel := d.newPhonePanel()
	panel.contacts = map[string]string{"102": "b.leskov@desktop.test"}
	panel.state = phoneState{Transfer: true, Available: true, Extension: "101", Session: "demo"}
	panel.number.SetText("102")
	set(panel.book, panel.list([]phoneEntry{{"Борис Лесков", "b.leskov@desktop.test", "102"}, {"Мария Соколова", "m.sokolova@desktop.test", "103"}, {"Служба поддержки", "support@desktop.test", "110"}}, true))
	set(panel.history, panel.list([]phoneEntry{{"Входящий", "16.12.26  14:32   ·   Завершён", "103"}, {"Исходящий", "16.12.26  10:17   ·   Занято", "102"}}, false))
	panel.render()
	panel.voiceList([]voiceItem{{"test", "102", time.Date(2026, 12, 16, 14, 18, 0, 0, time.Local).Unix(), 14}, {"test2", "103", time.Date(2026, 12, 16, 14, 18, 0, 0, time.Local).Unix() - 5100, 28}})
	capture("phone")
	panel.state.Call = &phoneCall{ID: "test", Direction: "inbound", State: "ringing", Number: "102", Name: "Борис Лесков"}
	panel.render()
	capture("incoming")
	panel.state.Call = &phoneCall{ID: "test", Direction: "outbound", State: "active", Number: "102", Name: "Борис Лесков"}
	panel.render()
	capture("tones")
	panel.transfer("103")
	capture("transfer")
	d.w.Canvas().Overlays().Remove(d.w.Canvas().Overlays().Top())
	panel.state.Session = ""
	d.shell("Встречи")
	area := container.NewStack()
	set(d.pane, border(pad(9, 5, row(title("Видеовстречи"), stretch(), button("Обновить", theme.ViewRefreshIcon(), d.meetings))), nil, nil, nil, area))
	d.meetingList(area, []meeting{{Title: "Планирование недели", Created: time.Date(2026, 12, 16, 10, 0, 0, 0, time.Local)}, {Title: "Обсуждение проекта", Created: time.Date(2026, 12, 15, 12, 45, 0, 0, time.Local)}, {Title: "Обучение сотрудников", Webinar: true, Created: time.Date(2026, 12, 14, 14, 0, 0, 0, time.Local)}})
	capture("meetings")
	d.shell("Встречи")
	m := &conference{slot: 0}
	refresh, update := d.liveView(t.Context(), m, meeting{Title: "Планирование недели"})
	state := meetingState{Participants: []participant{{Slot: 0, Name: "Анна Орлова"}, {Slot: 1, Name: "Борис Лесков", Mic: true}}}
	state.Room.Participants = 2
	refresh(state)
	update()
	capture("live")
	if m.mic.Load() || m.camera.Load() {
		t.Fatal("capture enabled on entry")
	}
	d.shell("Файлы")
	fp := &filePage{d: d, c: d.c, list: container.NewStack(), detail: container.NewStack(), tools: container.NewStack()}
	fp.layout()
	fp.toolbar()
	date := time.Date(2026, 12, 16, 0, 0, 0, 0, time.Local)
	projects := fileItem{Name: "Проекты", Path: "Проекты", Dir: true, Mtime: date.Add(11 * time.Hour)}
	fp.render(fileResult{Entries: []fileItem{projects, {Name: "План команды.docx", Size: 58291, Mtime: date}, {Name: "Общий архив", Dir: true, Mtime: date}, {Name: "Презентация.pdf", Size: 365421, Mtime: date}}})
	fp.showCard(filePlace{}, fileCard{fileItem: projects, Manage: true, Effective: "owner", Access: []fileItem{{Email: "boris@desktop.test", Rights: "write"}}})
	capture("files")
	fp.showCard(filePlace{}, fileCard{fileItem: fileItem{Path: "Проекты/План команды.docx", Mtime: date, Size: 58291}, Manage: true, Effective: "owner"})
	capture("office")
	fp.showCard(filePlace{}, fileCard{fileItem: fileItem{Path: "Презентация.pdf", Mtime: date, Size: 365421}, Manage: true, Effective: "owner"})
	capture("preview")
	w.Resize(fyne.NewSize(980, 650))
	if fp.list.Position().Y < fp.tools.Position().Y+fp.tools.Size().Height || w.Content().MinSize().Width > 980 {
		t.Errorf("files layout %v %v %v", fp.list.Position(), fp.tools.Size(), w.Content().MinSize())
	}
	w.Resize(fyne.NewSize(1230, 780))
	d.shell("Календарь")
	personal := calendarInfo{ID: "1", Name: "personal", Display: "Personal calendar", Owned: true, Writable: true}
	team := calendarInfo{ID: "2", Name: "Команда", Shared: true, Writable: true}
	cp := &calendarPage{d: d, c: d.c, date: date, side: container.NewStack(), body: container.NewStack(), visible: map[string]bool{}, calendars: []calendarInfo{{ID: "3", Name: "default", Display: "Календарь", Default: true, Owned: true, Writable: true}, personal, {ID: "4", Name: "work", Display: "Work calendar", Owned: true, Writable: true}, team}}
	cp.layout()
	cp.renderSide()
	cp.render(agenda{Events: []calEvent{{Summary: "Планирование недели", Start: date.Add(10 * time.Hour), End: date.Add(11 * time.Hour), Calendar: team}, {Summary: "Встреча с Борисом", Start: date.Add(15 * time.Hour), End: date.Add(16 * time.Hour), Calendar: personal}}})
	capture("calendar")
	if sz := w.Content().MinSize(); sz.Width > 980 || sz.Height > 650 {
		t.Errorf("calendar layout %v", sz)
	}
	demoEvent := calEvent{ID: "test", Summary: "Пешая прогулка", Start: date.Add(12 * time.Hour), End: date.Add(13 * time.Hour), Calendar: personal, Location: "Красная площадь, Москва", Geo: "55.753930;37.620790", CanEdit: true,
		Description: "Встречаемся у входа в музей за десять минут до начала прогулки. После экскурсии обсудим маршрут следующей встречи.",
		Organizer:   calGuest{Name: "Анна Орлова", Email: "anna@desktop.test"}, Attendees: []calGuest{{Name: "Борис Лесков", Email: "boris@desktop.test", Partstat: "ACCEPTED"}, {Name: "Мария Соколова", Email: "maria@desktop.test", Partstat: "NEEDS-ACTION"}}}
	cp.showEvent(demoEvent)
	capture("calendar-event")
	cp.editEvent(demoEvent)
	capture("calendar-edit")
	d.w.Canvas().Overlays().Remove(d.w.Canvas().Overlays().Top())
	d.c.offline = true
	d.settings()
	capture("settings")
	d.shell("Настройки")
	page := &rulePage{d: d, rules: []mailRule{sampleRule(), {Name: "Письма команды", Enabled: true, Match: "all", Conditions: []ruleCondition{{"From", "contains", "@desktop.test"}}, Action: "keep", Stop: true}, {Name: "Уведомления", Match: "all", Conditions: []ruleCondition{{"Subject", "contains", "Еженедельная сводка"}}, Action: "fileinto", Folder: "Архив"}}}
	page.render()
	capture("rules")
	page.edit(0)
	capture("rule-editor")
	d.w.Canvas().Overlays().Remove(d.w.Canvas().Overlays().Top())
	d.c.offline = false
	d.compose(draft{To: "b.leskov@desktop.test", Subject: "Планирование недели", Text: "Борис, добрый день!\n\nЗавтра в 10 часов обсудим план работ на неделю. Встреча уже доступна в Тайге."})
	capture("compose")
	d.lock()
	capture("lock")
}
