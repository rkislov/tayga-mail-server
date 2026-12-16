package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"io"
	"path"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/webassembly"
	"github.com/tetratelabs/wazero"
	wasm "github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/webp"
)

func canPreview(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp", ".pdf":
		return true
	}
	return false
}

type filePageImage struct {
	pic   image.Image
	count int
}

var pdfCode = wazero.NewCompilationCache()
var pdfSlot = make(chan struct{}, 1)

// Only the compiled code is shared. Each render gets an empty filesystem,
// its own bounded runtime and a copy of the raster before the worker exits.
func pdfPage(parent context.Context, data []byte, n int) (page filePageImage, err error) {
	bad := errors.New("Не удалось показать PDF. Проверьте, не повреждён ли файл и не защищён ли он паролем.")
	defer func() {
		if recover() != nil {
			page = filePageImage{}
			err = bad
		}
	}()
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	select {
	case pdfSlot <- struct{}{}:
		defer func() { <-pdfSlot }()
	case <-ctx.Done():
		return page, ctx.Err()
	}
	config := wazero.NewRuntimeConfig().WithCoreFeatures(wasm.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling).WithCompilationCache(pdfCode).WithMemoryLimitPages(4096).WithCloseOnContextDone(true)
	pool, err := webassembly.Init(webassembly.Config{Context: ctx, MaxTotal: 1, FSConfig: wazero.NewFSConfig(), RuntimeConfig: config, Stdout: io.Discard, Stderr: io.Discard})
	if err != nil {
		return page, fmt.Errorf("Не удалось запустить просмотр PDF: %w", err)
	}
	defer pool.Close()
	// Compiling the constant renderer on first use can take longer than a
	// page. Give document parsing its own deadline after initialization.
	timeout := time.AfterFunc(25*time.Second, cancel)
	defer timeout.Stop()
	inst, err := pool.GetInstance(5 * time.Second)
	if err != nil {
		return page, bad
	}
	defer inst.Close()
	doc, err := inst.OpenDocument(&requests.OpenDocument{File: &data})
	if err != nil {
		return page, bad
	}
	defer inst.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: doc.Document})
	count, err := inst.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: doc.Document})
	if err != nil || n < 0 || n >= count.PageCount {
		return page, bad
	}
	render, err := inst.RenderPageInPixels(&requests.RenderPageInPixels{Page: requests.Page{ByIndex: &requests.PageByIndex{Document: doc.Document, Index: n}}, Width: 2200, Height: 2200})
	if err != nil {
		return page, bad
	}
	defer render.Cleanup()
	src := render.Result.RenderedImage
	if src == nil || src.Bounds().Empty() || src.Bounds().Dx() > 2201 || src.Bounds().Dy() > 2201 {
		return page, bad
	}
	out := image.NewRGBA(src.Bounds())
	draw.Draw(out, out.Bounds(), src, src.Bounds().Min, draw.Src)
	return filePageImage{out, count.PageCount}, nil
}

func previewPage(ctx context.Context, name string, data []byte, n int) (filePageImage, error) {
	if !canPreview(name) || len(data) == 0 || len(data) > maxRecord {
		return filePageImage{}, errors.New("Для просмотра нужен рисунок или PDF до 32 МиБ")
	}
	if strings.EqualFold(path.Ext(name), ".pdf") {
		return pdfPage(ctx, data, n)
	}
	cfg, format, e := image.DecodeConfig(bytes.NewReader(data))
	if e != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 16384 || cfg.Height > 16384 || cfg.Width*cfg.Height > 24_000_000 {
		return filePageImage{}, errors.New("Рисунок повреждён или превышает 24 мегапикселя")
	}
	switch format {
	case "jpeg", "png", "gif", "webp", "bmp":
	default:
		return filePageImage{}, errors.New("Этот формат изображения не поддерживается")
	}
	im, _, e := image.Decode(bytes.NewReader(data))
	if e != nil {
		return filePageImage{}, errors.New("Не удалось прочитать рисунок")
	}
	return filePageImage{im, 1}, nil
}

func (d *desk) preview(name, endpoint string) {
	c := d.c
	ctx, cancel := context.WithCancel(c.ctx)
	size := d.w.Canvas().Size()
	width, height := min(float32(960), size.Width-100), min(float32(790), size.Height-196)
	area := container.NewStack()
	label := line("", true)
	var data []byte
	var page filePageImage
	var show func(int)
	index, zoom := 0, 0
	prev := button("", theme.NavigateBackIcon(), func() { show(index - 1) })
	next := button("", theme.NavigateNextIcon(), func() { show(index + 1) })
	var paint func()
	plus := button("", theme.ContentAddIcon(), func() { zoom++; paint() })
	minus := button("", theme.ContentRemoveIcon(), func() { zoom--; paint() })
	fit := button("", theme.ZoomFitIcon(), func() { zoom = 0; paint() })
	paint = func() {
		im := canvas.NewImageFromImage(page.pic)
		im.FillMode = canvas.ImageFillContain
		factor := []float32{1, 1.5, 2, 3, 4}[zoom]
		label.SetText(fmt.Sprintf("%d из %d    ·    %.0f %%", index+1, page.count, 100*factor))
		if zoom == 0 {
			set(area, im)
			minus.Disable()
			fit.Disable()
		} else {
			sz := page.pic.Bounds().Size()
			scale := factor * min(width/float32(sz.X), height/float32(sz.Y))
			im.SetMinSize(fyne.NewSize(scale*float32(sz.X), scale*float32(sz.Y)))
			set(area, container.NewScroll(im))
			minus.Enable()
			fit.Enable()
		}
		if zoom < 4 {
			plus.Enable()
		} else {
			plus.Disable()
		}
		if index > 0 {
			prev.Enable()
		} else {
			prev.Disable()
		}
		if index+1 < page.count {
			next.Enable()
		} else {
			next.Disable()
		}
	}
	show = func(n int) {
		for _, b := range []*widget.Button{prev, next, plus, minus, fit} {
			b.Disable()
		}
		set(area, container.NewCenter(hint("Подготовка просмотра…")))
		work(d, func() (filePageImage, error) {
			if data == nil {
				raw, e := c.authorizedContext(ctx, "GET", endpoint, nil)
				if e != nil {
					return filePageImage{}, e
				}
				if e = scan(ctx, fileData{path.Base(name), raw}); e != nil {
					return filePageImage{}, e
				}
				data = raw
			}
			return previewPage(ctx, name, data, n)
		}, func(p filePageImage) {
			if ctx.Err() == nil {
				page = p
				index = n
				paint()
			}
		}, func(e error) {
			if ctx.Err() != nil {
				return
			}
			options := col(wrap(errorLabel(e)), button("Повторить", theme.ViewRefreshIcon(), func() { show(n) }))
			if page.pic != nil {
				options.Add(button("Вернуться к странице", theme.NavigateBackIcon(), paint))
			}
			set(area, container.NewCenter(sized(width-64, 1, options)))
		})
	}
	toolbar := border(nil, nil, row(prev, next), row(minus, fit, plus), label)
	dlg := dialog.NewCustom("Просмотр", "Закрыть", col(line(path.Base(name), true), sized(width, height, area), toolbar), d.w)
	dlg.SetOnClosed(cancel)
	dlg.Show()
	show(0)
}
