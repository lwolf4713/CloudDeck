package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	xunicode "golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"

	"clouddeck/drivers"
)

type mockSyncDriver struct {
	drivers.Driver
	failSubdir string
	deleted    []string
	mu         sync.Mutex
}

func (m *mockSyncDriver) Type() string { return "mock" }
func (m *mockSyncDriver) List(ctx context.Context, dir string) ([]drivers.FileEntry, error) {
	if dir == "/" {
		return []drivers.FileEntry{
			{Name: "important.txt", Path: "/important.txt", Size: 10, IsDir: false},
			{Name: "sub", Path: "/sub", IsDir: true},
		}, nil
	}
	if dir == m.failSubdir {
		return nil, errors.New("simulated remote network timeout")
	}
	return nil, nil
}
func (m *mockSyncDriver) Delete(ctx context.Context, p string, permanent bool) error {
	m.mu.Lock()
	m.deleted = append(m.deleted, p)
	m.mu.Unlock()
	return nil
}

func TestSyncMirrorAbortsDeleteOnRemoteScanError(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	localDir := t.TempDir()
	mock := &mockSyncDriver{failSubdir: "/sub"}
	se := NewSyncEngine(store, func(string) (drivers.Driver, error) { return mock, nil })
	defer se.Stop()

	_, err = se.Execute(context.Background(), SyncTask{
		ID:        "sync-mirror-err",
		Name:      "MirrorSafety",
		LocalDir:  localDir,
		DriveID:   "mock",
		RemoteDir: "/",
		Mode:      "mirror",
	}, false)
	if err == nil {
		t.Fatal("expected mirror sync to abort with error when remote scan fails")
	}
	if len(mock.deleted) != 0 {
		t.Fatalf("CRITICAL: mirror mode deleted %v despite remote scan error!", mock.deleted)
	}
}

