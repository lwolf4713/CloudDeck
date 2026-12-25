package main

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseMediaFilenamePreservesEditionsAndTrimsYear(t *testing.T) {
	cases := []struct {
		name string
		want string
		year string
	}{
		{"Blade Runner (Director's Cut).mkv", "Blade Runner (Director's Cut)", ""},
		{"Alien (Remastered).mp4", "Alien (Remastered)", ""},
		{"Dune.Part.Two.(2024).2160p.mkv", "Dune Part Two", "2024"},
		{"Movie (Director's Cut) (2024).mkv", "Movie (Director's Cut)", "2024"},
		{"沙丘2 (2024).mkv", "沙丘2", "2024"},
		{"[MovieSite.com] Interstellar.2014.2160p.BluRay.HDR.HEVC.中字.mkv", "Interstellar", "2014"},
	}
	for _, tc := range cases {
		m := ParseMediaFilename(tc.name)
		if m.CleanTitle != tc.want || m.Year != tc.year {
			t.Errorf("ParseMediaFilename(%q) title=%q year=%q, want title=%q year=%q", tc.name, m.CleanTitle, m.Year, tc.want, tc.year)
		}
		if strings.ContainsAny(m.CleanTitle, "([【") && !strings.Contains(tc.want, "(") {
			t.Errorf("ParseMediaFilename(%q) left a stray bracket: %q", tc.name, m.CleanTitle)
		}
	}
}

func TestGenerateThumbnailJPEGAndPNGAndAPIContentType(t *testing.T) {
	cache := t.TempDir()

	opaque := image.NewRGBA(image.Rect(0, 0, 80, 40))
	for y := 0; y < 40; y++ {
		for x := 0; x < 80; x++ {
			opaque.Set(x, y, color.RGBA{R: uint8(x * 3), G: uint8(y * 5), B: 180, A: 255})
		}
	}
	var opaquePNG bytes.Buffer
	if err := png.Encode(&opaquePNG, opaque); err != nil {
		t.Fatal(err)
	}
	jpg, err := generateThumbnail(cache, "opaque-key", bytes.NewReader(opaquePNG.Bytes()), 320)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(jpg)); err != nil {
		t.Fatalf("opaque thumbnail is not valid JPEG: %v", err)
	}
	if ct := http.DetectContentType(jpg); ct != "image/jpeg" {
		t.Fatalf("opaque thumbnail detected as %s", ct)
	}

	trans := image.NewNRGBA(image.Rect(0, 0, 48, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 48; x++ {
			a := uint8(255)
			if x < 24 {
				a = 80
			}
			trans.SetNRGBA(x, y, color.NRGBA{R: 220, G: 40, B: 40, A: a})
		}
	}
	var transPNG bytes.Buffer
	if err := png.Encode(&transPNG, trans); err != nil {
		t.Fatal(err)
	}
	pngBytes, err := generateThumbnail(cache, "alpha-key", bytes.NewReader(transPNG.Bytes()), 320)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatalf("transparent thumbnail is not valid PNG: %v", err)
	}
	if ct := http.DetectContentType(pngBytes); ct != "image/png" {
		t.Fatalf("transparent thumbnail detected as %s", ct)
	}
	_, _, _, a := decoded.At(4, 4).RGBA()
	if a>>8 >= 250 {
		t.Fatalf("expected semi-transparent pixel to stay transparent, alpha=%d", a>>8)
	}

	// Cached result is reused.
	again, err := generateThumbnail(cache, "opaque-key", bytes.NewReader([]byte("not-an-image")), 320)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, jpg) {
		t.Fatal("cached JPEG thumbnail was not reused")
	}

	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	token := "secret-bearer-token"
	srv := NewServer(store, token)
	defer srv.Close()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	drv := store.ListDrives(false)[0]
	if err := os.WriteFile(filepath.Join(drv.RootPath, "opaque.png"), opaquePNG.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(drv.RootPath, "alpha.png"), transPNG.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	check := func(p, wantCT string) {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/thumb?driveId="+drv.ID+"&path="+p, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s status %d body %s", p, res.StatusCode, body)
		}
		if got := res.Header.Get("Content-Type"); got != wantCT {
			t.Fatalf("%s Content-Type %s, want %s", p, got, wantCT)
		}
		if got := http.DetectContentType(body); got != wantCT {
			t.Fatalf("%s body detected as %s, want %s", p, got, wantCT)
		}
	}
	check("/opaque.png", "image/jpeg")
	check("/alpha.png", "image/png")
}
