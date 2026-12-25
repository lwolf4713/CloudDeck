package main

import (
	"clouddeck/drivers"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func waitAuto(t *testing.T, a *AutoEngine, id string) AutoJob {
	t.Helper()
	end := time.Now().Add(8 * time.Second)
	for time.Now().Before(end) {
		st, _ := a.State()
		for _, j := range st.Jobs {
			if j.RuleID == id && j.Status != "running" {
				return j
			}
			if j.RuleID == id {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("automation job timed out")
	return AutoJob{}
}
func runAuto(t *testing.T, a *AutoEngine, r AutoRule) AutoJob {
	t.Helper()
	p, e := a.Preview(context.Background(), r.ID)
	if e != nil {
		t.Fatal(e)
	}
	if e = a.Start(r.ID, p.Token); e != nil {
		t.Fatal(e)
	}
	return waitAuto(t, a, r.ID)
}
func TestV18SyncBackupRecoveryAndDuplicateSafety(t *testing.T) {
	store, src, dst := seedV17(t)
	s := NewServer(store, "test")
	defer s.Close()
	ctx := context.Background()
	a := s.automation
	if e := os.Mkdir(filepath.Join(src.RootPath, "nested"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(src.RootPath, "nested", "sample.txt"), []byte("hello"), 0600); e != nil {
		t.Fatal(e)
	}
	r, e := a.SaveRule(AutoRule{Name: "sync", Kind: "sync", SourceDrive: src.ID, SourceDir: "/", TargetDrive: dst.ID, TargetDir: "/sync", Schedule: "manual", Direction: "oneway", Conflict: "skip"})
	if e != nil {
		t.Fatal(e)
	}
	if e = a.Start(r.ID, ""); e == nil {
		t.Fatal("run without preview accepted")
	}
	j := runAuto(t, a, r)
	if j.Status != "completed" || j.Copied != 1 {
		t.Fatalf("%+v", j)
	}
	file := filepath.Join(dst.RootPath, "sync", "nested", "sample.txt")
	if b, e := os.ReadFile(file); e != nil || string(b) != "hello" {
		t.Fatal("copy mismatch", e)
	}
	if e = os.WriteFile(file, []byte("other"), 0600); e != nil {
		t.Fatal(e)
	}
	j = runAuto(t, a, r)
	if j.Status != "conflicts" {
		t.Fatalf("expected conflict: %+v", j)
	}
	if b, _ := os.ReadFile(file); string(b) != "other" {
		t.Fatal("overwritten conflict")
	}
	backup, e := a.SaveRule(AutoRule{Name: "backup", Kind: "backup", SourceDrive: src.ID, SourceDir: "/nested", TargetDrive: dst.ID, TargetDir: "/backup", Schedule: "manual"})
	if e != nil {
		t.Fatal(e)
	}
	j = runAuto(t, a, backup)
	if j.Status != "completed" || j.SnapshotID == "" {
		t.Fatalf("%+v", j)
	}
	ss, ok := a.Snapshot(j.SnapshotID)
	if !ok || len(ss.Files) != 1 {
		t.Fatalf("%+v", ss)
	}
	if e = a.Restore(ctx, restoreRequest{SnapshotID: ss.ID, Index: 0, TargetDrive: src.ID, TargetPath: "/restored.txt"}); e != nil {
		t.Fatal(e)
	}
	if e = a.Restore(ctx, restoreRequest{SnapshotID: ss.ID, Index: 0, TargetDrive: dst.ID, TargetPath: "/sync/nested/sample.txt"}); e == nil {
		t.Fatal("restore overwrote different content")
	}
	if verified, e := a.VerifySnapshot(ctx, ss.ID); e != nil || verified.Healthy != "verified" {
		t.Fatal("verify failed", e)
	}
	// Duplicate cleanup requires fresh preview and actual retained file.
	dup, e := a.SaveRule(AutoRule{Name: "dups", Kind: "duplicates", SourceDrive: src.ID, SourceDir: "/nested", TargetDrive: src.ID, TargetDir: "/copies", Schedule: "manual"})
	if e != nil {
		t.Fatal(e)
	}
	os.Mkdir(filepath.Join(src.RootPath, "copies"), 0700)
	os.WriteFile(filepath.Join(src.RootPath, "copies", "sample.txt"), []byte("hello"), 0600)
	plan, e := a.Preview(ctx, dup.ID)
	if e != nil || len(plan.Duplicates) != 1 {
		t.Fatalf("%+v %v", plan, e)
	}
	q := DuplicateCleanup{RuleID: dup.ID, Token: plan.Token, SHA256: plan.Duplicates[0].SHA256, KeepDrive: src.ID, KeepPath: "/nested/sample.txt", TrashDrive: src.ID, TrashPath: "/copies/sample.txt"}
	if a.CleanupDuplicate(ctx, q) == nil {
		t.Fatal("missing consent accepted")
	}
	q.Confirm = true
	if e = a.CleanupDuplicate(ctx, q); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(filepath.Join(src.RootPath, "copies", "sample.txt")); !os.IsNotExist(e) {
		t.Fatal("duplicate not recycled")
	}
	if _, e = os.Stat(filepath.Join(src.RootPath, "nested", "sample.txt")); e != nil {
		t.Fatal("keeper lost")
	}
	if e = a.CleanupDuplicate(ctx, q); e == nil {
		t.Fatal("replayed preview accepted")
	}
}
func TestV18OverlapAndCrashRecovery(t *testing.T) {
	store, src, dst := seedV17(t)
	a := NewAutoEngine(store, func(id string) (drivers.Driver, error) { cfg, _ := store.GetDrive(id); return drivers.NewDriver(cfg) })
	if _, e := a.SaveRule(AutoRule{Name: "bad", Kind: "sync", SourceDrive: src.ID, SourceDir: "/", TargetDrive: src.ID, TargetDir: "/out", Schedule: "manual"}); e == nil {
		t.Fatal("overlap accepted")
	}
	a.mu.Lock()
	a.state.Jobs = []AutoJob{{ID: "interrupted", Status: "running", RuleID: "test", Started: time.Now()}}
	if e := a.saveLocked(); e != nil {
		t.Fatal(e)
	}
	a.mu.Unlock()
	a.Close()
	b := NewAutoEngine(store, func(id string) (drivers.Driver, error) { cfg, _ := store.GetDrive(id); return drivers.NewDriver(cfg) })
	defer b.Close()
	st, bad := b.State()
	if bad || st.Jobs[0].Status != "interrupted" {
		t.Fatal("crash not detected")
	}
	_ = dst
}
func TestV18ReservedScanPaths(t *testing.T) {
	if !reservedAuto("/foo/.clouddeck-backup/a") {
		t.Fatal("not reserved")
	}
	if strings.Contains("ac", "/") {
		t.Fatal("unreachable")
	}
}
