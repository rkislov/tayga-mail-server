package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

type remotePictures struct {
	sources                 map[string]string
	photos                  []image.Image
	problem                 string
	more, capped, linkLimit bool
	pixels, encoded         int
}

func remoteSource(src string) bool {
	if !mailImageHTTPS(src) {
		return false
	}
	u, _ := url.Parse(src)
	if u.Port() != "" && u.Port() != "443" {
		return false
	}
	path := strings.ToLower(u.Path)
	for _, marker := range []string{"/pixel.", "/open.gif", "/beacon", "/track/open", "/tracking-pixel", "/spacer.gif"} {
		if strings.Contains(path, marker) {
			return false
		}
	}
	return true
}

// Dial the validated address itself. No second DNS lookup, account headers,
// cookie jar, proxy credentials or client connection pool from the mail API.
func pictureDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || port != "443" {
		return nil, errors.New("Недопустимый адрес")
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	var dial net.Dialer
	for _, ip := range ips {
		ip = ip.Unmap()
		if !publicPictureIP(ip) {
			continue
		}
		conn, e := dial.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if e == nil {
			return conn, nil
		}
		err = e
	}
	if err == nil {
		err = errors.New("Локальный адрес запрещён")
	}
	return nil, err
}

var reservedNets = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("2002::/16"),
}

func publicPictureIP(ip netip.Addr) bool {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" {
		return false
	}
	for _, network := range reservedNets {
		if network.Contains(ip) {
			return false
		}
	}
	return true
}

func pictureClient() *http.Client {
	return &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{DialContext: pictureDial, MaxResponseHeaderBytes: 64 << 10}, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		r.Header.Del("Referer")
		if len(via) > 4 || !remoteSource(r.URL.String()) {
			return http.ErrUseLastResponse
		}
		return nil
	}}
}

func fetchPicture(ctx context.Context, c *http.Client, src string) (image.Image, string, string) {
	req, err := http.NewRequestWithContext(ctx, "GET", src, nil)
	if err != nil || !remoteSource(src) {
		return nil, "", "Недопустимая ссылка"
	}
	req.Header.Set("Accept", "image/jpeg,image/png,image/webp,image/gif")
	res, err := c.Do(req)
	if err != nil {
		return nil, "", "Сайт недоступен. Проверьте сеть"
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, "", fmt.Sprintf("Сайт вернул HTTP %d", res.StatusCode)
	}
	const limit = 2 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, "", "Загрузка прервалась"
	}
	if len(data) > limit {
		return nil, "", "Файл больше 2 МиБ"
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width < 2 || cfg.Height < 2 || cfg.Width > 4096 || cfg.Height > 4096 || cfg.Width*cfg.Height > mailPhotoPixels {
		return nil, "", "Формат или размер не поддерживается"
	}
	im, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", "Повреждённое изображение"
	}
	var buf bytes.Buffer
	if format == "jpeg" || cfg.Width*cfg.Height > 500000 {
		format = "jpeg"
		err = jpeg.Encode(&buf, im, &jpeg.Options{Quality: 88})
	} else {
		format = "png"
		err = png.Encode(&buf, im)
	}
	if err != nil || buf.Len() > limit {
		return nil, "", "Не удалось обработать файл"
	}
	return im, "data:image/" + format + ";base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), ""
}

func loadPictures(ctx context.Context, raw string, c *http.Client) *remotePictures {
	return pictureBatch(ctx, raw, c, nil, false)
}

const (
	pictureBatchSize = 24
	pictureLimit     = 72
)

// A second batch requires a new click in the same open message. Keep the
// cumulative byte and pixel budgets and never request an already loaded URL.
func pictureBatch(ctx context.Context, raw string, c *http.Client, previous *remotePictures, retry bool) *remotePictures {
	ctx, cancel := context.WithTimeout(ctx, 22*time.Second)
	defer cancel()
	defer c.CloseIdleConnections()
	result := &remotePictures{sources: map[string]string{}}
	if previous != nil {
		if previous.capped {
			return previous
		}
		*result = *previous
		result.sources = maps.Clone(previous.sources)
		result.photos = append([]image.Image(nil), previous.photos...)
		if retry {
			result.problem = ""
		} else {
			result.more = false
		}
	}
	var urls []string
	seen := map[string]bool{}
	scanMailImages(raw, func(src string) bool {
		if !remoteSource(src) || seen[src] {
			return false
		}
		uri, asked := result.sources[src]
		if asked != retry || uri != "" {
			return false
		}
		if !retry && len(result.sources) >= pictureLimit {
			result.linkLimit = true
			return true
		}
		if len(urls) >= pictureBatchSize {
			if retry {
				result.problem = "Остались незагруженные картинки"
			} else {
				result.more = true
			}
			return true
		}
		seen[src] = true
		result.sources[src] = ""
		urls = append(urls, src)
		return false
	})
	if len(result.sources) == 0 {
		result.problem = "Нет разрешённых ссылок HTTPS"
		return result
	}
	for len(urls) > 0 && ctx.Err() == nil {
		batch := urls[:min(4, len(urls))]
		urls = urls[len(batch):]
		var wg sync.WaitGroup
		var photos [4]image.Image
		var uri, reason [4]string
		for i, src := range batch {
			wg.Go(func() { photos[i], uri[i], reason[i] = fetchPicture(ctx, c, src) })
		}
		wg.Wait()
		for i, src := range batch {
			if photos[i] == nil {
				result.problem = reason[i]
				continue
			}
			b := photos[i].Bounds()
			result.pixels += b.Dx() * b.Dy()
			result.encoded += len(uri[i])
			if result.pixels > 12000000 || result.encoded > 12<<20 {
				result.capped = true
				result.more = false
				result.problem = "Достигнут лимит размера письма"
				return result
			}
			result.photos = append(result.photos, photos[i])
			result.sources[src] = uri[i]
		}
	}
	if ctx.Err() != nil {
		result.problem = "Время загрузки истекло"
	}
	return result
}
