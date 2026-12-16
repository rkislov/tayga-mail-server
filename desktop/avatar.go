package main

import (
	"bytes"
	"errors"
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/storage"
	"fyne.io/fyne/v2/theme"
	"image"
	"image/draw"
	"image/png"
	"io"
	"strings"
)

func monogram(name string) string {
	var letters []rune
	for _, word := range strings.FieldsFunc(name, func(r rune) bool { return r == ' ' || r == '.' || r == '_' || r == '@' }) {
		letters = append(letters, []rune(word)[0])
		if len(letters) == 2 {
			break
		}
	}
	return strings.ToUpper(string(letters))
}
func initialBadge(s string, size float32) obj {
	return container.NewStack(canvas.NewCircle(emerald100), container.NewCenter(txt(s, size, emerald700, true)))
}

type avatarBytes []byte

func circlePhoto(raw []byte) image.Image {
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width > 2048 || cfg.Height > 2048 {
		return nil
	}
	src, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	n := min(cfg.Width, cfg.Height)
	out := image.NewNRGBA(image.Rect(0, 0, n, n))
	mask := image.NewAlpha(out.Bounds())
	for y := range n {
		for x := range n {
			if (2*x+1-n)*(2*x+1-n)+(2*y+1-n)*(2*y+1-n) <= n*n {
				mask.Pix[y*mask.Stride+x] = 255
			}
		}
	}
	draw.DrawMask(out, out.Bounds(), src, image.Pt((cfg.Width-n)/2, (cfg.Height-n)/2), mask, image.Point{}, draw.Src)
	return out
}
func (d *desk) loadAvatar() {
	c := d.c
	d.avatarVersion++
	rev := d.avatarVersion
	if c.offline {
		return
	}
	go func() {
		data, err := c.authorized("GET", api+"me/avatar", nil)
		if err != nil && err != statusError(404) {
			return
		}
		photo := circlePhoto(data)
		fyne.Do(func() {
			if c != d.c || rev != d.avatarVersion {
				return
			}
			d.avatar = photo
			for box, n := range d.portraits {
				set(box, d.face(n))
			}
		})
	}()
}
func (d *desk) face(n float32) obj {
	if d.avatar == nil {
		return initialBadge(monogram(first(d.me.Name, strings.Split(d.me.Email, "@")[0])), n*.37)
	}
	return photoView(d.avatar)
}
func (d *desk) portrait(n float32) obj {
	box := container.NewStack(d.face(n))
	if d.portraits != nil {
		d.portraits[box] = n
	}
	return container.NewCenter(sized(n, n, box))
}
func (d *desk) photoTools() obj {
	c := d.c
	change := button("Изменить фото", theme.FileImageIcon(), nil)
	remove := button("Удалить", theme.DeleteIcon(), nil)
	update := func(f fyne.URIReadCloser) {
		change.Disable()
		remove.Disable()
		work(d, func() (bool, error) {
			method := "DELETE"
			var body any
			if f != nil {
				defer f.Close()
				b, err := io.ReadAll(io.LimitReader(f, (12<<20)+1))
				if err != nil {
					return false, err
				}
				if len(b) == 0 || len(b) > 12<<20 {
					return false, errors.New("Выберите изображение до 12 МБ")
				}
				method = "PUT"
				body = avatarBytes(b)
			}
			_, err := c.authorized(method, api+"me/avatar", body)
			return true, err
		}, func(bool) {
			change.Enable()
			remove.Enable()
			d.loadAvatar()
			d.notice("Фото профиля обновлено")
		}, func(err error) { change.Enable(); remove.Enable(); d.fail(err) })
	}
	change.OnTapped = func() {
		file := dialog.NewFileOpen(func(f fyne.URIReadCloser, err error) {
			if err != nil {
				d.fail(err)
				return
			}
			if f != nil {
				if d.c != c {
					f.Close()
					return
				}
				update(f)
			}
		}, d.w)
		file.SetFilter(storage.NewExtensionFileFilter([]string{".png", ".jpg", ".jpeg"}))
		file.Show()
	}
	remove.OnTapped = func() {
		dialog.ShowConfirm("Удалить фото профиля?", "Изменение будет видно на всех устройствах.", func(ok bool) {
			if ok && d.c == c {
				update(nil)
			}
		}, d.w)
	}
	if c.offline {
		change.Disable()
		remove.Disable()
	}
	return row(change, remove)
}
