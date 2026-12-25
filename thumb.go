package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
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
	thumbPath := filepath.Join(cacheDir, "thumbs", hex.EncodeToString(h[:12])+".png")
	if b, err := os.ReadFile(thumbPath); err == nil && len(b) > 0 {
		return b, nil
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
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		sy := sb.Min.Y + y*sh/dh
		for x := 0; x < dw; x++ {
			sx := sb.Min.X + x*sw/dw
			r1, g1, b1, a1 := src.At(sx, sy).RGBA()
			dst.SetRGBA(x, y, color.RGBA{
				R: uint8(r1 >> 8),
				G: uint8(g1 >> 8),
				B: uint8(b1 >> 8),
				A: uint8(a1 >> 8),
			})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return nil, err
	}
	_ = os.MkdirAll(filepath.Dir(thumbPath), 0o755)
	_ = os.WriteFile(thumbPath, buf.Bytes(), 0o644)
	return buf.Bytes(), nil
}
