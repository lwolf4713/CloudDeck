package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	xunicode "golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"

	"clouddeck/drivers"
)

// ---------- 1. Media Poster Wall & NFO Metadata Parser ----------

type MediaMeta struct {
	CleanTitle string   `json:"cleanTitle"`
	Year       string   `json:"year,omitempty"`
	Badges     []string `json:"badges,omitempty"`
	Episode    string   `json:"episode,omitempty"`
	PosterPath string   `json:"posterPath,omitempty"`
	Rating     string   `json:"rating,omitempty"`
	Plot       string   `json:"plot,omitempty"`
	Genres     []string `json:"genres,omitempty"`
	Actors     []string `json:"actors,omitempty"`
}

var (
	reYear          = regexp.MustCompile(`(?:^|[.\s_\-\(\[])((?:19|20)\d{2})(?:$|[.\s_\-\)\]])`)
	reEpisode       = regexp.MustCompile(`(?i)\b(S\d{1,2}E\d{1,3}|EP?\d{1,3})\b`)
	reBracketed     = regexp.MustCompile(`(\[[^\]]*\]|【[^】]*】|\([^\)]*\))`)
	rePureYearParen = regexp.MustCompile(`^\(\s*(?:19|20)\d{2}\s*\)$`)
	reEditionParen  = regexp.MustCompile(`(?i)^\([^\)]*(director'?s?\s*cut|remastered|uncut|extended|imax|unrated|theatrical|final\s*cut|special\s*edition|criterion|4k|2160p|1080p|hdr|dolby)[^\)]*\)$`)
	reQuality       = []struct {
		re    *regexp.Regexp
		label string
	}{
		{regexp.MustCompile(`(?i)(2160p|4k|uhd)`), "4K"},
		{regexp.MustCompile(`(?i)1080p`), "1080P"},
		{regexp.MustCompile(`(?i)720p`), "720P"},
		{regexp.MustCompile(`(?i)(hdr10\+?|hdr)`), "HDR"},
		{regexp.MustCompile(`(?i)(dolby.?vision|\bdv\b)`), "DV"},
		{regexp.MustCompile(`(?i)(hevc|h\.?265|x265)`), "HEVC"},
		{regexp.MustCompile(`(?i)remux`), "REMUX"},
		{regexp.MustCompile(`(?i)(中字|简繁|双语|chs|cht)`), "中字"},
		{regexp.MustCompile(`(?i)(bluray|blu-ray|bdrip)`), "蓝光"},
	}
)

func ParseMediaFilename(name string) MediaMeta {
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	meta := MediaMeta{Badges: []string{}}
	if m := reYear.FindStringSubmatch(stem); len(m) > 1 {
		meta.Year = m[1]
	}
	if m := reEpisode.FindStringSubmatch(stem); len(m) > 1 {
		meta.Episode = strings.ToUpper(m[1])
	}
	seen := map[string]bool{}
	for _, q := range reQuality {
		if q.re.MatchString(stem) && !seen[q.label] {
			meta.Badges = append(meta.Badges, q.label)
			seen[q.label] = true
		}
	}
	// 复用 cleanAdBrackets 保留 (2024)/(1999) 和 (Director's Cut)/(Remastered) 等信息
	clean := cleanAdBrackets(stem)
	// 若括号外不含年份再做常规分隔符替换；截断年份时同时清理遗留的孤立 "("
	clean = strings.NewReplacer(".", " ", "_", " ", "-", " ").Replace(clean)
	if meta.Year != "" {
		if idx := strings.Index(clean, meta.Year); idx > 0 {
			clean = strings.TrimRight(clean[:idx], " (([【")
		}
	}
	clean = strings.Join(strings.Fields(clean), " ")
	if clean == "" {
		clean = stem
	}
	meta.CleanTitle = clean
	return meta
}

type nfoXML struct {
	Title  string   `xml:"title"`
	Year   string   `xml:"year"`
	Rating string   `xml:"rating"`
	Plot   string   `xml:"plot"`
	Genres []string `xml:"genre"`
	Actors []struct {
		Name string `xml:"name"`
	} `xml:"actor"`
}

func ParseNFO(raw []byte) (nfoXML, error) {
	var n nfoXML
	if err := xml.Unmarshal(raw, &n); err != nil {
		return n, err
	}
	return n, nil
}

type mediaCacheEntry struct {
	expires time.Time
	data    map[string]MediaMeta
}

var (
	mediaCacheMu sync.Mutex
	mediaCache   = map[string]mediaCacheEntry{}
)