func TestSyncStopIdempotentAndNoResurrectDeletedTask(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.UpsertSyncTask(SyncTask{
		Name:      "Original",
		LocalDir:  t.TempDir(),
		DriveID:   "local-default",
		RemoteDir: "/sync-test",
		Mode:      "incremental",
	})
	if err != nil {
		t.Fatal(err)
	}
	edited := task
	edited.Name = "RenamedConcurrently"
	if _, err := store.UpsertSyncTask(edited); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateSyncTaskRun(task.ID, time.Now().UTC(), "ok", "done", []string{"log1"}); err != nil {
		t.Fatal(err)
	}
	tasks := store.ListSyncTasks()
	if len(tasks) != 1 || tasks[0].Name != "RenamedConcurrently" || tasks[0].LastStatus != "ok" {
		t.Fatalf("unexpected task after UpdateSyncTaskRun: %+v", tasks)
	}
	if err := store.DeleteSyncTask(task.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateSyncTaskRun(task.ID, time.Now().UTC(), "ok", "done", nil); err != nil {
		t.Fatal(err)
	}
	if len(store.ListSyncTasks()) != 0 {
		t.Fatal("deleted sync task was resurrected by UpdateSyncTaskRun")
	}
	se := NewSyncEngine(store, func(string) (drivers.Driver, error) { return nil, errors.New("unused") })
	se.Stop()
	se.Stop()
}

func TestVaultCorruptedIndexAADAndOversizeRejected(t *testing.T) {
	dir := t.TempDir()
	vm := NewVaultManager(dir, 15)
	if err := vm.Init("super-secret-pass"); err != nil {
		t.Fatal(err)
	}
	item, err := vm.StoreFile("secret.txt", "text/plain", strings.NewReader("hello vault"))
	if err != nil {
		t.Fatal(err)
	}
	item2, err := vm.StoreFile("other.txt", "text/plain", strings.NewReader("other data"))
	if err != nil {
		t.Fatal(err)
	}
	blob1, _ := os.ReadFile(vm.blobPath(item.ID))
	blob2, _ := os.ReadFile(vm.blobPath(item2.ID))
	_ = os.WriteFile(vm.blobPath(item.ID), blob2, 0o600)
	if _, _, err := vm.OpenFile(item.ID); err == nil {
		t.Fatal("expected AAD mismatch error when vault blobs are swapped")
	}
	_ = os.WriteFile(vm.blobPath(item.ID), blob1, 0o600)
	if err := vm.DeleteFile("does-not-exist"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist, got %v", err)
	}
	if err := os.WriteFile(vm.indexPath(), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := vm.ListFiles(); !errors.Is(err, ErrVaultCorrupted) {
		t.Fatalf("expected ErrVaultCorrupted on truncated index, got %v", err)
	}
}

type zeroStream struct{ remaining int64 }

func (z *zeroStream) Read(p []byte) (int, error) {
	if z.remaining <= 0 {
		return 0, io.EOF
	}
	n := int64(len(p))
	if n > z.remaining {
		n = z.remaining
	}
	for i := int64(0); i < n; i++ {
		p[i] = 'a'
	}
	z.remaining -= n
	return int(n), nil
}

func TestVaultStoreFileRejectsOversize(t *testing.T) {
	vm := NewVaultManager(t.TempDir(), 15)
	if err := vm.Init("super-secret-pass"); err != nil {
		t.Fatal(err)
	}
	_, err := vm.StoreFile("huge.bin", "application/octet-stream", &zeroStream{remaining: maxVaultFileBytes + 1})
	if !errors.Is(err, ErrVaultFileTooLarge) {
		t.Fatalf("expected ErrVaultFileTooLarge, got %v", err)
	}
}

func TestStoreCorruptionNotSwallowedAndSetFileTagsDefensiveCopy(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	tags := []string{"work", "media"}
	if err := st.SetFileTags("local-default", "/a.txt", tags); err != nil {
		t.Fatal(err)
	}
	tags[0] = "MUTATED"
	got := st.GetFileTags("local-default", "/a.txt")
	if len(got) != 2 || got[0] != "work" {
		t.Fatalf("SetFileTags did not copy slice defensively: %v", got)
	}
	corruptData := []byte("corrupted-vault-data-do-not-overwrite")
	if err := os.WriteFile(filepath.Join(dir, "vault.enc"), corruptData, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(dir); err == nil {
		t.Fatal("expected NewStore to fail on corrupted vault.enc")
	}
	after, _ := os.ReadFile(filepath.Join(dir, "vault.enc"))
	if !bytes.Equal(after, corruptData) {
		t.Fatal("NewStore overwrote corrupted vault.enc!")
	}
}

func TestAPISecurityFailClosedHostOriginCSPMethodsAndRange(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	// 1. Fail-Closed when authToken is empty
	emptySrv := NewServer(store, "")
	defer emptySrv.Close()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18515/api/bootstrap", nil)
	emptySrv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Fail-Closed on empty authToken, got %d", rec.Code)
	}

	token := "master-secret-token"
	srv := NewServer(store, token)
	srv.SetBaseURL("http://127.0.0.1:18515")
	defer srv.Close()
	h := srv.Handler()

	// 2. Host allowlist blocks DNS Rebinding
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://evil.attacker.com/api/bootstrap", nil)
	req.Host = "evil.attacker.com"
	req.Header.Set("Authorization", "Bearer "+token)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-local Host, got %d", rec.Code)
	}

	// 3. Cross-site Origin / Sec-Fetch-Site rejected on POST
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18515/api/files/mkdir", strings.NewReader("{\"path\":\"/x\"}"))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Origin", "https://evil.example")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site Origin, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18515/api/files/mkdir", strings.NewReader("{\"path\":\"/x\"}"))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for Sec-Fetch-Site: cross-site, got %d", rec.Code)
	}

	// 4. Query ?token= rejected on non-stream API
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18515/api/bootstrap?token="+token, nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for ?token= on /api/bootstrap, got %d", rec.Code)
	}

	// 5. Method enforcement (GET on POST-only endpoint -> 405)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18515/api/files/delete", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET /api/files/delete, got %d", rec.Code)
	}

	// 6. Strict CSP header present
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18515/", nil)
	h.ServeHTTP(rec, req)
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Fatalf("missing strict CSP header, got %q", csp)
	}

	drvCfg := store.ListDrives(false)[0]
	_ = os.WriteFile(filepath.Join(drvCfg.RootPath, "sample.txt"), []byte("0123456789ABCDEF"), 0o644)
	_ = os.WriteFile(filepath.Join(drvCfg.RootPath, "xss.svg"), []byte("<svg onload=\"alert(1)\"/>"), 0o644)

	// 7. Suffix range bytes=-6 on /api/stream
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18515/api/stream?driveId="+drvCfg.ID+"&path=/sample.txt&token="+token, nil)
	req.Header.Set("Range", "bytes=-6")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "ABCDEF" {
		t.Fatalf("suffix range failed: code=%d body=%q", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18515/api/stream?driveId="+drvCfg.ID+"&path=/sample.txt&token="+token, nil)
	req.Header.Set("Range", "bytes=bad-range")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("expected 416 on invalid range, got %d", rec.Code)
	}

	// 8. Dangerous inline file (SVG) gets sandbox CSP + attachment
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18515/api/stream?driveId="+drvCfg.ID+"&path=/xss.svg&token="+token, nil)
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Security-Policy") != "sandbox" || !strings.Contains(rec.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("SVG missing sandbox/attachment: csp=%q cd=%q", rec.Header().Get("Content-Security-Policy"), rec.Header().Get("Content-Disposition"))
	}

	// 9. handleRename rejects "." and ".."
	for _, bad := range []string{".", "..", " "} {
		rec = httptest.NewRecorder()
		body, _ := json.Marshal(map[string]string{"driveId": drvCfg.ID, "oldPath": "/sample.txt", "newName": bad})
		req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18515/api/files/rename", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for rename to %q, got %d", bad, rec.Code)
		}
	}

	// 10. handleExport M3U uses server baseURL and scoped stream token (NOT master authToken)
	rec = httptest.NewRecorder()
	expBody, _ := json.Marshal(map[string]any{"driveId": drvCfg.ID, "path": "/", "format": "m3u"})
	req = httptest.NewRequest(http.MethodPost, "http://localhost:9999/api/export", bytes.NewReader(expBody))
	req.Header.Set("Authorization", "Bearer "+token)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("export m3u failed: %d", rec.Code)
	}
	m3u := rec.Body.String()
	if !strings.Contains(m3u, "http://127.0.0.1:18515/api/stream?") {
		t.Fatalf("m3u did not use server baseURL: %s", m3u)
	}
	if strings.Contains(m3u, token) {
		t.Fatalf("m3u leaked master authToken!")
	}
	idx := strings.Index(m3u, "token=")
	if idx < 0 {
		t.Fatalf("m3u missing scoped token: %s", m3u)
	}
	scopedTok := strings.Split(strings.Split(m3u[idx+6:], "\n")[0], "&")[0]
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18515/api/stream?driveId="+drvCfg.ID+"&path=/sample.txt&token="+scopedTok, nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("scoped stream token should work on /api/stream, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18515/api/bootstrap", nil)
	req.Header.Set("Authorization", "Bearer "+scopedTok)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("scoped stream token must NOT work on /api/bootstrap, got %d", rec.Code)
	}

	// 11. Vault error status codes: locked -> 423, unlocked missing file -> 404
	_ = srv.vault.Init("test-pass-123")
	srv.vault.Lock()
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18515/api/vault/file/missing-id", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusLocked {
		t.Fatalf("expected 423 when vault locked, got %d", rec.Code)
	}
	_ = srv.vault.Unlock("test-pass-123")
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18515/api/vault/file/missing-id", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing vault item when unlocked, got %d", rec.Code)
	}

	// 12. Batch rename partial failure summary
	rec = httptest.NewRecorder()
	brBody, _ := json.Marshal(BatchRenameReq{
		DriveID: drvCfg.ID,
		Paths:   []string{"/sample.txt", "/nonexistent.txt"},
		Prefix:  "renamed_",
	})
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18515/api/files/batch-rename", bytes.NewReader(brBody))
	req.Header.Set("Authorization", "Bearer "+token)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("batch rename expected 200 with summary, got %d", rec.Code)
	}
	var brResp struct {
		SucceededCount int `json:"succeededCount"`
		FailedCount    int `json:"failedCount"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &brResp)
	if brResp.SucceededCount != 1 || brResp.FailedCount != 1 {
		t.Fatalf("expected 1 succeeded & 1 failed, got %+v", brResp)
	}
}

func TestTransferRetryGuardAndDynamicSem(t *testing.T) {
	sem := newDynamicSem(2)
	var cur, peak atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if !sem.Acquire(context.Background()) {
				t.Error("semaphore acquire failed")
				return
			}
			defer sem.Release()
			v := cur.Add(1)
			for {
				p := peak.Load()
				if v <= p || peak.CompareAndSwap(p, v) {
					break
				}
			}
			if idx == 1 {
				sem.SetLimit(3)
			}
			time.Sleep(15 * time.Millisecond)
			cur.Add(-1)
		}(i)
	}
	wg.Wait()
	if peak.Load() > 3 {
		t.Fatalf("dynamicSem exceeded max limit 3: peak=%d", peak.Load())
	}
	store, _ := NewStore(t.TempDir())
	tm := NewTransferManager(store, func(string) (drivers.Driver, error) { return nil, errors.New("unused") })
	defer tm.Close()
	tm.mu.Lock()
	tm.tasks["t-running"] = &activeTransfer{
		rec:     TransferRecord{ID: "t-running", Status: "running"},
		resumeC: make(chan struct{}, 1),
	}
	tm.mu.Unlock()
	if err := tm.Retry("t-running"); err == nil {
		t.Fatal("expected Retry on running task to be rejected")
	}
}

func TestSubtitleGBKBig5UTF16Decoding(t *testing.T) {
	srtUTF8 := "1\n00:00:01,000 --> 00:00:03,000\n你好世界，这是中文字幕测试！\n"
	gbBytes, _, err := transform.Bytes(simplifiedchinese.GB18030.NewEncoder(), []byte(srtUTF8))
	if err != nil {
		t.Fatal(err)
	}
	decodedGB := DecodeSubtitleBytes(gbBytes)
	if !strings.Contains(decodedGB, "你好世界，这是中文字幕测试！") {
		t.Fatalf("GB18030 decode failed: %q", decodedGB)
	}
	srtTrad := "1\n00:00:01,000 --> 00:00:03,000\n歡迎來到雲匣桌面端，繁體中文字幕測試！\n"
	big5Bytes, _, err := transform.Bytes(traditionalchinese.Big5.NewEncoder(), []byte(srtTrad))
	if err != nil {
		t.Fatal(err)
	}
	decodedBig5 := DecodeSubtitleBytes(big5Bytes)
	if !strings.Contains(decodedBig5, "歡迎來到雲匣桌面端") {
		t.Fatalf("Big5 decode failed: %q", decodedBig5)
	}
	utf16Bytes, _, err := transform.Bytes(xunicode.UTF16(xunicode.LittleEndian, xunicode.UseBOM).NewEncoder(), []byte(srtUTF8))
	if err != nil {
		t.Fatal(err)
	}
	decoded16 := DecodeSubtitleBytes(utf16Bytes)
	if !strings.Contains(decoded16, "你好世界") {
		t.Fatalf("UTF-16 LE decode failed: %q", decoded16)
	}
}

func TestBatchRenameCleanAdsPreservesYearsAndEditions(t *testing.T) {
	diffs, err := ComputeBatchRenameDiffs(BatchRenameReq{
		Paths: []string{
			"/[阳光电影www.ygdy8.com]Dune (2024) (Director's Cut) 【高清】.mkv",
			"/The Matrix (1999) (Remastered) www.ads.cc.mp4",
		},
		CleanAds: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diffs[0].NewName, "(2024)") || !strings.Contains(diffs[0].NewName, "(Director's Cut)") {
		t.Fatalf("cleanAds stripped year or edition: %q", diffs[0].NewName)
	}
	if strings.Contains(diffs[0].NewName, "ygdy8") || strings.Contains(diffs[0].NewName, "高清") {
		t.Fatalf("cleanAds did not strip ad tags: %q", diffs[0].NewName)
	}
	if !strings.Contains(diffs[1].NewName, "(1999)") || !strings.Contains(diffs[1].NewName, "(Remastered)") {
		t.Fatalf("cleanAds stripped (1999) or (Remastered): %q", diffs[1].NewName)
	}
	if strings.Contains(diffs[1].NewName, "ads.cc") {
		t.Fatalf("cleanAds did not strip domain: %q", diffs[1].NewName)
	}
}
