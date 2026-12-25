package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"clouddeck/drivers"
)

func TestMediaParserAndNFO(t *testing.T) {
	m := ParseMediaFilename("[MovieSite.com] Interstellar.2014.2160p.BluRay.HDR.HEVC.中字.S01E02.mkv")
	if m.Year != "2014" || m.Episode != "S01E02" || !strings.Contains(m.CleanTitle, "Interstellar") {
		t.Fatalf("ParseMediaFilename unexpected: %+v", m)
	}
	wantBadges := map[string]bool{"4K": false, "HDR": false, "HEVC": false, "中字": false, "蓝光": false}
	for _, b := range m.Badges {
		wantBadges[b] = true
	}
	for k, ok := range wantBadges {
		if !ok {
			t.Fatalf("missing badge %q in %+v", k, m.Badges)
		}
	}

	nfo, err := ParseNFO([]byte(`<movie><title>星际穿越</title><year>2014</year><rating>9.4</rating><plot>穿越虫洞寻找新家园</plot><genre>科幻</genre><actor><name>Matthew McConaughey</name></actor></movie>`))
	if err != nil || nfo.Title != "星际穿越" || nfo.Rating != "9.4" || len(nfo.Actors) != 1 {
		t.Fatalf("ParseNFO unexpected: %+v err=%v", nfo, err)
	}
}

func TestDuplicateFinderStorageAnalyzerEmptyAndFlatten(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	drv, err := drivers.NewLocalDriver(drivers.DriveConfig{Type: "local", RootPath: root})
	if err != nil {
		t.Fatal(err)
	}

	// Create duplicate files, an empty nested folder, and a single-file subfolder
	_ = os.MkdirAll(filepath.Join(root, "dupA"), 0o755)
	_ = os.MkdirAll(filepath.Join(root, "dupB"), 0o755)
	_ = os.MkdirAll(filepath.Join(root, "emptyOuter", "emptyInner"), 0o755)
	_ = os.MkdirAll(filepath.Join(root, "singleBox"), 0o755)

	dupContent := []byte("EXACT_DUPLICATE_PAYLOAD_1234567890")
	_ = os.WriteFile(filepath.Join(root, "dupA", "copy1.bin"), dupContent, 0o644)
	_ = os.WriteFile(filepath.Join(root, "dupB", "copy2.bin"), dupContent, 0o644)
	_ = os.WriteFile(filepath.Join(root, "singleBox", "lonely.mp4"), []byte("video-bytes-here"), 0o644)

	// 1. Duplicate finder (hash mode)
	rep, err := FindDuplicates(ctx, drv, "/", "hash")
	if err != nil || len(rep.DuplicateGroups) != 1 || rep.DuplicateFiles != 1 || rep.ReclaimableBytes != int64(len(dupContent)) {
		t.Fatalf("FindDuplicates unexpected: %+v err=%v", rep, err)
	}

	// 2. Storage analyzer
	st, err := AnalyzeStorage(ctx, drv, "/")
	if err != nil || st.TotalFiles != 3 || len(st.TopFolders) == 0 || len(st.Categories) == 0 {
		t.Fatalf("AnalyzeStorage unexpected: %+v err=%v", st, err)
	}

	// 3. Clean empty folders (dry run then real)
	dryEmpty, err := CleanEmptyFolders(ctx, drv, "/", true)
	if err != nil || len(dryEmpty.EmptyFolders) != 2 || dryEmpty.Removed != 0 {
		t.Fatalf("CleanEmpty dryRun unexpected: %+v err=%v", dryEmpty, err)
	}
	realEmpty, err := CleanEmptyFolders(ctx, drv, "/", false)
	if err != nil || realEmpty.Removed != 2 {
		t.Fatalf("CleanEmpty real unexpected: %+v err=%v", realEmpty, err)
	}

	// 4. Flatten single-file subfolder
	flat, err := FlattenSubfolders(ctx, drv, "/", true, false)
	if err != nil || flat.Moved != 3 { // dupA, dupB, singleBox each have 1 file!
		t.Fatalf("FlattenSubfolders unexpected: %+v err=%v", flat, err)
	}
	if _, err := os.Stat(filepath.Join(root, "lonely.mp4")); err != nil {
		t.Fatalf("expected lonely.mp4 at root after flatten: %v", err)
	}
}

func TestSubtitleConversionSRTAndASSWithOffset(t *testing.T) {
	srt := "1\n00:00:01,500 --> 00:00:04,000\nHello World\n"
	vtt := ConvertSubtitleToVTT("srt", srt, 500)
	if !strings.HasPrefix(vtt, "WEBVTT") || !strings.Contains(vtt, "00:00:02.000 --> 00:00:04.500") {
		t.Fatalf("SRT->VTT with offset failed:\n%s", vtt)
	}

	ass := "[Events]\nDialogue: 0,0:00:10.00,0:00:12.50,Default,,0,0,0,,{\\an8}Line1\\NLine2\n"
	vtt2 := ConvertSubtitleToVTT("ass", ass, -500)
	if !strings.Contains(vtt2, "00:00:09.500 --> 00:00:12.000") || !strings.Contains(vtt2, "Line1\nLine2") || strings.Contains(vtt2, "\\an8") {
		t.Fatalf("ASS->VTT failed:\n%s", vtt2)
	}
}

func TestEnhancedRegexEpisodeBatchRename(t *testing.T) {
	diffs, err := ComputeBatchRenameDiffs(BatchRenameReq{
		Paths:       []string{"/[AD] Show.ep1.mkv", "/[AD] Show.ep2.mkv"},
		CleanAds:    true,
		Template:    "MyShow_S01E{n}",
		StartNumber: 1,
		PadWidth:    2,
	})
	if err != nil || len(diffs) != 2 || diffs[0].NewName != "MyShow_S01E01.mkv" || diffs[1].NewName != "MyShow_S01E02.mkv" {
		t.Fatalf("episode template rename failed: %+v err=%v", diffs, err)
	}

	rxDiffs, err := ComputeBatchRenameDiffs(BatchRenameReq{
		Paths:    []string{"/IMG_2026_001.jpg"},
		Find:     `IMG_(\d{4})_(\d+)`,
		Replace:  "Photo-$1-$2",
		UseRegex: true,
		CaseMode: "upper",
	})
	if err != nil || rxDiffs[0].NewName != "PHOTO-2026-001.jpg" {
		t.Fatalf("regex rename failed: %+v err=%v", rxDiffs, err)
	}
}

func TestRemoteURLDownloadSSRFGuardAndExportM3U(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(store, "tok")
	defer srv.Close()

	// SSRF checks: loopback, metadata, private LAN must all be rejected
	for _, bad := range []string{"http://127.0.0.1:8080/a", "http://169.254.169.254/latest/meta-data", "http://192.168.1.1/secret"} {
		if _, err := RemoteURLDownloadToDrive(context.Background(), srv.transfers, store, "local-default", "/", bad, ""); err == nil {
			t.Fatalf("expected SSRF error for %s", bad)
		}
	}

	// Export M3U
	m3u, ct, fname := ExportFileList("m3u", "http://127.0.0.1:18515", "tok123", "local-default", []drivers.FileEntry{
		{Name: "movie.mp4", Path: "/movie.mp4", Size: 100},
	})
	if !strings.Contains(m3u, "#EXTM3U") || !strings.Contains(m3u, "/api/stream?") || !strings.Contains(ct, "mpegurl") || fname != "clouddeck-playlist.m3u" {
		t.Fatalf("ExportFileList m3u unexpected: ct=%s fname=%s body=%s", ct, fname, m3u)
	}
}
