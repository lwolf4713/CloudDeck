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
	"testing"
	"time"

	"clouddeck/drivers"
)

func setupTwoLocalDrives(t *testing.T) (*Server, string, string, string, string) {
	t.Helper()
	dataDir := t.TempDir()
	dirA := t.TempDir()
	dirB := t.TempDir()

	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	drvA, err := store.UpsertDrive(drivers.DriveConfig{Name: "DriveA", Type: "local", RootPath: dirA})
	if err != nil {
		t.Fatalf("UpsertDrive A: %v", err)
	}
	drvB, err := store.UpsertDrive(drivers.DriveConfig{Name: "DriveB", Type: "local", RootPath: dirB})
	if err != nil {
		t.Fatalf("UpsertDrive B: %v", err)
	}
	srv := NewServer(store, "test-token-v18")
	t.Cleanup(func() { srv.Close() })
	return srv, drvA.ID, drvB.ID, dirA, dirB
}

func authedReq(t *testing.T, srv *Server, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		r = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, target, r)
	req.Host = "127.0.0.1:8080"
	req.Header.Set("Authorization", "Bearer test-token-v18")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestV17GlobalSearchCategoriesMediaAndSysmon(t *testing.T) {
	srv, idA, idB, dirA, dirB := setupTwoLocalDrives(t)

	_ = os.WriteFile(filepath.Join(dirA, "quarterly-report.pdf"), []byte("pdf-data"), 0o644)
	_ = os.WriteFile(filepath.Join(dirA, "vacation.jpg"), []byte("fake-jpg-bytes"), 0o644)
	_ = os.WriteFile(filepath.Join(dirB, "Dune.2024.4K.HDR.mkv"), []byte("video-bytes"), 0o644)
	_ = os.WriteFile(filepath.Join(dirB, "quarterly-budget.xlsx"), []byte("xlsx-bytes"), 0o644)

	// 1. Global search across both drives
	rec := authedReq(t, srv, http.MethodGet, "/api/search/global?q=quarterly", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("global search status=%d body=%s", rec.Code, rec.Body.String())
	}
	var searchResp struct {
		Total int                `json:"total"`
		Items []GlobalSearchItem `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &searchResp)
	if searchResp.Total != 2 {
		t.Fatalf("expected 2 cross-drive hits for 'quarterly', got %d: %+v", searchResp.Total, searchResp.Items)
	}
	seenDrives := map[string]bool{}
	for _, it := range searchResp.Items {
		seenDrives[it.DriveID] = true
	}
	if !seenDrives[idA] || !seenDrives[idB] {
		t.Fatalf("expected hits from both DriveA and DriveB, got %+v", seenDrives)
	}

	// 2. Smart categories summary
	recCat := authedReq(t, srv, http.MethodGet, "/api/categories/summary", nil)
	if recCat.Code != http.StatusOK {
		t.Fatalf("categories status=%d", recCat.Code)
	}
	var catResp struct {
		TotalFiles int              `json:"totalFiles"`
		Categories []CategoryBucket `json:"categories"`
	}
	_ = json.Unmarshal(recCat.Body.Bytes(), &catResp)
	if catResp.TotalFiles != 4 {
		t.Fatalf("expected 4 total files across drives, got %d", catResp.TotalFiles)
	}

	// 3. Unified media center
	recMed := authedReq(t, srv, http.MethodGet, "/api/media/all?type=all", nil)
	if recMed.Code != http.StatusOK {
		t.Fatalf("media status=%d", recMed.Code)
	}
	var medResp struct {
		TotalPhotos int `json:"totalPhotos"`
		TotalVideos int `json:"totalVideos"`
	}
	_ = json.Unmarshal(recMed.Body.Bytes(), &medResp)
	if medResp.TotalPhotos != 1 || medResp.TotalVideos != 1 {
		t.Fatalf("expected 1 photo & 1 video, got %+v", medResp)
	}

	// 4. System metrics
	recSys := authedReq(t, srv, http.MethodGet, "/api/system/metrics", nil)
	if recSys.Code != http.StatusOK {
		t.Fatalf("sysmon status=%d", recSys.Code)
	}
	var sm SystemMetrics
	_ = json.Unmarshal(recSys.Body.Bytes(), &sm)
	if sm.Goroutines < 1 || sm.OS == "" {
		t.Fatalf("unexpected sysmon metrics: %+v", sm)
	}
}

type failingUploadDriver struct {
	drivers.Driver
}

func (f *failingUploadDriver) Upload(ctx context.Context, p string, r io.Reader, size int64) error {
	return errors.New("simulated upload failure")
}

func TestV17CrossTransferCopyMoveAndSafety(t *testing.T) {
	srv, idA, idB, dirA, dirB := setupTwoLocalDrives(t)
	_ = os.WriteFile(filepath.Join(dirA, "hello.txt"), []byte("cross-drive-content"), 0o644)
	_ = os.WriteFile(filepath.Join(dirA, "keep-if-fail.txt"), []byte("must-not-be-deleted"), 0o644)

	// 1. Cross-drive MOVE DriveA -> DriveB
	rec := authedReq(t, srv, http.MethodPost, "/api/files/cross-transfer", map[string]any{
		"srcDriveId":   idA,
		"dstDriveId":   idB,
		"paths":        []string{"/hello.txt"},
		"dstDir":       "/moved",
		"mode":         "move",
		"conflictRule": "overwrite",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("cross-transfer status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Wait for transfer completion
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		active, _ := srv.transfers.List()
		if len(active) == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	gotB, err := os.ReadFile(filepath.Join(dirB, "moved", "hello.txt"))
	if err != nil || string(gotB) != "cross-drive-content" {
		t.Fatalf("expected moved file in DriveB, err=%v content=%q", err, string(gotB))
	}
	if _, err := os.Stat(filepath.Join(dirA, "hello.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected source hello.txt removed after verified move")
	}

	// 2. DATA SAFETY: If destination upload fails on cross_move, source MUST NOT be deleted!
	realB, _ := srv.getDriver(idB)
	srv.mu.Lock()
	srv.drvCache[idB] = &failingUploadDriver{Driver: realB}
	srv.mu.Unlock()

	recFail := authedReq(t, srv, http.MethodPost, "/api/files/cross-transfer", map[string]any{
		"srcDriveId":   idA,
		"dstDriveId":   idB,
		"paths":        []string{"/keep-if-fail.txt"},
		"dstDir":       "/moved",
		"mode":         "move",
		"conflictRule": "overwrite",
	})
	if recFail.Code != http.StatusOK {
		t.Fatalf("enqueue failing move status=%d", recFail.Code)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		active, _ := srv.transfers.List()
		if len(active) == 1 && active[0].Status == "failed" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(dirA, "keep-if-fail.txt")); err != nil {
		t.Fatalf("CRITICAL: source file was deleted despite failed destination upload! err=%v", err)
	}
}

func TestV18VersioningAndRestore(t *testing.T) {
	srv, idA, _, dirA, _ := setupTwoLocalDrives(t)
	filePath := filepath.Join(dirA, "doc.txt")
	_ = os.WriteFile(filePath, []byte("version-1-content"), 0o644)

	drvA, _ := srv.getDriver(idA)
	ver, err := srv.versions.SnapshotFromDriver(context.Background(), drvA, idA, "/doc.txt", "before edit")
	if err != nil || ver == nil {
		t.Fatalf("SnapshotFromDriver failed: ver=%v err=%v", ver, err)
	}

	// Overwrite file with v2
	_ = os.WriteFile(filePath, []byte("version-2-content"), 0o644)

	// Restore v1 via API
	rec := authedReq(t, srv, http.MethodPost, "/api/versions/restore", map[string]any{"id": ver.ID})
	if rec.Code != http.StatusOK {
		t.Fatalf("restore status=%d body=%s", rec.Code, rec.Body.String())
	}
	got, _ := os.ReadFile(filePath)
	if string(got) != "version-1-content" {
		t.Fatalf("expected restored content 'version-1-content', got %q", string(got))
	}
	// Verify pre-restore snapshot was also created (now 2 versions total)
	if list := srv.versions.List(idA, "/doc.txt"); len(list) < 2 {
		t.Fatalf("expected pre-restore snapshot to be saved, got %d versions", len(list))
	}
}

func TestV18CrossDriveSyncAndDeleteProtection(t *testing.T) {
	srv, idA, idB, dirA, dirB := setupTwoLocalDrives(t)

	// Seed 6 files in DriveB, 0 files in DriveA -> mirror sync would delete 100% (>30%) -> MUST BLOCK!
	for i := 0; i < 6; i++ {
		_ = os.WriteFile(filepath.Join(dirB, "important-"+string(rune('a'+i))+".txt"), []byte("data"), 0o644)
	}
	task := SyncTask{
		ID:                   "sync-protect-test",
		Name:                 "Protect Test",
		SourceDriveID:        idA,
		SourceDir:            "/",
		DriveID:              idB,
		RemoteDir:            "/",
		Mode:                 "mirror",
		ConflictRule:         "keep_newer",
		DeleteProtectMax:     20,
		DeleteProtectPercent: 30,
	}
	res, err := srv.syncEng.Execute(context.Background(), task, false)
	if err != nil {
		t.Fatalf("sync execute error: %v", err)
	}
	if !res.DeleteProtected || res.Deleted != 0 {
		t.Fatalf("expected DeleteProtected=true & Deleted=0, got %+v", res)
	}
	// All 6 files in DriveB must still exist!
	entries, _ := os.ReadDir(dirB)
	if len(entries) < 6 {
		t.Fatalf("files were deleted despite Delete Protection! remaining=%d", len(entries))
	}
	// A critical alert must have been emitted
	alerts := srv.alerts.ListAlerts("critical", "sync", true)
	if len(alerts) == 0 {
		t.Fatalf("expected critical sync alert when delete protection triggered")
	}

	// Bidirectional sync test
	_ = os.WriteFile(filepath.Join(dirA, "fromA.txt"), []byte("A"), 0o644)
	biTask := SyncTask{
		Name:          "BiSync",
		SourceDriveID: idA,
		SourceDir:     "/",
		DriveID:       idB,
		RemoteDir:     "/",
		Mode:          "bidirectional",
		ConflictRule:  "keep_newer",
	}
	if _, err := srv.syncEng.Execute(context.Background(), biTask, false); err != nil {
		t.Fatalf("bidirectional sync failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dirB, "fromA.txt")); err != nil {
		t.Fatalf("expected fromA.txt synced to DriveB")
	}
	if _, err := os.Stat(filepath.Join(dirA, "important-a.txt")); err != nil {
		t.Fatalf("expected important-a.txt synced back to DriveA")
	}
}

func TestV18SmartOrganizerPreviewExecuteAndUndo(t *testing.T) {
	srv, idA, _, dirA, _ := setupTwoLocalDrives(t)
	_ = os.WriteFile(filepath.Join(dirA, "invoice.pdf"), []byte("pdf"), 0o644)
	_ = os.WriteFile(filepath.Join(dirA, "sheet.xlsx"), []byte("xls"), 0o644)

	// 1. Dry-Run Preview
	preview, err := srv.organizer.Run(context.Background(), SmartOrganizeRequest{
		DriveID: idA, SourceDir: "/", TargetDir: "/Sorted", Strategy: "type", DryRun: true,
	})
	if err != nil || len(preview.Moves) != 2 {
		t.Fatalf("preview failed: %+v err=%v", preview, err)
	}
	// Files must NOT have moved yet
	if _, err := os.Stat(filepath.Join(dirA, "invoice.pdf")); err != nil {
		t.Fatalf("dryRun mutated files!")
	}

	// 2. Execute
	batch, err := srv.organizer.Run(context.Background(), SmartOrganizeRequest{
		DriveID: idA, SourceDir: "/", TargetDir: "/Sorted", Strategy: "type", DryRun: false,
	})
	if err != nil || batch.MovedCount != 2 {
		t.Fatalf("execute failed: %+v err=%v", batch, err)
	}
	if _, err := os.Stat(filepath.Join(dirA, "Sorted", "PDF文档", "invoice.pdf")); err != nil {
		t.Fatalf("expected invoice.pdf in PDF文档: %v", err)
	}

	// 3. Undo
	undone, err := srv.organizer.Undo(context.Background(), batch.ID)
	if err != nil || !undone.Undone {
		t.Fatalf("undo failed: %+v err=%v", undone, err)
	}
	if _, err := os.Stat(filepath.Join(dirA, "invoice.pdf")); err != nil {
		t.Fatalf("expected invoice.pdf restored to root after undo: %v", err)
	}
}

func TestV18ScheduledBackupAndSHA256Integrity(t *testing.T) {
	srv, idA, idB, dirA, _ := setupTwoLocalDrives(t)
	_ = os.WriteFile(filepath.Join(dirA, "important.txt"), []byte("backup-integrity-check-payload"), 0o644)

	plan, err := srv.backups.UpsertPlan(BackupPlan{
		Name:           "DailyDocs",
		SrcDriveID:     idA,
		SrcPath:        "/",
		DstDriveID:     idB,
		DstPath:        "/Backups",
		Schedule:       "daily",
		RetentionCount: 3,
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("UpsertPlan: %v", err)
	}
	rep, err := srv.backups.RunPlan(context.Background(), plan.ID)
	if err != nil {
		t.Fatalf("RunPlan: %v", err)
	}
	if rep.Health != "healthy" || rep.FilesScanned != 1 || rep.FilesVerified != 1 || rep.ChecksumMismatches != 0 {
		t.Fatalf("expected healthy verified backup report, got %+v", rep)
	}
}

func TestV18AutomationRulesPreviewPauseExecuteAndUndo(t *testing.T) {
	srv, idA, idB, dirA, dirB := setupTwoLocalDrives(t)
	_ = os.WriteFile(filepath.Join(dirA, "big-archive.zip"), []byte("zip-content"), 0o644)

	rule, err := srv.automation.UpsertRule(AutomationRule{
		Name:           "Auto Archive Transfer",
		Enabled:        true,
		TriggerType:    "on_upload",
		TriggerDriveID: idA,
		TriggerPath:    "/",
		ActionType:     "cross_move",
		TargetDriveID:  idB,
		TargetPath:     "/AutoVault",
	})
	if err != nil {
		t.Fatalf("UpsertRule: %v", err)
	}

	// 1. Dry-run preview
	prev, err := srv.automation.ExecuteRule(context.Background(), rule.ID, true, "preview", nil)
	if err != nil || len(prev.Actions) != 1 || prev.Actions[0].Status != "planned" {
		t.Fatalf("preview failed: %+v err=%v", prev, err)
	}
	if _, err := os.Stat(filepath.Join(dirA, "big-archive.zip")); err != nil {
		t.Fatalf("preview mutated source file!")
	}

	// 2. Toggle pause & resume
	paused, err := srv.automation.ToggleRule(rule.ID, false)
	if err != nil || paused.Enabled {
		t.Fatalf("expected rule paused")
	}
	_, _ = srv.automation.ToggleRule(rule.ID, true)

	// 3. Execute
	run, err := srv.automation.ExecuteRule(context.Background(), rule.ID, false, "manual", nil)
	if err != nil || run.Status != "ok" {
		t.Fatalf("execute failed: %+v err=%v", run, err)
	}
	if _, err := os.Stat(filepath.Join(dirB, "AutoVault", "big-archive.zip")); err != nil {
		t.Fatalf("expected file moved to DriveB/AutoVault: %v", err)
	}

	// 4. Undo
	undone, err := srv.automation.UndoRun(context.Background(), run.ID)
	if err != nil || !undone.Undone {
		t.Fatalf("undo run failed: %+v err=%v", undone, err)
	}
	if _, err := os.Stat(filepath.Join(dirA, "big-archive.zip")); err != nil {
		t.Fatalf("expected file moved back to DriveA after undo: %v", err)
	}
}

func TestV18SecretRedactionInAlertsAndAuditLogs(t *testing.T) {
	srv, _, _, _, _ := setupTwoLocalDrives(t)
	rawSecret := "Authorization: Bearer supersecret123456 password=MySecretPass99 https://admin:TopSecret@dav.example.com/files"
	alt := srv.alerts.Emit("warning", "security", "Auth Error", rawSecret, "")
	if strings.Contains(alt.Message, "supersecret123456") || strings.Contains(alt.Message, "MySecretPass99") || strings.Contains(alt.Message, "TopSecret") {
		t.Fatalf("SECRET LEAKED IN ALERT: %s", alt.Message)
	}
	aud := srv.alerts.RecordAudit("test_secret", "https://user:Pass1234@host", "token=abc999xyz", map[string]any{"secretKey": "S3_PRIVATE_KEY_999"})
	if strings.Contains(aud.Target, "Pass1234") || strings.Contains(aud.Summary, "abc999xyz") || strings.Contains(aud.Details, "S3_PRIVATE_KEY_999") {
		t.Fatalf("SECRET LEAKED IN AUDIT LOG: %+v", aud)
	}
}
