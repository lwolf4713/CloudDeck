package main

import (
	"bytes"
	"clouddeck/drivers"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestV21FolderCopyMoveDownloadAndRecovery(t *testing.T) {
	st, a, b := seedV17(t)
	s := NewServer(st, "admin")
	root := filepath.Join(a.RootPath, "album")
	if e := os.MkdirAll(filepath.Join(root, "empty"), 0755); e != nil {
		t.Fatal(e)
	}
	if e := os.MkdirAll(filepath.Join(root, "nested"), 0755); e != nil {
		t.Fatal(e)
	}
	data := []byte("verified folder bytes")
	if e := os.WriteFile(filepath.Join(root, "nested", "track.txt"), data, 0600); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < st.GetSettings().MaxConcurrent; i++ {
		if !s.transfers.sem.Acquire(context.Background()) {
			t.Fatal("slot")
		}
	}
	tasks, e := s.transfers.EnqueueCross(context.Background(), CrossDriveRequest{DriveID: a.ID, TargetDriveID: b.ID, Paths: []string{"/album"}, TargetDir: "/"})
	if e != nil || len(tasks) != 1 || !tasks[0].IsFolder {
		t.Fatal(tasks, e)
	}
	id := tasks[0].ID
	s.Close()
	s = NewServer(st, "admin")
	defer s.Close()
	if len(st.PendingCross()) != 1 {
		t.Fatal("missing persisted cross record")
	}
	if e = os.MkdirAll(filepath.Join(b.RootPath, "album", "nested"), 0755); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(b.RootPath, "album", "nested", "track.txt"), data, 0600); e != nil {
		t.Fatal(e)
	}
	if e = s.transfers.Retry(id); e != nil {
		t.Fatal(e)
	}
	if r := waitTransfer(t, s.transfers, id); r.Status != "completed" {
		t.Fatal(r)
	}
	if _, e = os.Stat(filepath.Join(b.RootPath, "album", "empty")); e != nil {
		t.Fatal(e)
	}
	if len(st.PendingCross()) != 0 {
		t.Fatal("pending record not cleared")
	}
	dest := t.TempDir()
	rec, e := s.transfers.EnqueueDownload(b.ID, "/album", dest)
	if e != nil {
		t.Fatal(e)
	}
	if r := waitTransfer(t, s.transfers, rec.ID); r.Status != "completed" {
		t.Fatal(r)
	}
	got, e := os.ReadFile(filepath.Join(dest, "album", "nested", "track.txt"))
	if e != nil || !bytes.Equal(got, data) {
		t.Fatal(got, e)
	}
	if _, e = os.Stat(filepath.Join(dest, "album", "empty")); e != nil {
		t.Fatal(e)
	}
	loc, e := s.transferLocation(rec.ID)
	if e != nil || loc.Directory != filepath.Join(dest, "album") || loc.FileMissing {
		t.Fatal(loc, e)
	}
	if e = os.Rename(root, filepath.Join(a.RootPath, "movealbum")); e != nil {
		t.Fatal(e)
	}
	tasks, e = s.transfers.EnqueueCross(context.Background(), CrossDriveRequest{DriveID: a.ID, TargetDriveID: b.ID, Paths: []string{"/movealbum"}, TargetDir: "/", Move: true, ConfirmMove: true})
	if e != nil {
		t.Fatal(e)
	}
	if r := waitTransfer(t, s.transfers, tasks[0].ID); r.Status != "completed" {
		t.Fatal(r)
	}
	if _, e = os.Stat(filepath.Join(a.RootPath, "movealbum")); !os.IsNotExist(e) {
		t.Fatal("source not trashed")
	}
	drv, _ := s.getDriver(a.ID)
	trash, e := drv.ListTrash(context.Background())
	if e != nil || len(trash) != 1 {
		t.Fatal(trash, e)
	}
	if e = drv.RestoreTrash(context.Background(), trash[0].ID); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(filepath.Join(a.RootPath, "movealbum", "nested", "track.txt")); e != nil {
		t.Fatal(e)
	}
}
func TestV21ResumableLocalUpload(t *testing.T) {
	root := t.TempDir()
	drv, e := drivers.NewLocalDriver(drivers.DriveConfig{RootPath: root})
	if e != nil {
		t.Fatal(e)
	}
	data := []byte("abcdefghij")
	if e = os.WriteFile(filepath.Join(root, ".clouddeck_tmp_ul-0123456789ab.part"), data[:4], 0600); e != nil {
		t.Fatal(e)
	}
	var observed int64 = -1
	if e = drv.UploadResumable(context.Background(), "/file.txt", "ul-0123456789ab", bytes.NewReader(data), int64(len(data)), func(r io.Reader, n int64) io.Reader { observed = n; return r }); e != nil {
		t.Fatal(e)
	}
	if observed != 4 {
		t.Fatalf("resume offset=%d", observed)
	}
	b, _ := os.ReadFile(filepath.Join(root, "file.txt"))
	if !bytes.Equal(b, data) {
		t.Fatal(b)
	}
}
func TestV21IndexDiffAndPluginRegistry(t *testing.T) {
	st, a, _ := seedV17(t)
	s := NewServer(st, "admin")
	defer s.Close()
	p := filepath.Join(a.RootPath, "old.txt")
	os.WriteFile(p, []byte("before"), 0600)
	if e := s.index.Start(a.ID, true); e != nil {
		t.Fatal(e)
	}
	waitIndex(t, s.index)
	os.Remove(p)
	os.WriteFile(filepath.Join(a.RootPath, "new.txt"), []byte("after"), 0600)
	if e := s.index.Start(a.ID, true); e != nil {
		t.Fatal(e)
	}
	waitIndex(t, s.index)
	for q, n := range map[string]int64{"before": 0, "after": 1} {
		r, e := s.index.Search(context.Background(), IndexQuery{Query: q}, nil)
		if e != nil || r.Total != n {
			t.Fatal(q, r, e)
		}
	}
	plugin := RecipePlugin{ID: "test-plugin", Name: "Search tools", Version: "1.0.0", Presets: []PluginPreset{{Name: "Text", Query: IndexQuery{Category: "doc"}}}}
	call := func(body any, code int) {
		t.Helper()
		b, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", "http://127.0.0.1/api/extensions", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer admin")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != code {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	call(map[string]any{"action": "install", "plugin": plugin}, 200)
	if len(s.plugins.folders()) != 0 {
		t.Fatal("automatic activation")
	}
	call(map[string]any{"action": "toggle", "id": plugin.ID, "enabled": true}, 200)
	if len(s.plugins.folders()) != 1 {
		t.Fatal("missing plugin preset")
	}
	call(map[string]any{"action": "remove", "id": plugin.ID}, 200)
	if len(s.plugins.folders()) != 0 {
		t.Fatal("plugin not removed")
	}
}
func TestV21MediaGrantAndUpdateValidation(t *testing.T) {
	st, a, _ := seedV17(t)
	s := NewServer(st, "admin")
	defer s.Close()
	os.WriteFile(filepath.Join(a.RootPath, "song.mp3"), []byte("test bytes"), 0600)
	raw, _ := json.Marshal(map[string]string{"driveId": a.ID, "path": "/song.mp3"})
	req := httptest.NewRequest("POST", "http://127.0.0.1/api/media/link", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer admin")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var v map[string]string
	json.Unmarshal(w.Body.Bytes(), &v)
	u, e := url.Parse(v["url"])
	if e != nil {
		t.Fatal(e)
	}
	token := u.Query().Get("token")
	if token == "" || token == "admin" {
		t.Fatal("unsafe token")
	}
	for _, test := range []struct {
		p      string
		status int
	}{{u.RequestURI(), 200}, {"/api/stream?driveId=" + a.ID + "&path=/other.mp3&token=" + token, 401}, {"/api/bootstrap?token=" + token, 401}, {"/api/media/transcode?token=" + token, 401}} {
		req = httptest.NewRequest("GET", "http://127.0.0.1"+test.p, nil)
		w = httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != test.status {
			t.Fatal(test, w.Code)
		}
	}
	if ok, e := newerVersion("1.9", "v1.10"); !ok || e != nil {
		t.Fatal(ok, e)
	}
	if ok, e := newerVersion("1.9", "v2.0"); !ok || e != nil {
		t.Fatal(ok, e)
	}
	if ok, e := newerVersion("1.9", "v1.9.1"); !ok || e != nil {
		t.Fatal(ok, e)
	}
	if ok, e := newerVersion("1.9", "v1.9"); ok || e != nil {
		t.Fatal(ok, e)
	}
	if ok, e := newerVersion("1.9", "v1.8"); ok || e != nil {
		t.Fatal(ok, e)
	}
	if ok, e := newerVersion("2.1.0", "v2.10.0"); !ok || e != nil {
		t.Fatal(ok, e)
	}
	if ok, e := newerVersion("2.1.0", "v2.0.9"); ok || e != nil {
		t.Fatal(ok, e)
	}
	if _, e := newerVersion("1.9", "v2.0-beta"); e == nil {
		t.Fatal("prerelease accepted")
	}
	if safeUpdateURL("http://localhost") || safeUpdateURL("https://u:p@example.com") {
		t.Fatal("unsafe URL")
	}
}
func TestV21BootstrapNoProviderWait(t *testing.T) {
	st, _, _ := seedV17(t)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("bootstrap contacted provider")
		time.Sleep(time.Second)
		w.WriteHeader(503)
	}))
	defer slow.Close()
	_, e := st.UpsertDrive(drivers.DriveConfig{Name: "Slow", Type: "webdav", Endpoint: slow.URL, AllowPrivate: true})
	if e != nil {
		t.Fatal(e)
	}
	s := NewServer(st, "admin")
	defer s.Close()
	req := httptest.NewRequest("GET", "http://127.0.0.1/api/bootstrap", nil)
	req.Header.Set("Authorization", "Bearer admin")
	w := httptest.NewRecorder()
	start := time.Now()
	s.Handler().ServeHTTP(w, req)
	if w.Code != 200 || time.Since(start) > 750*time.Millisecond {
		t.Fatal(w.Code, time.Since(start))
	}
}
func TestV21FFmpegTranscode(t *testing.T) {
	ff, e := exec.LookPath("ffmpeg")
	if e != nil {
		t.Skip("FFmpeg not installed")
	}
	st, a, _ := seedV17(t)
	s := NewServer(st, "admin")
	defer s.Close()
	s.desktopMode = true
	settings := st.GetSettings()
	settings.FFmpegEnabled = true
	settings.FFmpegPath = ff
	if e = st.SaveSettings(settings); e != nil {
		t.Fatal(e)
	}
	p := filepath.Join(a.RootPath, "sample.mkv")
	cmd := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "color=c=blue:s=64x64:r=12", "-t", "1", "-c:v", "libx264", "-threads", "1", p)
	if b, e := cmd.CombinedOutput(); e != nil {
		t.Skipf("source encoding unavailable: %s", b)
	}
	req := httptest.NewRequest("GET", "http://127.0.0.1/api/media/transcode?driveId="+a.ID+"&path=/sample.mkv", nil)
	req.Header.Set("Authorization", "Bearer admin")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte("ftyp")) || !bytes.Contains(w.Body.Bytes(), []byte("moof")) {
		t.Fatalf("status=%d, %s", w.Code, strings.TrimSpace(w.Body.String()[:min(150, w.Body.Len())]))
	}
}

