package main

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestV201HistoryLocationAndAuthorization(t *testing.T) {
	st, a, b := seedV17(t)
	s := NewServer(st, "admin")
	defer s.Close()
	dl := t.TempDir()
	file := filepath.Join(dl, "downloaded.txt")
	if e := os.WriteFile(file, []byte("x"), 0600); e != nil {
		t.Fatal(e)
	}
	for _, r := range []TransferRecord{
		{ID: "old-dl", Status: "completed", Direction: "download", LocalPath: file, DriveID: a.ID, RemotePath: "/source/file.txt"},
		{ID: "old-ul", Status: "completed", Direction: "upload", DriveID: a.ID, RemotePath: "/nested/upload.txt", LocalPath: "/old/staging/file"},
		{ID: "old-cross", Status: "completed", Direction: "cross", DriveID: a.ID, RemotePath: "/source/file.txt", TargetDriveID: b.ID, TargetPath: "/destination/file.txt"},
	} {
		if e := st.AddTransferHistory(r); e != nil {
			t.Fatal(e)
		}
	}
	opened := ""
	s.revealFolder = func(p string) error { opened = p; return nil }
	h := s.Handler()
	call := func(id, action, token string, status int) TransferLocation {
		t.Helper()
		r := httptest.NewRequest("POST", "http://127.0.0.1/api/transfers/"+id+"/"+action, strings.NewReader(`{"path":"/arbitrary-path"}`))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s status %d: %s", id, action, w.Code, w.Body.String())
		}
		var out TransferLocation
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}
	call("old-dl", "reveal", "wrong", 401)
	call("missing", "reveal", "admin", 404)
	if l := call("old-ul", "location", "admin", 200); l.DriveID != a.ID || l.Directory != "/nested" || l.FilePath != "/nested/upload.txt" {
		t.Fatal(l)
	}
	if l := call("old-cross", "location", "admin", 200); l.DriveID != b.ID || l.Directory != "/destination" {
		t.Fatal(l)
	}
	if l := call("old-dl", "reveal", "admin", 200); l.Directory != dl || opened != dl || l.FileMissing {
		t.Fatal(l, opened)
	}
	if e := os.Remove(file); e != nil {
		t.Fatal(e)
	}
	if l := call("old-dl", "location", "admin", 200); !l.FileMissing || l.DirectoryMissing {
		t.Fatal(l)
	}
	s.revealFolder = nil
	call("old-dl", "reveal", "admin", 409)
	if e := st.DeleteDrive(b.ID); e != nil {
		t.Fatal(e)
	}
	call("old-cross", "location", "admin", 409)
}
func TestV201PartialBatchesAndManagedStaging(t *testing.T) {
	st, a, _ := seedV17(t)
	s := NewServer(st, "admin")
	defer s.Close()
	if e := os.WriteFile(filepath.Join(a.RootPath, "already.txt"), []byte("original"), 0600); e != nil {
		t.Fatal(e)
	}
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	_ = m.WriteField("driveId", a.ID)
	_ = m.WriteField("path", "/")
	for _, name := range []string{"already.txt", "fresh.txt"} {
		f, e := m.CreateFormFile("files", name)
		if e != nil {
			t.Fatal(e)
		}
		f.Write([]byte("new data"))
	}
	m.Close()
	r := httptest.NewRequest("POST", "http://127.0.0.1/api/files/upload", &b)
	r.Header.Set("Authorization", "Bearer admin")
	r.Header.Set("Content-Type", m.FormDataContentType())
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	var out struct {
		Transfers []TransferRecord
		Failures  []TransferFailure
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Transfers) != 1 || len(out.Failures) != 1 {
		t.Fatal(w.Code, w.Body.String())
	}
	task := out.Transfers[0]
	if h := waitTransfer(t, s.transfers, task.ID); h.Status != "completed" {
		t.Fatal(h)
	}
	for i := 0; i < 100; i++ {
		if _, e := os.Stat(task.LocalPath); os.IsNotExist(e) {
			break
		}
		time.Sleep(time.Millisecond * 10)
		if i == 99 {
			t.Fatal("staging not cleaned")
		}
	}
	if data, _ := os.ReadFile(filepath.Join(a.RootPath, "already.txt")); string(data) != "original" {
		t.Fatal("overwritten")
	}
	if data, _ := os.ReadFile(filepath.Join(a.RootPath, "fresh.txt")); string(data) != "new data" {
		t.Fatal("missing fresh upload")
	}
	dest := t.TempDir()
	q, _ := json.Marshal(map[string]any{"driveId": a.ID, "paths": []string{"/missing.txt", "/fresh.txt"}, "localDir": dest})
	r = httptest.NewRequest("POST", "http://127.0.0.1/api/transfers/download", bytes.NewReader(q))
	r.Header.Set("Authorization", "Bearer admin")
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	out.Transfers = nil
	out.Failures = nil
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Transfers) != 1 || len(out.Failures) != 1 {
		t.Fatal(w.Code, w.Body.String())
	}
	if h := waitTransfer(t, s.transfers, out.Transfers[0].ID); h.Status != "completed" {
		t.Fatal(h)
	}
	if data, _ := os.ReadFile(filepath.Join(dest, "fresh.txt")); string(data) != "new data" {
		t.Fatal("download mismatch")
	}
}
func TestV201UploadRecoveryAndEnglishAssets(t *testing.T) {
	st, a, _ := seedV17(t)
	s := NewServer(st, "admin")
	dir := filepath.Join(st.DataDir(), "staging")
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	p := filepath.Join(dir, "ul-recovery")
	if e := os.WriteFile(p, []byte("abc"), 0600); e != nil {
		t.Fatal(e)
	}
	slots := st.GetSettings().MaxConcurrent
	for i := 0; i < slots; i++ {
		if !s.transfers.sem.Acquire(context.Background()) {
			t.Fatal("slot")
		}
	}
	rec, e := s.transfers.EnqueueStagedUpload(a.ID, "/recovered.txt", p, 3)
	if e != nil {
		t.Fatal(e)
	}
	s.Close()
	s = NewServer(st, "admin")
	defer s.Close()
	active, _ := s.transfers.List()
	if len(active) != 1 || active[0].ID != rec.ID || active[0].Status != "failed" {
		t.Fatal(active)
	}
	if e = s.transfers.Retry(rec.ID); e != nil {
		t.Fatal(e)
	}
	if j := waitTransfer(t, s.transfers, rec.ID); j.Status != "completed" {
		t.Fatal(j)
	}
	settings := st.GetSettings()
	settings.Language = "en"
	if e = st.SaveSettings(settings); e != nil {
		t.Fatal(e)
	}
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/", nil)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "/en-app.js") || !strings.Contains(w.Body.String(), "Dashboard") || strings.Contains(w.Body.String(), "总览仪表盘") {
		t.Fatal("English assets missing")
	}
}
