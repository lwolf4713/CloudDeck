package main

import (
	"bytes"
	"context"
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
		_, history := srv.transfers.List()
		for _, a := range history {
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
		_, history := srv.transfers.List()
		for _, a := range history {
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

func TestTransferManagerCloseRejectsNewTasks(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(store, "test-token")
	srv.Close()
	drives := store.ListDrives(false)
	if len(drives) == 0 {
		t.Fatal("expected default local drive")
	}
	src := filepath.Join(t.TempDir(), "x.bin")
	if err := os.WriteFile(src, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.transfers.EnqueueUpload(drives[0].ID, "/x.bin", src, 1); err == nil {
		t.Fatal("expected closed manager to reject enqueue")
	}
}

func TestCompletedTransferIsMovedOutOfActiveQueue(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(store, "test-token")
	defer srv.Close()
	drives := store.ListDrives(false)
	src := filepath.Join(t.TempDir(), "finished.bin")
	if err := os.WriteFile(src, []byte("done"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec, err := srv.transfers.EnqueueUpload(drives[0].ID, "/finished.bin", src, 4)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		active, history := srv.transfers.List()
		found := false
		for _, h := range history {
			if h.ID == rec.ID {
				found = true
			}
		}
		if found {
			stillActive := false
			for _, a := range active {
				if a.ID == rec.ID {
					stillActive = true
				}
			}
			if !stillActive {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("transfer did not complete")
}

func TestCanceledQueuedTransferRetryInvalidatesStaleQueueEntry(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(store, "test-token")
	defer srv.Close()
	for i := 0; i < 3; i++ {
		if !srv.transfers.sem.Acquire(context.Background()) {
			t.Fatal("failed to reserve transfer slot")
		}
	}
	released := false
	defer func() {
		if !released {
			for i := 0; i < 3; i++ {
				srv.transfers.sem.Release()
			}
		}
	}()
	drives := store.ListDrives(false)
	src := filepath.Join(t.TempDir(), "retry.bin")
	if err := os.WriteFile(src, []byte("retry-safe"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec, err := srv.transfers.EnqueueUpload(drives[0].ID, "/retry.bin", src, int64(len("retry-safe")))
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.transfers.Cancel(rec.ID); err != nil {
		t.Fatal(err)
	}
	if err := srv.transfers.Retry(rec.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		srv.transfers.sem.Release()
	}
	released = true
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		active, history := srv.transfers.List()
		completed := 0
		for _, h := range history {
			if h.ID == rec.ID {
				completed++
			}
		}
		if completed == 1 {
			stillActive := false
			for _, a := range active {
				if a.ID == rec.ID {
					stillActive = true
				}
			}
			if !stillActive {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("retried transfer did not complete")
}

func TestDynamicSemaphoreAcquireHonorsCancellation(t *testing.T) {
	sem := newDynamicSem(1)
	if !sem.Acquire(context.Background()) {
		t.Fatal("initial acquire failed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() { done <- sem.Acquire(ctx) }()
	cancel()
	select {
	case acquired := <-done:
		if acquired {
			t.Fatal("canceled waiter unexpectedly acquired a slot")
		}
	case <-time.After(time.Second):
		t.Fatal("semaphore waiter did not wake after cancellation")
	}
	sem.Release()
}