func TestV19SettingsValidationAndMediaCustomPath(t *testing.T) {
	st, _, _ := seedV17(t)
	s := NewServer(st, "admin")
	defer s.Close()

	// Invalid mirror URL must return 400 Bad Request, not 500
	badBody, _ := json.Marshal(map[string]any{
		"updateSource": "mirror",
		"updateMirror": "http://localhost/releases/latest",
	})
	req := httptest.NewRequest("POST", "http://127.0.0.1/api/settings", bytes.NewReader(badBody))
	req.Header.Set("Authorization", "Bearer admin")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid mirror URL, got %d: %s", w.Code, w.Body.String())
	}

	// Custom player executable path should be reflected by /api/media/status
	fakeVLC := filepath.Join(t.TempDir(), "fake-vlc")
	if err := os.WriteFile(fakeVLC, []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	okBody, _ := json.Marshal(map[string]any{
		"videoPlayer":     "vlc",
		"videoExecutable": fakeVLC,
		"maxConcurrent":   99,
		"autoLockMinutes": 0,
	})
	req = httptest.NewRequest("POST", "http://127.0.0.1/api/settings", bytes.NewReader(okBody))
	req.Header.Set("Authorization", "Bearer admin")
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 saving settings, got %d: %s", w.Code, w.Body.String())
	}
	saved := st.GetSettings()
	if saved.MaxConcurrent != 5 || saved.AutoLockMinutes != 15 {
		t.Fatalf("settings not clamped properly: %+v", saved)
	}

	req = httptest.NewRequest("GET", "http://127.0.0.1/api/media/status", nil)
	req.Header.Set("Authorization", "Bearer admin")
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("media status failed: %d", w.Code)
	}
	var ms map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &ms); err != nil {
		t.Fatal(err)
	}
	vlcInfo, _ := ms["vlc"].(map[string]any)
	if vlcInfo["available"] != true || vlcInfo["path"] != fakeVLC {
		t.Fatalf("expected custom vlc path to be detected, got %+v", vlcInfo)
	}
}
