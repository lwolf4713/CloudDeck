package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func waitIndex(t *testing.T, x *DataIndex) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if !x.Busy() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("index timeout")
}
func TestV19IndexScopeAndPersistence(t *testing.T) {
	st, a, b := seedV17(t)
	s := NewServer(st, "test")
	if !s.index.Ready() {
		t.Fatal(s.index.initErr)
	}
	for _, d := range []struct{ root, name, body string }{{a.RootPath, "年度报告.txt", "unique-secret-text 星河计划"}, {b.RootPath, "另一份报告.txt", "private-other-file"}} {
		if e := os.WriteFile(filepath.Join(d.root, d.name), []byte(d.body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	x := s.index
	ctx := context.Background()
	if e := x.Start(a.ID, false); e != nil {
		t.Fatal(e)
	}
	waitIndex(t, x)
	if e := x.Start(b.ID, true); e != nil {
		t.Fatal(e)
	}
	waitIndex(t, x)
	search := func(q string, allow []string, n int64) {
		t.Helper()
		r, e := x.Search(ctx, IndexQuery{Query: q}, allow)
		if e != nil || r.Total != n {
			t.Fatalf("%q: %+v %v expected %d", q, r, e, n)
		}
	}
	search("年度报告", nil, 1)
	search("unique-secret-text", nil, 0)
	search("private-other-file", []string{a.ID}, 0)
	search("报告", []string{}, 0)
	if e := x.Start(a.ID, true); e != nil {
		t.Fatal(e)
	}
	waitIndex(t, x)
	search("星河计划", []string{a.ID}, 1)
	f, e := x.SaveFolder(SavedFolder{Name: "reports", Query: IndexQuery{Query: "报告"}})
	if e != nil || f.ID == "" {
		t.Fatal(f, e)
	}
	s.Close()
	s = NewServer(st, "test")
	defer s.Close()
	x = s.index
	search("星河计划", []string{a.ID}, 1)
	fs, e := x.Folders()
	if e != nil || len(fs) != 1 || fs[0].ID != f.ID {
		t.Fatal(fs, e)
	}
	if e := x.Start(a.ID, false); e != nil {
		t.Fatal(e)
	}
	waitIndex(t, x)
	search("星河计划", []string{a.ID}, 0)
}
