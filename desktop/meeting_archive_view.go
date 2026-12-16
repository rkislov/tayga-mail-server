package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

func (item meeting) recordingOwner(c *client) bool {
	return c != nil && item.Provider == nativeSFU && roomID.MatchString(item.Room) && item.OwnerID != "" && item.OwnerID == c.ID
}
func (clip recordingEntry) replicaLabel() string {
	if clip.Salvaged {
		return "Восстановлено из копии"
	}
	switch clip.Replica {
	case "verified":
		return "Резервная копия проверена"
	case "pending":
		return "Ожидается резервная копия"
	}
	return ""
}
func (f recordingFile) title() string {
	switch f.Name {
	case "conference.mp4":
		return "Видеовстреча"
	case "screen.mp4":
		return "Демонстрация экрана"
	case "transcript.txt":
		return "Стенограмма"
	case "minutes.txt":
		return "Протокол встречи"
	case "mix.wav", "mix.m4a":
		return "Общий звук"
	}
	id := strings.TrimPrefix(f.Name, "mic-")
	return "Микрофон · " + id[:min(8, len(id))]
}
func archiveSize(n int64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.2f ГиБ", float64(n)/(1<<30))
	}
	return prettySize(n)
}

// Both lists are virtualized: a long session can have many parts and
// hundreds of individual microphone tracks per part.
func recordingBrowser(index recordingIndex, download func(recordingEntry, recordingFile)) obj {
	if len(index.Recordings) == 0 {
		return container.NewCenter(col(title("Готовых записей пока нет"), hint("После обработки обновите список.")))
	}
	groups := make(map[string]int)
	partHeight := float32(72)
	for _, clip := range index.Recordings {
		if clip.replicaLabel() != "" {
			partHeight = 88
		}
		if _, ok := groups[clip.GroupID]; !ok {
			groups[clip.GroupID] = len(groups) + 1
		}
	}
	selected := index.Recordings[0]
	parts := widget.NewList(func() int { return len(index.Recordings) }, func() obj {
		return container.NewStack(blank(1, partHeight))
	}, func(i int, o obj) {
		clip := index.Recordings[i]
		started := clip.Started.Local().Format("02.01.2006   15:04")
		seconds := clip.DurationMS / 1000
		detail := fmt.Sprintf("Часть %d  ·  %02d:%02d:%02d", clip.Part, seconds/3600, seconds/60%60, seconds%60)
		kind := "Запись"
		if clip.Automatic {
			kind = "Автозапись"
		}
		info := col(txt(started, 14, slate900, true), hint(fmt.Sprintf("%s %d  ·  %s", kind, groups[clip.GroupID], detail)))
		if label := clip.replicaLabel(); label != "" {
			info.Add(hint(label))
		}
		set(o.(*fyne.Container), pad(12, 5, info))
	})
	files := widget.NewList(func() int { return len(selected.Files) }, func() obj {
		return container.NewStack(blank(1, 65))
	}, func(i int, o obj) {
		clip := selected
		file := clip.Files[i]
		icon := theme.MediaMusicIcon()
		if strings.HasSuffix(file.Name, ".txt") {
			icon = theme.DocumentIcon()
		}
		if strings.HasSuffix(file.Name, ".mp4") {
			icon = theme.MediaVideoIcon()
		}
		info := strings.ToUpper(strings.TrimPrefix(filepath.Ext(file.Name), ".")) + "  ·  " + archiveSize(file.Size)
		save := button("Скачать", theme.DownloadIcon(), func() { download(clip, file) })
		set(o.(*fyne.Container), pad(6, 4, border(nil, nil, container.NewCenter(widget.NewIcon(icon)), container.NewCenter(save), col(txt(file.title(), 14, slate900, true), hint(info)))))
	})
	parts.OnSelected = func(i int) {
		files.UnselectAll()
		selected = index.Recordings[i]
		files.Refresh()
		files.ScrollToTop()
	}
	parts.Select(0)
	return border(nil, nil, sized(248, 1, parts), nil, border(nil, nil, widget.NewSeparator(), nil, files))
}

