package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestAPIAuthRangeThumbBatchRenameAndTrash(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	token := "secret-bearer-token"
	srv := NewServer(store, token)
	defer srv.Close()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Auth enforcement: without token -> 401
	resp, err := http.Get(ts.URL + "/api/bootstrap")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	doReq := func(method, path string, body any) *http.Response {
		var r *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		} else {
			r = bytes.NewReader(nil)
		}
		req, _ := http.NewRequest(method, ts.URL+path, r)
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return res
	}

	// 2. Seed a real PNG image + 2 text files into default local drive
	drvCfg := store.ListDrives(false)[0]
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, color.RGBA{R: 59, G: 130, B: 246, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, img)
	_ = os.WriteFile(filepath.Join(drvCfg.RootPath, "photo.png"), pngBuf.Bytes(), 0o644)
	_ = os.WriteFile(filepath.Join(drvCfg.RootPath, "doc1.txt"), []byte("0123456789abcdef"), 0o644)
	_ = os.WriteFile(filepath.Join(drvCfg.RootPath, "doc2.txt"), []byte("second"), 0o644)

	// 3. Thumbnail generation
	thRes := doReq(http.MethodGet, "/api/thumb?driveId="+drvCfg.ID+"&path=/photo.png", nil)
	// Opaque source thumbnails are encoded as JPEG (v1.3); Content-Type must match the bytes.
	if thRes.StatusCode != http.StatusOK || thRes.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("thumb failed: status=%d ct=%s", thRes.StatusCode, thRes.Header.Get("Content-Type"))
	}
	thRes.Body.Close()

	// 4. HTTP 206 Partial Content Range streaming
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/stream?driveId="+drvCfg.ID+"&path=/doc1.txt&token="+token, nil)
	req.Header.Set("Range", "bytes=4-9")
	rngRes, err := http.DefaultClient.Do(req)
	if err != nil || rngRes.StatusCode != http.StatusPartialContent {
		t.Fatalf("range stream expected 206, got %d err=%v", rngRes.StatusCode, err)
	}
	var partBuf bytes.Buffer
	_, _ = partBuf.ReadFrom(rngRes.Body)
	rngRes.Body.Close()
	if partBuf.String() != "456789" {
		t.Fatalf("range body got %q want 456789", partBuf.String())
	}

	// 5. Path traversal rejected on /api/files
	travRes := doReq(http.MethodGet, "/api/files?driveId="+drvCfg.ID+"&path=/../../etc", nil)
	if travRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for traversal, got %d", travRes.StatusCode)
	}
	travRes.Body.Close()

	// 6. Batch rename with sequence template
	brRes := doReq(http.MethodPost, "/api/files/batch-rename", map[string]any{
		"driveId":     drvCfg.ID,
		"paths":       []string{"/doc1.txt", "/doc2.txt"},
		"template":    "Note_{n}",
		"startNumber": 1,
	})
	if brRes.StatusCode != http.StatusOK {
		t.Fatalf("batch-rename failed: %d", brRes.StatusCode)
	}
	brRes.Body.Close()
	if _, err := os.Stat(filepath.Join(drvCfg.RootPath, "Note_001.txt")); err != nil {
		t.Fatalf("Note_001.txt missing after batch rename: %v", err)
	}
}

func TestDashboardReturnsPartialDriveHealthAndTransferSummary(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	token := "dashboard-test-token"
	srv := NewServer(store, token)
	defer srv.Close()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	req, err := http.NewRequest(http.MethodGet, ts.URL+"/api/dashboard", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard status = %d, want 200", resp.StatusCode)
	}
	var payload struct {
		Drives []struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Status string `json:"status"`
			Quota  *struct {
				Total int64 `json:"total"`
			} `json:"quota"`
		} `json:"drives"`
		Summary map[string]any `json:"summary"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Drives) == 0 {
		t.Fatal("dashboard should include the default local drive")
	}
	if payload.Drives[0].Status != "online" {
		t.Fatalf("default local drive status = %q, want online", payload.Drives[0].Status)
	}
	if payload.Drives[0].ID == "" || payload.Drives[0].Name == "" {
		t.Fatalf("drive identity missing: %+v", payload.Drives[0])
	}
	if _, ok := payload.Summary["activeTransfers"]; !ok {
		t.Fatal("dashboard summary missing activeTransfers")
	}
}
