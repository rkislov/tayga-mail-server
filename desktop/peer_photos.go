package main

import (
	"context"
	"image"
	"net/url"
	"regexp"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"golang.org/x/image/draw"
)

var chatUserID = regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")

func chatPhotoPath(id string) string {
	if !chatUserID.MatchString(id) {
		return ""
	}
	return mm + "users/" + id + "/image"
}
func directoryPhotoPath(email string) string {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || len(email) > 320 || !strings.Contains(email, "@") {
		return ""
	}
	return api + "me/avatar?email=" + url.QueryEscape(email)
}

type peerPhotos struct {
	ctx     context.Context
	cancel  context.CancelFunc
	slots   chan struct{}
	cache   map[string]image.Image
	pending map[string][]*fyne.Container
}

// The cache belongs to one open section, never the vault or another account.
// All cache and widget updates run on the Fyne event loop.
func (d *desk) resetPhotos() {
	d.clearPhotos()
	if d.c == nil || d.c.offline {
		return
	}
	ctx, cancel := context.WithCancel(d.c.ctx)
	d.photos = &peerPhotos{ctx: ctx, cancel: cancel, slots: make(chan struct{}, 4), cache: map[string]image.Image{}, pending: map[string][]*fyne.Container{}}
}
func (d *desk) clearPhotos() {
	if d.photos != nil {
		d.photos.cancel()
		d.photos = nil
	}
}
func photoView(im image.Image) obj {
	view := canvas.NewImageFromImage(im)
	view.FillMode = canvas.ImageFillContain
	return view
}

func (c *client) fetchPhoto(ctx context.Context, path string) image.Image {
	ctx, stop := context.WithTimeout(ctx, 7*time.Second)
	defer stop()
	data, err := c.authorizedContext(ctx, "GET", path, nil)
	if err != nil || ctx.Err() != nil {
		return nil
	}
	src := circlePhoto(data)
	if src == nil || src.Bounds().Dx() <= 128 {
		return src
	}
	thumb := image.NewRGBA(image.Rect(0, 0, 128, 128))
	draw.BiLinear.Scale(thumb, thumb.Bounds(), src, src.Bounds(), draw.Src, nil)
	return thumb
}

func (p *peerPhotos) finish(path string, photo image.Image) {
	boxes := p.pending[path]
	delete(p.pending, path)
	if p.ctx.Err() != nil {
		return
	}
	if len(p.cache) >= 128 {
		for k := range p.cache {
			delete(p.cache, k)
			break
		}
	}
	p.cache[path] = photo
	if photo != nil {
		for _, box := range boxes {
			set(box, photoView(photo))
		}
	}
}

func (d *desk) peerPhoto(path, name string, size float32) obj {
	placeholder := func() obj { return initialBadge(first(monogram(name), "?"), size*.39) }
	p, c := d.photos, d.c
	if path == "" || p == nil || p.ctx.Err() != nil {
		return placeholder()
	}
	if photo, ok := p.cache[path]; ok {
		if photo == nil {
			return placeholder()
		}
		return photoView(photo)
	}
	// A recycled list row gets a new box, so a late reply can only change
	// the old box. The header and all posts share the same request.
	box := container.NewStack(placeholder())
	if waiting, ok := p.pending[path]; ok {
		p.pending[path] = append(waiting, box)
		return box
	}
	p.pending[path] = []*fyne.Container{box}
	go func() {
		select {
		case <-p.ctx.Done():
			return
		case p.slots <- struct{}{}:
		}
		photo := c.fetchPhoto(p.ctx, path)
		<-p.slots
		if p.ctx.Err() == nil {
			fyne.Do(func() { p.finish(path, photo) })
		}
	}()
	return box
}