func (d *desk) showRecordings(parent context.Context, item meeting) {
	c := d.c
	if parent.Err() != nil || c == nil || c.ctx.Err() != nil || !roomID.MatchString(item.Room) {
		return
	}
	d.recordingDialog(parent, item, func(ctx context.Context, apply func(recordingIndex, error)) {
		go func() {
			index, err := c.recordingList(ctx, item.Room)
			fyne.Do(func() { apply(index, err) })
		}()
	})
}
func (d *desk) recordingDialog(parent context.Context, item meeting, load func(context.Context, func(recordingIndex, error))) *dialog.CustomDialog {
	c := d.c
	ctx, cancel := context.WithCancel(parent)
	body := container.NewStack()
	titleLine := line(first(one(item.Title), "Видеовстреча"), true)
	refresh := button("Обновить", theme.ViewRefreshIcon(), nil)
	partial := hint("Часть архива недоступна. Список может быть неполным.")
	partial.Hide()
	message := line("Файлы сохраняются вне зашифрованного хранилища. Существующие копии останутся на месте.", false)
	bar := widget.NewProgressBar()
	bar.Hide()
	abort := button("Отменить", theme.CancelIcon(), nil)
	abort.Hide()
	footer := border(nil, nil, nil, abort, col(message, bar))
	content := col(border(nil, nil, nil, refresh, titleLine), partial, widget.NewSeparator(), sized(714, 323, body), widget.NewSeparator(), footer)
	name := "Записи встречи"
	if item.Webinar {
		name = "Записи вебинара"
	}
	panel := dialog.NewCustom(name, "Закрыть", content, d.w)
	stop := context.AfterFunc(parent, func() { fyne.Do(panel.Hide) })
	panel.SetOnClosed(func() { stop(); cancel() })
	var running bool
	download := func(clip recordingEntry, file recordingFile) {
		if running || ctx.Err() != nil {
			return
		}
		picker := dialog.NewFolderOpen(func(dir fyne.ListableURI, err error) {
			if ctx.Err() != nil || d.c != c {
				return
			}
			if err != nil {
				message.SetText("Не удалось открыть папку")
				return
			}
			if dir == nil {
				return
			}
			path := filepath.FromSlash(dir.Path())
			if dir.Scheme() != "file" || dir.Authority() != "" || !filepath.IsAbs(path) {
				message.SetText("Выберите локальную папку.")
				return
			}
			task, end := context.WithCancel(ctx)
			running = true
			refresh.Disable()
			abort.OnTapped = func() { abort.Disable(); end() }
			abort.Enable()
			abort.Show()
			bar.SetValue(0)
			bar.Show()
			message.SetText("Получаем файл · " + file.title())
			panel.Resize(panel.MinSize())
			panel.Refresh()
			go func() {
				var last time.Time
				name, err := c.saveRecording(task, item.Room, clip, file, path, func(n int64) {
					if n < file.Size && time.Since(last) < 150*time.Millisecond {
						return
					}
					last = time.Now()
					fyne.Do(func() {
						if task.Err() != nil {
							return
						}
						bar.SetValue(float64(n) / float64(file.Size))
						if n == file.Size {
							message.SetText("Проверяем и сохраняем файл…")
						} else {
							message.SetText(file.title() + " · " + archiveSize(n) + " из " + archiveSize(file.Size))
						}
					})
				})
				end()
				fyne.Do(func() {
					if ctx.Err() != nil || c != d.c {
						return
					}
					running = false
					refresh.Enable()
					abort.Hide()
					bar.Hide()
					switch {
					case err == nil:
						message.SetText("Сохранено · " + name)
					case errors.Is(err, context.Canceled):
						message.SetText("Скачивание отменено")
					default:
						message.SetText("Не удалось сохранить · " + err.Error())
					}
					panel.Resize(panel.MinSize())
					panel.Refresh()
				})
			}()
		}, d.w)
		picker.SetConfirmText("Сохранить в папку")
		picker.SetDismissText("Отмена")
		picker.Show()
		closeOnMeetingEnd(ctx, picker)
	}
	refresh.OnTapped = func() {
		if running || ctx.Err() != nil {
			return
		}
		refresh.Disable()
		partial.Hide()
		set(body, container.NewCenter(hint("Загружаем записи…")))
		load(ctx, func(index recordingIndex, err error) {
			if ctx.Err() != nil || c != d.c {
				return
			}
			refresh.Enable()
			if err != nil {
				msg := err.Error()
				if err == statusError(403) {
					msg = "Записи доступны только организатору."
				}
				set(body, container.NewCenter(sized(390, 1, wrap(msg))))
			} else {
				if index.Partial {
					partial.Show()
				}
				set(body, recordingBrowser(index, download))
			}
			panel.Resize(panel.MinSize())
			panel.Refresh()
		})
	}
	panel.Show()
	refresh.OnTapped()
	return panel
}
