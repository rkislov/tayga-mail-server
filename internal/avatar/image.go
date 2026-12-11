package avatar

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"image"
	"image/jpeg"
	"image/png"

	"golang.org/x/image/draw"
)

const MaxBytes = 12 << 20

var (
	ErrFormat     = errors.New("PNG or JPEG required")
	ErrDimensions = errors.New("avatar dimensions exceed 8192 pixels per side or 25 megapixels")
	ErrImage      = errors.New("invalid image")
)

func Normalize(raw []byte) (Image, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || format != "png" && format != "jpeg" {
		return Image{}, ErrFormat
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 8192 || cfg.Height > 8192 || cfg.Width*cfg.Height > 25_000_000 {
		return Image{}, ErrDimensions
	}
	source, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return Image{}, ErrImage
	}
	const size = 256
	dest := image.NewRGBA(image.Rect(0, 0, size, size))
	bounds := source.Bounds()
	crop := min(bounds.Dx(), bounds.Dy())
	x, y := bounds.Min.X+(bounds.Dx()-crop)/2, bounds.Min.Y+(bounds.Dy()-crop)/2
	draw.BiLinear.Scale(dest, dest.Bounds(), source, image.Rect(x, y, x+crop, y+crop), draw.Src, nil)
	var buf bytes.Buffer
	if err = png.Encode(&buf, dest); err != nil {
		return Image{}, err
	}
	sum := sha1.Sum(buf.Bytes())
	return Image{Data: base64.StdEncoding.EncodeToString(buf.Bytes()), Hash: hex.EncodeToString(sum[:])}, nil
}

// JPEG converts a normalized profile picture for Exchange clients.
func (i Image) JPEG(size int) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(i.Data)
	if err != nil {
		return nil, err
	}
	source, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	dest := image.NewRGBA(image.Rect(0, 0, size, size))
	draw.Draw(dest, dest.Bounds(), image.White, image.Point{}, draw.Src)
	draw.BiLinear.Scale(dest, dest.Bounds(), source, source.Bounds(), draw.Over, nil)
	var buf bytes.Buffer
	err = jpeg.Encode(&buf, dest, &jpeg.Options{Quality: 85})
	return buf.Bytes(), err
}
