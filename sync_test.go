package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSyncEngineDryRunIncrementalConflictAndMirror(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(store, "tok")
	defer srv.Close()
	driveID := store.ListDrives(false)[0].ID

	localSrc := t.TempDir()
	_ = os.WriteFile(filepath.Join(localSrc, "a.txt"), []byte("version1"), 0o644)
	_ = os.WriteFile(filepath.Join(localSrc, "b.txt"), []byte("hello-b"), 0o644)

	task := SyncTask{
		ID:           "sync-1",
		Name:         "Test Backup",
		LocalDir:     localSrc,
		DriveID:      driveID,
		RemoteDir:    "/SyncTarget",
		Mode:         "incremental",
		ConflictRule: "overwrite",
	}

	// 1. Dry run should plan 2 uploads without actually writing
	dry, err := srv.syncEng.Execute(context.Background(), task, true)
	if err != nil || dry.Uploaded != 2 {
		t.Fatalf("DryRun unexpected: %+v err=%v", dry, err)
	}

	// 2. Real run uploads both
	res, err := srv.syncEng.Execute(context.Background(), task, false)
	if err != nil || res.Uploaded != 2 || res.Errors != 0 {
		t.Fatalf("Run unexpected: %+v err=%v", res, err)
	}

	// 3. Modify a.txt and test keep_both conflict rule
	time.Sleep(20 * time.Millisecond)
	_ = os.WriteFile(filepath.Join(localSrc, "a.txt"), []byte("version2-longer"), 0o644)
	task.ConflictRule = "keep_both"
	res2, err := srv.syncEng.Execute(context.Background(), task, false)
	if err != nil || res2.Uploaded != 1 || res2.Skipped != 1 {
		t.Fatalf("keep_both unexpected: %+v err=%v", res2, err)
	}

	// 4. Remove b.txt locally and run mirror mode -> should delete remote b.txt
	_ = os.Remove(filepath.Join(localSrc, "b.txt"))
	task.Mode = "mirror"
	task.ConflictRule = "skip"
	res3, err := srv.syncEng.Execute(context.Background(), task, false)
	if err != nil || res3.Deleted < 1 {
		t.Fatalf("mirror mode unexpected: %+v err=%v", res3, err)
	}
}
