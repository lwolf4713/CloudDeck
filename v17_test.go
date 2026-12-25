package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"clouddeck/drivers"
)

func seedV17(t *testing.T) (*Store, drivers.DriveConfig, drivers.DriveConfig) {
	t.Helper()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := store.ListDrives(false)[0]
	b, err := store.UpsertDrive(drivers.DriveConfig{Name: "第二网盘", Type: "local", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return store, a, b
}

func waitTransfer(t *testing.T, tm *TransferManager, id string) TransferRecord {
	t.Helper()
	until := time.Now().Add(6 * time.Second)
	for time.Now().Before(until) {
		active, history := tm.List()
		for _, x := range history {
			if x.ID == id {
				return x
			}
		}
		for _, x := range active {
			if x.ID == id && (x.Status == "failed" || x.Status == "canceled") {
				return x
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("task %s timed out", id)
	return TransferRecord{}
}

func TestV17CrossDriveSafety(t *testing.T) {
	store, a, b := seedV17(t)
	srv := NewServer(store, "auth")
	defer srv.Close()
	payload := []byte("cross-drive integrity check")
	if err := os.WriteFile(filepath.Join(a.RootPath, "copy.txt"), payload, 0600); err != nil {
		t.Fatal(err)
	}
	req := CrossDriveRequest{DriveID: a.ID, TargetDriveID: b.ID, Paths: []string{"/copy.txt"}, TargetDir: "/"}
	tasks, err := srv.transfers.EnqueueCross(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if r := waitTransfer(t, srv.transfers, tasks[0].ID); r.Status != "completed" {
		t.Fatalf("%+v", r)
	}
	got, err := os.ReadFile(filepath.Join(b.RootPath, "copy.txt"))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("target mismatch: %s %v", got, err)
	}
	if _, err = os.Stat(filepath.Join(a.RootPath, "copy.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err = srv.transfers.EnqueueCross(context.Background(), req); err == nil {
		t.Fatal("must reject overwrite")
	}
	if err = os.WriteFile(filepath.Join(a.RootPath, "move.txt"), payload, 0600); err != nil {
		t.Fatal(err)
	}
	req.Paths = []string{"/move.txt"}
	req.Move = true
	if _, err = srv.transfers.EnqueueCross(context.Background(), req); err == nil {
		t.Fatal("must require move confirmation")
	}
	req.ConfirmMove = true
	tasks, err = srv.transfers.EnqueueCross(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if r := waitTransfer(t, srv.transfers, tasks[0].ID); r.Status != "completed" {
		t.Fatalf("%+v", r)
	}
	if _, err = os.Stat(filepath.Join(a.RootPath, "move.txt")); !os.IsNotExist(err) {
		t.Fatal("source still present")
	}
	drv, _ := srv.getDriver(a.ID)
	trash, err := drv.ListTrash(context.Background())
	if err != nil || len(trash) != 1 {
		t.Fatalf("trash: %+v %v", trash, err)
	}
	if err = drv.RestoreTrash(context.Background(), trash[0].ID); err != nil {
		t.Fatal(err)
	}
	if got, err = os.ReadFile(filepath.Join(a.RootPath, "move.txt")); err != nil || !bytes.Equal(got, payload) {
		t.Fatal("restore mismatch")
	}
}

func TestV17GlobalSearchAndMonitor(t *testing.T) {
	store, a, b := seedV17(t)
	for _, d := range []drivers.DriveConfig{a, b} {
		if err := os.WriteFile(filepath.Join(d.RootPath, "findme.jpg"), []byte("image"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	offline := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer offline.Close()
	_, err := store.UpsertDrive(drivers.DriveConfig{Name: "离线盘", Type: "webdav", Endpoint: offline.URL, AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(store, "token")
	defer srv.Close()
	hit := func(p string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "http://127.0.0.1"+p, nil)
		req.Header.Set("Authorization", "Bearer token")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	rec := hit("/api/search/global?q=findme&category=image")
	var res struct {
		Items  []GlobalSearchItem
		Drives []GlobalSearchDrive
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &res) != nil {
		t.Fatal(rec.Body.String())
	}
	if len(res.Items) != 2 || res.Items[0].DriveID == res.Items[1].DriveID || len(res.Drives) != 3 {
		t.Fatalf("%+v", res)
	}
	errorsFound := 0
	for _, d := range res.Drives {
		if d.Error != "" {
			errorsFound++
		}
	}
	if errorsFound != 1 {
		t.Fatal("expected one unavailable drive")
	}
	rec = hit("/api/system/monitor")
	var mon SystemMonitor
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &mon) != nil || mon.CPUCores <= 0 || mon.AppMemory == 0 {
		t.Fatal(rec.Body.String())
	}
	if mon.CPUPercent != nil && (*mon.CPUPercent < 0 || *mon.CPUPercent > 100) {
		t.Fatal("invalid CPU percent")
	}
}

func TestV17PersistentDownloadResumeAndCorruptPartial(t *testing.T) {
	store, a, _ := seedV17(t)
	payload := bytes.Repeat([]byte("resume-contents-"), 12000)
	if err := os.WriteFile(filepath.Join(a.RootPath, "resume.bin"), payload, 0600); err != nil {
		t.Fatal(err)
	}
	drv, err := drivers.NewDriver(a)
	if err != nil {
		t.Fatal(err)
	}
	st, err := drv.Stat(context.Background(), "/resume.bin")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "resume.bin")
	rec := TransferRecord{ID: "dl-001122334455", Direction: "download", DriveID: a.ID, FileName: "resume.bin", RemotePath: "/resume.bin", LocalPath: dest, TotalBytes: st.Size, SourceModTime: st.ModTime, SourceFileID: st.ID, Status: "running", CreatedAt: time.Now()}
	if err = store.SavePendingDownload(rec); err != nil {
		t.Fatal(err)
	}
	corrupted := append([]byte(nil), payload[:8000]...)
	corrupted[0] = '!'
	if err = os.WriteFile(downloadPart(rec), corrupted, 0600); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewStore(store.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	tm := NewTransferManager(reloaded, func(string) (drivers.Driver, error) { return drv, nil })
	defer tm.Close()
	// recovered tasks stay stopped until explicitly retried.
	active, _ := tm.List()
	if len(active) != 1 || active[0].Status != "failed" || active[0].DoneBytes != 8000 {
		t.Fatalf("%+v", active)
	}
	if err = tm.Retry(rec.ID); err != nil {
		t.Fatal(err)
	}
	if r := waitTransfer(t, tm, rec.ID); r.Status != "failed" {
		t.Fatalf("corrupt partial must not publish: %+v", r)
	}
	if _, err = os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("corrupt target published")
	}
	// Wait until worker teardown has finished.
	until := time.Now().Add(time.Second)
	for {
		err = tm.Retry(rec.ID)
		if err == nil {
			break
		}
		if time.Now().After(until) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if r := waitTransfer(t, tm, rec.ID); r.Status != "completed" {
		t.Fatalf("%+v", r)
	}
	if actual, err := os.ReadFile(dest); err != nil || !bytes.Equal(actual, payload) {
		t.Fatal("download mismatch")
	}
	if len(reloaded.PendingDownloads()) != 0 {
		t.Fatal("checkpoint persisted after completion")
	}
}

type corruptDestination struct{ drivers.Driver }

func (d corruptDestination) UploadNew(ctx context.Context, p string, r io.Reader, size int64) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if len(data) > 0 {
		data[0] ^= 0xff
	}
	return d.Driver.(drivers.NewFileWriter).UploadNew(ctx, p, bytes.NewReader(data), size)
}
func TestV17CrossVerificationFailurePreservesSource(t *testing.T) {
	store, a, b := seedV17(t)
	src, _ := drivers.NewDriver(a)
	dst, _ := drivers.NewDriver(b)
	if err := os.WriteFile(filepath.Join(a.RootPath, "keep.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	tm := NewTransferManager(store, func(id string) (drivers.Driver, error) {
		if id == a.ID {
			return src, nil
		}
		return corruptDestination{dst}, nil
	})
	defer tm.Close()
	recs, err := tm.EnqueueCross(context.Background(), CrossDriveRequest{DriveID: a.ID, TargetDriveID: b.ID, Paths: []string{"/keep.txt"}, TargetDir: "/", Move: true, ConfirmMove: true})
	if err != nil {
		t.Fatal(err)
	}
	if r := waitTransfer(t, tm, recs[0].ID); r.Status != "failed" {
		t.Fatalf("expected failure: %+v", r)
	}
	got, err := os.ReadFile(filepath.Join(a.RootPath, "keep.txt"))
	if err != nil || string(got) != "keep" {
		t.Fatal("source lost after target mismatch")
	}
	trash, err := src.ListTrash(context.Background())
	if err != nil || len(trash) != 0 {
		t.Fatal("source moved to trash despite failure")
	}
}

type offsetDriver struct {
	drivers.Driver
	offset atomic.Int64
}

func (d *offsetDriver) Open(ctx context.Context, p string, o, n int64) (io.ReadCloser, int64, string, error) {
	if o > 0 {
		d.offset.Store(o)
	}
	return d.Driver.Open(ctx, p, o, n)
}
func TestV17ResumeUsesStoredOffset(t *testing.T) {
	store, a, _ := seedV17(t)
	payload := bytes.Repeat([]byte("verified-resume"), 9000)
	if err := os.WriteFile(filepath.Join(a.RootPath, "resume-ok.bin"), payload, 0600); err != nil {
		t.Fatal(err)
	}
	drv, _ := drivers.NewDriver(a)
	st, err := drv.Stat(context.Background(), "/resume-ok.bin")
	if err != nil {
		t.Fatal(err)
	}
	rec := TransferRecord{ID: "dl-112233445566", Direction: "download", DriveID: a.ID, RemotePath: st.Path, LocalPath: filepath.Join(t.TempDir(), st.Name), FileName: st.Name, TotalBytes: st.Size, SourceFileID: st.ID, SourceModTime: st.ModTime}
	if err = store.SavePendingDownload(rec); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(downloadPart(rec), payload[:16000], 0600); err != nil {
		t.Fatal(err)
	}
	d := &offsetDriver{Driver: drv}
	tm := NewTransferManager(store, func(string) (drivers.Driver, error) { return d, nil })
	defer tm.Close()
	if err = tm.Retry(rec.ID); err != nil {
		t.Fatal(err)
	}
	if r := waitTransfer(t, tm, rec.ID); r.Status != "completed" {
		t.Fatalf("%+v", r)
	}
	if d.offset.Load() != 16000 {
		t.Fatalf("expected offset 16000, got %d", d.offset.Load())
	}
	got, err := os.ReadFile(rec.LocalPath)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatal("resumed file mismatch")
	}
}
