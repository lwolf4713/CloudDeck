package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
)

func generateThumbnail(cacheDir, cacheKey string, r io.Reader, maxDim int) ([]byte, error) {
	if maxDim <= 0 || maxDim > 640 {
		maxDim = 320
	}
	h := sha256.Sum256([]byte(cacheKey))
	base := filepath.Join(cacheDir, "thumbs", hex.EncodeToString(h[:12]))
	for _, ext := range []string{".jpg", ".png"} {
		if b, err := os.ReadFile(base + ext); err == nil && len(b) > 0 {
			return b, nil
		}
	}
	src, _, err := image.Decode(io.LimitReader(r, 25<<20))
	if err != nil {
		return nil, err
	}
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw <= 0 || sh <= 0 {
		return nil, image.ErrFormat
	}
	dw, dh := sw, sh
	if sw > maxDim || sh > maxDim {
		if sw >= sh {
			dw = maxDim
			dh = max(1, sh*maxDim/sw)
		} else {
			dh = maxDim
			dw = max(1, sw*maxDim/sh)
		}
	}

	dst, hasAlpha := resizeBilinear(src, dw, dh)

	var buf bytes.Buffer
	ext := ".jpg"
	if hasAlpha {
		ext = ".png"
		if err := png.Encode(&buf, dst); err != nil {
			return nil, err
		}
	} else {
		if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 82}); err != nil {
			return nil, err
		}
	}
	outPath := base + ext
	if err := os.MkdirAll(filepath.Dir(outPath), 0o700); err == nil {
		_ = atomicWriteFile(outPath, buf.Bytes(), 0o600)
	}
	return buf.Bytes(), nil
}

// resizeBilinear 纯 Go 双线性缩放，同时检测是否存在半透明像素。
func resizeBilinear(src image.Image, dw, dh int) (*image.RGBA, bool) {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	hasAlpha := false

	xRatio := float64(sw) / float64(dw)
	yRatio := float64(sh) / float64(dh)
	for y := 0; y < dh; y++ {
		fy := (float64(y)+0.5)*yRatio - 0.5
		if fy < 0 {
			fy = 0
		}
		y0 := int(fy)
		y1 := y0 + 1
		if y1 >= sh {
			y1 = sh - 1
		}
		wy := fy - float64(y0)
		sy0, sy1 := sb.Min.Y+y0, sb.Min.Y+y1

		for x := 0; x < dw; x++ {
			fx := (float64(x)+0.5)*xRatio - 0.5
			if fx < 0 {
				fx = 0
			}
			x0 := int(fx)
			x1 := x0 + 1
			if x1 >= sw {
				x1 = sw - 1
			}
			wx := fx - float64(x0)
			sx0, sx1 := sb.Min.X+x0, sb.Min.X+x1

			r00, g00, b00, a00 := src.At(sx0, sy0).RGBA()
			r10, g10, b10, a10 := src.At(sx1, sy0).RGBA()
			r01, g01, b01, a01 := src.At(sx0, sy1).RGBA()
			r11, g11, b11, a11 := src.At(sx1, sy1).RGBA()

			blend := func(c00, c10, c01, c11 uint32) uint8 {
				top := float64(c00)*(1-wx) + float64(c10)*wx
				bot := float64(c01)*(1-wx) + float64(c11)*wx
				val := (top*(1-wy) + bot*wy) / 257.0
				if val < 0 {
					return 0
				}
				if val > 255 {
					return 255
				}
				return uint8(val + 0.5)
			}

			a := blend(a00, a10, a01, a11)
			if a < 250 {
				hasAlpha = true
			}
			dst.SetRGBA(x, y, color.RGBA{
				R: blend(r00, r10, r01, r11),
				G: blend(g00, g10, g01, g11),
				B: blend(b00, b10, b01, b11),
				A: a,
			})
		}
	}
	return dst, hasAlpha
}
