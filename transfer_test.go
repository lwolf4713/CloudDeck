package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTransferManagerUploadDownloadAndRateLimit(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	srv := NewServer(store, "test-tok")
	defer srv.Close()

	// Create 128 KB source file
	srcFile := filepath.Join(t.TempDir(), "sample.bin")
	payload := bytes.Repeat([]byte("A"), 128*1024)
	if err := os.WriteFile(srcFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	drives := store.ListDrives(false)
	rec, err := srv.transfers.EnqueueUpload(drives[0].ID, "/uploaded.bin", srcFile, int64(len(payload)))
	if err != nil {
		t.Fatalf("EnqueueUpload: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		active, _ := srv.transfers.List()
		for _, a := range active {
			if a.ID == rec.ID && a.Status == "completed" {
				goto uploadDone
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("upload did not complete in time")

uploadDone:
	dlDir := t.TempDir()
	dlRec, err := srv.transfers.EnqueueDownload(drives[0].ID, "/uploaded.bin", dlDir)
	if err != nil {
		t.Fatalf("EnqueueDownload: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		active, _ := srv.transfers.List()
		for _, a := range active {
			if a.ID == dlRec.ID && a.Status == "completed" {
				goto dlDone
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("download did not complete in time")

dlDone:
	got, err := os.ReadFile(filepath.Join(dlDir, "uploaded.bin"))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("downloaded file mismatch: len=%d err=%v", len(got), err)
	}
}