const (
	mediaCacheTTL        = 30 * time.Second
	mediaCacheMaxEntries = 512
	mediaProbeMaxConc    = 4
)

func mediaCacheKey(drv drivers.Driver, entries []drivers.FileEntry) string {
	h := sha256.New()
	_, _ = io.WriteString(h, drv.Type())
	for _, e := range entries {
		_, _ = fmt.Fprintf(h, "|%s:%d:%d:%v", e.Path, e.Size, e.ModTime.Unix(), e.IsDir)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func cloneMediaMap(src map[string]MediaMeta) map[string]MediaMeta {
	dst := make(map[string]MediaMeta, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func EnrichMediaForDir(ctx context.Context, drv drivers.Driver, entries []drivers.FileEntry) map[string]MediaMeta {
	key := mediaCacheKey(drv, entries)
	now := time.Now()
	mediaCacheMu.Lock()
	if ce, ok := mediaCache[key]; ok && now.Before(ce.expires) {
		res := cloneMediaMap(ce.data)
		mediaCacheMu.Unlock()
		return res
	}
	mediaCacheMu.Unlock()

	out := map[string]MediaMeta{}
	posterByStem := map[string]string{}
	nfoByStem := map[string]string{}
	var folderPoster string

	for _, e := range entries {
		if e.IsDir {
			continue
		}
		lower := strings.ToLower(e.Name)
		if e.Category == "image" {
			if lower == "poster.jpg" || lower == "poster.png" || lower == "folder.jpg" || lower == "folder.png" || lower == "cover.jpg" || lower == "cover.png" {
				folderPoster = e.Path
			}
			stem := strings.ToLower(strings.TrimSuffix(e.Name, path.Ext(e.Name)))
			stem = strings.TrimSuffix(stem, "-poster")
			posterByStem[stem] = e.Path
		}
		if strings.HasSuffix(lower, ".nfo") {
			stem := strings.ToLower(strings.TrimSuffix(e.Name, ".nfo"))
			nfoByStem[stem] = e.Path
		}
	}

	var dirEntries []drivers.FileEntry
	for _, e := range entries {
		if e.IsDir {
			dirEntries = append(dirEntries, e)
			continue
		}
		if e.Category == "video" || e.Category == "image" {
			meta := ParseMediaFilename(e.Name)
			stem := strings.ToLower(strings.TrimSuffix(e.Name, path.Ext(e.Name)))
			if e.Category == "image" {
				meta.PosterPath = e.Path
			} else if p, ok := posterByStem[stem]; ok {
				meta.PosterPath = p
			} else if folderPoster != "" {
				meta.PosterPath = folderPoster
			}
			if np, ok := nfoByStem[stem]; ok {
				if rc, _, _, err := drv.Open(ctx, np, 0, 64*1024); err == nil {
					b, _ := io.ReadAll(io.LimitReader(rc, 64*1024))
					rc.Close()
					if nfo, err := ParseNFO(b); err == nil {
						applyNFO(&meta, nfo)
					}
				}
			}
			out[e.Path] = meta
		}
	}

	// Probe subdirectories with bounded concurrency to prevent rate limiting
	if len(dirEntries) > 0 {
		sem := make(chan struct{}, mediaProbeMaxConc)
		var wg sync.WaitGroup
		var outMu sync.Mutex
		for _, de := range dirEntries {
			if ctx.Err() != nil {
				break
			}
			wg.Add(1)
			sem <- struct{}{}
			go func(e drivers.FileEntry) {
				defer wg.Done()
				defer func() { <-sem }()
				meta := ParseMediaFilename(e.Name)
				if ctx.Err() == nil {
					if sub, err := drv.List(ctx, e.Path); err == nil {
						for _, se := range sub {
							sl := strings.ToLower(se.Name)
							if se.Category == "image" && (sl == "poster.jpg" || sl == "poster.png" || sl == "folder.jpg" || sl == "cover.jpg" || sl == "cover.png" || meta.PosterPath == "") {
								meta.PosterPath = se.Path
							}
							if se.Category == "video" && len(meta.Badges) == 0 {
								vm := ParseMediaFilename(se.Name)
								meta.Badges = vm.Badges
								if meta.Episode == "" {
									meta.Episode = vm.Episode
								}
							}
							if strings.HasSuffix(sl, ".nfo") && meta.Plot == "" {
								if rc, _, _, err := drv.Open(ctx, se.Path, 0, 64*1024); err == nil {
									b, _ := io.ReadAll(io.LimitReader(rc, 64*1024))
									rc.Close()
									if nfo, err := ParseNFO(b); err == nil {
										applyNFO(&meta, nfo)
									}
								}
							}
						}
					}
				}
				outMu.Lock()
				out[e.Path] = meta
				outMu.Unlock()
			}(de)
		}
		wg.Wait()
	}

	mediaCacheMu.Lock()
	if len(mediaCache) >= mediaCacheMaxEntries {
		for k, ce := range mediaCache {
			if now.After(ce.expires) {
				delete(mediaCache, k)
			}
		}
		if len(mediaCache) >= mediaCacheMaxEntries {
			mediaCache = map[string]mediaCacheEntry{}
		}
	}
	mediaCache[key] = mediaCacheEntry{
		expires: now.Add(mediaCacheTTL),
		data:    cloneMediaMap(out),
	}
	mediaCacheMu.Unlock()

	return out
}

func applyNFO(meta *MediaMeta, nfo nfoXML) {
	if strings.TrimSpace(nfo.Title) != "" {
		meta.CleanTitle = strings.TrimSpace(nfo.Title)
	}
	if strings.TrimSpace(nfo.Year) != "" {
		meta.Year = strings.TrimSpace(nfo.Year)
	}
	meta.Rating = strings.TrimSpace(nfo.Rating)
	meta.Plot = strings.TrimSpace(nfo.Plot)
	meta.Genres = nfo.Genres
	for _, a := range nfo.Actors {
		if strings.TrimSpace(a.Name) != "" {
			meta.Actors = append(meta.Actors, strings.TrimSpace(a.Name))
		}
	}
}

// ---------- 2. Duplicate File Finder ----------

type DuplicateGroup struct {
	Key         string              `json:"key"`
	Size        int64               `json:"size"`
	Reclaimable int64               `json:"reclaimable"`
	Items       []drivers.FileEntry `json:"items"`
}

type DuplicateReport struct {
	Mode             string           `json:"mode"`
	ScannedFiles     int              `json:"scannedFiles"`
	DuplicateGroups  []DuplicateGroup `json:"groups"`
	DuplicateFiles   int              `json:"duplicateFiles"`
	ReclaimableBytes int64            `json:"reclaimableBytes"`
}

func FindDuplicates(ctx context.Context, drv drivers.Driver, basePath, mode string) (DuplicateReport, error) {
	if mode == "" {
		mode = "hash"
	}
	clean, err := drivers.CleanRemotePath(basePath)
	if err != nil {
		return DuplicateReport{}, err
	}
	var allFiles []drivers.FileEntry
	var walk func(dir string)
	walk = func(dir string) {
		if len(allFiles) >= 5000 || ctx.Err() != nil {
			return
		}
		entries, err := drv.List(ctx, dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if e.IsDir {
				walk(e.Path)
			} else if e.Size > 0 {
				allFiles = append(allFiles, e)
			}
		}
	}
	walk(clean)

	rep := DuplicateReport{Mode: mode, ScannedFiles: len(allFiles), DuplicateGroups: []DuplicateGroup{}}
	buckets := map[string][]drivers.FileEntry{}

	if mode == "name_size" {
		for _, f := range allFiles {
			k := strings.ToLower(f.Name) + "|" + strconv.FormatInt(f.Size, 10)
			buckets[k] = append(buckets[k], f)
		}
	} else {
		bySize := map[int64][]drivers.FileEntry{}
		for _, f := range allFiles {
			bySize[f.Size] = append(bySize[f.Size], f)
		}
		for _, cands := range bySize {
			if len(cands) < 2 {
				continue
			}
			for _, f := range cands {
				if ctx.Err() != nil {
					break
				}
				h, err := drv.Hash(ctx, f.Path)
				if err != nil {
					continue
				}
				digest := h.SHA256
				if digest == "" {
					digest = h.SHA1
				}
				if digest == "" {
					continue
				}
				buckets[digest] = append(buckets[digest], f)
			}
		}
	}

	for k, items := range buckets {
		if len(items) < 2 {
			continue
		}
		sort.Slice(items, func(i, j int) bool { return items[i].ModTime.After(items[j].ModTime) })
		reclaim := items[0].Size * int64(len(items)-1)
		rep.DuplicateGroups = append(rep.DuplicateGroups, DuplicateGroup{
			Key:         k,
			Size:        items[0].Size,
			Reclaimable: reclaim,
			Items:       items,
		})
		rep.DuplicateFiles += len(items) - 1
		rep.ReclaimableBytes += reclaim
	}
	sort.Slice(rep.DuplicateGroups, func(i, j int) bool {
		return rep.DuplicateGroups[i].Reclaimable > rep.DuplicateGroups[j].Reclaimable
	})
	return rep, nil
}

// ---------- 3. Storage Space Analyzer ----------

type FolderUsage struct {
	Path      string `json:"path"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	FileCount int    `json:"fileCount"`
}

type CategoryUsage struct {
	Category string `json:"category"`
	Size     int64  `json:"size"`
	Count    int    `json:"count"`
}

type StorageAnalysis struct {
	BasePath     string              `json:"basePath"`
	TotalSize    int64               `json:"totalSize"`
	TotalFiles   int                 `json:"totalFiles"`
	TotalFolders int                 `json:"totalFolders"`
	Categories   []CategoryUsage     `json:"categories"`
	TopFolders   []FolderUsage       `json:"topFolders"`
	TopFiles     []drivers.FileEntry `json:"topFiles"`
}

func AnalyzeStorage(ctx context.Context, drv drivers.Driver, basePath string) (StorageAnalysis, error) {
	clean, err := drivers.CleanRemotePath(basePath)
	if err != nil {
		return StorageAnalysis{}, err
	}
	res := StorageAnalysis{BasePath: clean, Categories: []CategoryUsage{}, TopFolders: []FolderUsage{}, TopFiles: []drivers.FileEntry{}}
	catMap := map[string]*CategoryUsage{}
	var folders []FolderUsage
	var allFiles []drivers.FileEntry

	var walk func(dir string) (int64, int)
	walk = func(dir string) (int64, int) {
		if ctx.Err() != nil {
			return 0, 0
		}
		entries, err := drv.List(ctx, dir)
		if err != nil {
			return 0, 0
		}
		var dirSize int64
		var dirCount int
		for _, e := range entries {
			if e.IsDir {
				res.TotalFolders++
				sz, cnt := walk(e.Path)
				dirSize += sz
				dirCount += cnt
				folders = append(folders, FolderUsage{Path: e.Path, Name: e.Name, Size: sz, FileCount: cnt})
			} else {
				res.TotalFiles++
				res.TotalSize += e.Size
				dirSize += e.Size
				dirCount++
				cu, ok := catMap[e.Category]
				if !ok {
					cu = &CategoryUsage{Category: e.Category}
					catMap[e.Category] = cu
				}
				cu.Size += e.Size
				cu.Count++
				allFiles = append(allFiles, e)
			}
		}
		return dirSize, dirCount
	}
	walk(clean)

	for _, cu := range catMap {
		res.Categories = append(res.Categories, *cu)
	}
	sort.Slice(res.Categories, func(i, j int) bool { return res.Categories[i].Size > res.Categories[j].Size })
	sort.Slice(folders, func(i, j int) bool { return folders[i].Size > folders[j].Size })
	if len(folders) > 20 {
		folders = folders[:20]
	}
	res.TopFolders = folders

	sort.Slice(allFiles, func(i, j int) bool { return allFiles[i].Size > allFiles[j].Size })
	if len(allFiles) > 20 {
		allFiles = allFiles[:20]
	}
	res.TopFiles = allFiles
	return res, nil
}

// ---------- 4. Empty Folder Cleaner & Flatten Subfolders ----------

type CleanEmptyResult struct {
	DryRun       bool     `json:"dryRun"`
	EmptyFolders []string `json:"emptyFolders"`
	Removed      int      `json:"removed"`
}

func CleanEmptyFolders(ctx context.Context, drv drivers.Driver, basePath string, dryRun bool) (CleanEmptyResult, error) {
	clean, err := drivers.CleanRemotePath(basePath)
	if err != nil {
		return CleanEmptyResult{}, err
	}
	res := CleanEmptyResult{DryRun: dryRun, EmptyFolders: []string{}}
	var walk func(dir string) bool
	walk = func(dir string) bool {
		entries, err := drv.List(ctx, dir)
		if err != nil {
			return false
		}
		if len(entries) == 0 {
			return true
		}
		allEmpty := true
		for _, e := range entries {
			if e.IsDir {
				if walk(e.Path) {
					res.EmptyFolders = append(res.EmptyFolders, e.Path)
				} else {
					allEmpty = false
				}
			} else {
				allEmpty = false
			}
		}
		return allEmpty
	}
	walk(clean)

	if !dryRun {
		sort.Slice(res.EmptyFolders, func(i, j int) bool {
			return len(res.EmptyFolders[i]) > len(res.EmptyFolders[j])
		})
		for _, ep := range res.EmptyFolders {
			if err := drv.Delete(ctx, ep, false); err == nil {
				res.Removed++
			}
		}
	}
	return res, nil
}

type FlattenAction struct {
	SrcPath string `json:"srcPath"`
	DstPath string `json:"dstPath"`
	Folder  string `json:"folder"`
}

type FlattenResult struct {
	DryRun         bool            `json:"dryRun"`
	SingleFileOnly bool            `json:"singleFileOnly"`
	Actions        []FlattenAction `json:"actions"`
	Moved          int             `json:"moved"`
	RemovedFolders int             `json:"removedFolders"`
}

func FlattenSubfolders(ctx context.Context, drv drivers.Driver, basePath string, singleFileOnly, dryRun bool) (FlattenResult, error) {
	clean, err := drivers.CleanRemotePath(basePath)
	if err != nil {
		return FlattenResult{}, err
	}
	entries, err := drv.List(ctx, clean)
	if err != nil {
		return FlattenResult{}, err
	}
	existing := map[string]bool{}
	for _, e := range entries {
		existing[strings.ToLower(e.Name)] = true
	}
	res := FlattenResult{DryRun: dryRun, SingleFileOnly: singleFileOnly, Actions: []FlattenAction{}}
	foldersToRemove := []string{}

	for _, e := range entries {
		if !e.IsDir {
			continue
		}
		sub, err := drv.List(ctx, e.Path)
		if err != nil || len(sub) == 0 {
			continue
		}
		hasSubDir := false
		for _, se := range sub {
			if se.IsDir {
				hasSubDir = true
				break
			}
		}
		if hasSubDir {
			continue
		}
		if singleFileOnly && len(sub) != 1 {
			continue
		}
		for _, se := range sub {
			dstName := se.Name
			if existing[strings.ToLower(dstName)] {
				ext := path.Ext(dstName)
				stem := strings.TrimSuffix(dstName, ext)
				for n := 1; ; n++ {
					cand := fmt.Sprintf("%s_%d%s", stem, n, ext)
					if !existing[strings.ToLower(cand)] {
						dstName = cand
						break
					}
				}
			}
			existing[strings.ToLower(dstName)] = true
			dstPath := path.Join(clean, dstName)
			res.Actions = append(res.Actions, FlattenAction{SrcPath: se.Path, DstPath: dstPath, Folder: e.Path})
		}
		foldersToRemove = append(foldersToRemove, e.Path)
	}

	if !dryRun {
		for _, act := range res.Actions {
			if err := drv.Move(ctx, act.SrcPath, act.DstPath); err == nil {
				res.Moved++
			}
		}
		for _, f := range foldersToRemove {
			if sub, err := drv.List(ctx, f); err == nil && len(sub) == 0 {
				if err := drv.Delete(ctx, f, false); err == nil {
					res.RemovedFolders++
				}
			}
		}
	}
	return res, nil
}

// ---------- 5. Subtitle Auto-Discovery, Encoding Detection & SRT/ASS -> WebVTT Converter ----------

var (
	reSRTTiming = regexp.MustCompile(`(\d{2}):(\d{2}):(\d{2})[,.](\d{3})\s*-->\s*(\d{2}):(\d{2}):(\d{2})[,.](\d{3})`)
	reASSTags   = regexp.MustCompile(`\{[^}]*\}`)
)

func decodeWithEncoding(raw []byte, enc encoding.Encoding) (string, bool) {
	decoded, _, err := transform.Bytes(enc.NewDecoder(), raw)
	if err != nil {
		return "", false
	}
	return string(decoded), true
}

func scoreDecodedChinese(s string) int {
	score := 0
	for _, r := range s {
		switch {
		case r == utf8.RuneError:
			score -= 20
		case r >= 0x4E00 && r <= 0x9FFF: // CJK Unified Ideographs
			score += 3
		case r >= 0x3000 && r <= 0x303F || r >= 0xFF00 && r <= 0xFFEF: // CJK punctuation
			score += 2
		case r == '\n' || r == '\r' || r == '\t' || (r >= 0x20 && r <= 0x7E):
			score += 1
		case unicode.IsControl(r):
			score -= 5
		default:
			score -= 2
		}
	}
	return score
}

// DecodeSubtitleBytes automatically detects UTF-8 (with or without BOM),
// UTF-16 LE/BE, GB18030/GBK, and Big5, returning clean UTF-8 text.
func DecodeSubtitleBytes(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	// UTF-8 BOM
	if bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
		return string(raw[3:])
	}
	// UTF-16 LE BOM
	if bytes.HasPrefix(raw, []byte{0xFF, 0xFE}) {
		if s, ok := decodeWithEncoding(raw, xunicode.UTF16(xunicode.LittleEndian, xunicode.ExpectBOM)); ok {
			return s
		}
	}
	// UTF-16 BE BOM
	if bytes.HasPrefix(raw, []byte{0xFE, 0xFF}) {
		if s, ok := decodeWithEncoding(raw, xunicode.UTF16(xunicode.BigEndian, xunicode.ExpectBOM)); ok {
			return s
		}
	}
	// Valid UTF-8
	if utf8.Valid(raw) {
		return string(raw)
	}
	// Try GB18030 (superset of GBK/GB2312) and Big5, pick highest quality decode
	gbStr, gbOK := decodeWithEncoding(raw, simplifiedchinese.GB18030)
	big5Str, big5OK := decodeWithEncoding(raw, traditionalchinese.Big5)
	if gbOK && big5OK {
		gbScore := scoreDecodedChinese(gbStr)
		big5Score := scoreDecodedChinese(big5Str)
		if big5Score > gbScore {
			return big5Str
		}
		return gbStr
	}
	if gbOK {
		return gbStr
	}
	if big5OK {
		return big5Str
	}
	return string(raw)
}

func shiftVTTTimestamp(h, m, s, ms int, offsetMs int) string {
	total := ((h*60+m)*60+s)*1000 + ms + offsetMs
	if total < 0 {
		total = 0
	}
	nh := total / 3600000
	total %= 3600000
	nm := total / 60000
	total %= 60000
	ns := total / 1000
	nms := total % 1000
	return fmt.Sprintf("%02d:%02d:%02d.%03d", nh, nm, ns, nms)
}

func ConvertSubtitleToVTT(ext, content string, offsetMs int) string {
	ext = strings.ToLower(strings.TrimPrefix(ext, "."))
	content = strings.TrimPrefix(content, "\xef\xbb\xbf")
	content = strings.ReplaceAll(content, "\r\n", "\n")

	if ext == "ass" || ext == "ssa" {
		var b strings.Builder
		b.WriteString("WEBVTT\n\n")
		for _, line := range strings.Split(content, "\n") {
			if !strings.HasPrefix(line, "Dialogue:") {
				continue
			}
			fields := strings.SplitN(strings.TrimPrefix(line, "Dialogue:"), ",", 10)
			if len(fields) < 10 {
				continue
			}
			st := parseASSTime(strings.TrimSpace(fields[1]), offsetMs)
			ed := parseASSTime(strings.TrimSpace(fields[2]), offsetMs)
			txt := reASSTags.ReplaceAllString(fields[9], "")
			txt = strings.ReplaceAll(txt, "\\N", "\n")
			txt = strings.ReplaceAll(txt, "\\n", "\n")
			if st != "" && ed != "" && strings.TrimSpace(txt) != "" {
				b.WriteString(st + " --> " + ed + "\n" + strings.TrimSpace(txt) + "\n\n")
			}
		}
		return b.String()
	}

	lines := strings.Split(content, "\n")
	var out []string
	if !strings.HasPrefix(strings.TrimSpace(content), "WEBVTT") {
		out = append(out, "WEBVTT", "")
	}
	for _, line := range lines {
		if m := reSRTTiming.FindStringSubmatch(line); len(m) == 9 {
			sh, _ := strconv.Atoi(m[1])
			sm, _ := strconv.Atoi(m[2])
			ss, _ := strconv.Atoi(m[3])
			sms, _ := strconv.Atoi(m[4])
			eh, _ := strconv.Atoi(m[5])
			em, _ := strconv.Atoi(m[6])
			es, _ := strconv.Atoi(m[7])
			ems, _ := strconv.Atoi(m[8])
			out = append(out, shiftVTTTimestamp(sh, sm, ss, sms, offsetMs)+" --> "+shiftVTTTimestamp(eh, em, es, ems, offsetMs))
		} else {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func parseASSTime(ts string, offsetMs int) string {
	parts := strings.Split(ts, ":")
	if len(parts) != 3 {
		return ""
	}
	h, _ := strconv.Atoi(parts[0])
	m, _ := strconv.Atoi(parts[1])
	secParts := strings.Split(parts[2], ".")
	s, _ := strconv.Atoi(secParts[0])
	cs := 0
	if len(secParts) > 1 {
		cs, _ = strconv.Atoi(secParts[1])
	}
	return shiftVTTTimestamp(h, m, s, cs*10, offsetMs)
}

// ---------- 6. Enhanced Regex / Episode Batch Rename ----------

type BatchRenameReq struct {
	DriveID     string   `json:"driveId"`
	Paths       []string `json:"paths"`
	Prefix      string   `json:"prefix"`
	Suffix      string   `json:"suffix"`
	Find        string   `json:"find"`
	Replace     string   `json:"replace"`
	UseRegex    bool     `json:"useRegex"`
	CleanAds    bool     `json:"cleanAds"`
	CaseMode    string   `json:"caseMode"`
	Template    string   `json:"template"`
	StartNumber int      `json:"startNumber"`
	PadWidth    int      `json:"padWidth"`
	DryRun      bool     `json:"dryRun"`
}

type BatchRenameDiff struct {
	OldPath string `json:"oldPath"`
	NewPath string `json:"newPath"`
	OldName string `json:"oldName"`
	NewName string `json:"newName"`
}

type BatchRenameFailure struct {
	OldPath string `json:"oldPath"`
	NewPath string `json:"newPath"`
	Error   string `json:"error"`
}

var reAdDomain = regexp.MustCompile(`(?i)(www\.[a-z0-9\-]+\.[a-z]{2,}|[a-z0-9\-]+\.(com|net|org|cc|tv|me))`)

// cleanAdBrackets removes ad tags while preserving release years like (2024)/(1999)
// and legitimate edition markers like (Director's Cut) or (Remastered).
func cleanAdBrackets(stem string) string {
	return reBracketed.ReplaceAllStringFunc(stem, func(m string) string {
		if rePureYearParen.MatchString(m) || reEditionParen.MatchString(m) {
			return m
		}
		return " "
	})
}

func ComputeBatchRenameDiffs(req BatchRenameReq) ([]BatchRenameDiff, error) {
	if req.StartNumber <= 0 {
		req.StartNumber = 1
	}
	if req.PadWidth <= 0 || req.PadWidth > 6 {
		req.PadWidth = 3
	}
	var rx *regexp.Regexp
	if req.UseRegex && req.Find != "" {
		var err error
		rx, err = regexp.Compile(req.Find)
		if err != nil {
			return nil, fmt.Errorf("invalid regex: %w", err)
		}
	}
	diffs := make([]BatchRenameDiff, 0, len(req.Paths))
	for i, p := range req.Paths {
		dir := path.Dir(p)
		oldName := path.Base(p)
		ext := path.Ext(oldName)
		stem := strings.TrimSuffix(oldName, ext)
		newStem := stem

		if req.CleanAds {
			newStem = cleanAdBrackets(newStem)
			newStem = reAdDomain.ReplaceAllString(newStem, " ")
			newStem = strings.Join(strings.Fields(newStem), " ")
			if newStem == "" {
				newStem = stem
			}
		}

		if req.Template != "" {
			numFmt := fmt.Sprintf("%%0%dd", req.PadWidth)
			numStr := fmt.Sprintf(numFmt, req.StartNumber+i)
			replaced := strings.ReplaceAll(req.Template, "{n}", numStr)
			replaced = strings.ReplaceAll(replaced, "{name}", newStem)
			newStem = replaced
		} else {
			if rx != nil {
				newStem = rx.ReplaceAllString(newStem, req.Replace)
			} else if req.Find != "" {
				newStem = strings.ReplaceAll(newStem, req.Find, req.Replace)
			}
			newStem = req.Prefix + newStem + req.Suffix
		}

		switch req.CaseMode {
		case "lower":
			newStem = strings.ToLower(newStem)
		case "upper":
			newStem = strings.ToUpper(newStem)
		case "title":
			words := strings.Fields(newStem)
			for wi, w := range words {
				if len(w) > 0 {
					words[wi] = strings.ToUpper(w[:1]) + strings.ToLower(w[1:])
				}
			}
			newStem = strings.Join(words, " ")
		}

		newName := strings.TrimSpace(newStem) + ext
		if newName == "." || newName == ".." || strings.ContainsAny(newName, "/\\") || newName == "" || newName == ext {
			return nil, fmt.Errorf("invalid generated name for %s", oldName)
		}
		diffs = append(diffs, BatchRenameDiff{
			OldPath: p,
			NewPath: path.Join(dir, newName),
			OldName: oldName,
			NewName: newName,
		})
	}
	return diffs, nil
}

// ---------- 7. Remote URL Download to Drive (SSRF-Protected) ----------

func RemoteURLDownloadToDrive(ctx context.Context, tm *TransferManager, store *Store, driveID, targetDir, rawURL, customName string) (TransferRecord, error) {
	if driveID != "" {
		if cfg, ok := store.GetDrive(driveID); ok && cfg.Type == "open115" {
			return TransferRecord{}, errors.New("当前 115 开放平台直连驱动暂不支持上传或远程抓取到 115（需要官方开发者 upload_token 分片上传权限）；请改选本地/WebDAV/S3 网盘或通过 OpenList WebDAV 挂载")
		}
	}
	if err := drivers.ValidateEndpoint(rawURL, false); err != nil {
		return TransferRecord{}, err
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return TransferRecord{}, err
	}
	fileName := strings.TrimSpace(customName)
	if fileName == "" {
		fileName = path.Base(u.Path)
		if fileName == "" || fileName == "/" || fileName == "." {
			fileName = "download_" + time.Now().Format("20060102_150405")
		}
	}
	fileName = filepath.Base(strings.ReplaceAll(fileName, "\\", "/"))
	if strings.TrimSpace(targetDir) == "" {
		targetDir = "/"
	}
	if !safeUploadFilename(fileName) {
		return TransferRecord{}, errors.New("无效远程文件名")
	}
	targetDir, err = drivers.CleanRemotePath(targetDir)
	if err != nil {
		return TransferRecord{}, err
	}
	remotePath := path.Join(targetDir, fileName)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return TransferRecord{}, err
	}
	req.Header.Set("User-Agent", "CloudDeck/"+AppVersion)
	client := &http.Client{
		Timeout: 120 * time.Second,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return drivers.ValidateEndpoint(r.URL.String(), false)
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return TransferRecord{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return TransferRecord{}, fmt.Errorf("remote server returned HTTP %d", resp.StatusCode)
	}
	const maxRemoteBytes int64 = 512 << 20
	if resp.ContentLength > maxRemoteBytes {
		return TransferRecord{}, errors.New("远程抓取上限 512 MiB，未创建任务")
	}

	stagedDir := filepath.Join(store.DataDir(), "staging")
	if err := os.MkdirAll(stagedDir, 0o700); err != nil {
		return TransferRecord{}, err
	}
	f, err := os.CreateTemp(stagedDir, "url-*")
	if err != nil {
		return TransferRecord{}, err
	}
	tmpPath := f.Name()
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, maxRemoteBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return TransferRecord{}, copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return TransferRecord{}, closeErr
	}
	if n > maxRemoteBytes || (resp.ContentLength >= 0 && n != resp.ContentLength) {
		_ = os.Remove(tmpPath)
		return TransferRecord{}, errors.New("远程文件超出 512 MiB 或响应长度不符，未创建任务")
	}
	rec, err := tm.EnqueueStagedUpload(driveID, remotePath, tmpPath, n)
	if err != nil {
		_ = os.Remove(tmpPath)
		return TransferRecord{}, err
	}
	return rec, nil
}

// ---------- 8. Batch Export File List / M3U Playlist ----------

func ExportFileList(format, baseURL, token, driveID string, entries []drivers.FileEntry) (content string, contentType string, filename string) {
	switch strings.ToLower(format) {
	case "m3u":
		var b strings.Builder
		b.WriteString("#EXTM3U\n")
		for _, e := range entries {
			if e.IsDir {
				continue
			}
			q := url.Values{"driveId": {driveID}, "path": {e.Path}}
			if token != "" {
				q.Set("token", token)
			}
			b.WriteString(fmt.Sprintf("#EXTINF:-1,%s\n%s/api/stream?%s\n", e.Name, strings.TrimRight(baseURL, "/"), q.Encode()))
		}
		return b.String(), "audio/x-mpegurl; charset=utf-8", "clouddeck-playlist.m3u"
	case "csv":
		var b strings.Builder
		w := csv.NewWriter(&b)
		_ = w.Write([]string{"Name", "Path", "Type", "Size", "ModTime"})
		for _, e := range entries {
			_ = w.Write([]string{e.Name, e.Path, e.Category, strconv.FormatInt(e.Size, 10), e.ModTime.Format(time.RFC3339)})
		}
		w.Flush()
		return b.String(), "text/csv; charset=utf-8", "clouddeck-files.csv"
	case "md", "markdown":
		var b strings.Builder
		b.WriteString("# CloudDeck 文件清单\n\n")
		for _, e := range entries {
			icon := "📄"
			if e.IsDir {
				icon = "📁"
			}
			b.WriteString(fmt.Sprintf("- %s `%s` (%d B)\n", icon, e.Path, e.Size))
		}
		return b.String(), "text/markdown; charset=utf-8", "clouddeck-files.md"
	default:
		var b strings.Builder
		for _, e := range entries {
			b.WriteString(e.Path + "\n")
		}
		return b.String(), "text/plain; charset=utf-8", "clouddeck-files.txt"
	}
}
