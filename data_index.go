package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"clouddeck/drivers"
	_ "modernc.org/sqlite"
)

type IndexStatus struct {
	DriveID   string    `json:"driveId"`
	Status    string    `json:"status"`
	Count     int64     `json:"count"`
	IndexedAt time.Time `json:"indexedAt"`
	Content   bool      `json:"content"`
	Error     string    `json:"error,omitempty"`
}
type IndexedFile struct {
	DriveID   string    `json:"driveId"`
	DriveName string    `json:"driveName"`
	Path      string    `json:"path"`
	Name      string    `json:"name"`
	Category  string    `json:"category"`
	Size      int64     `json:"size"`
	Modified  time.Time `json:"modified"`
	Excerpt   string    `json:"excerpt,omitempty"`
}
type IndexQuery struct {
	Query    string `json:"query"`
	DriveID  string `json:"driveId"`
	Category string `json:"category"`
	MinBytes int64  `json:"minBytes"`
	MaxBytes int64  `json:"maxBytes"`
	Before   string `json:"before"`
	After    string `json:"after"`
	Page     int    `json:"page"`
	Limit    int    `json:"limit"`
}
type IndexResults struct {
	Items []IndexedFile `json:"items"`
	Total int64         `json:"total"`
	Page  int           `json:"page"`
	Limit int           `json:"limit"`
}
type SavedFolder struct {
	ID    string     `json:"id"`
	Name  string     `json:"name"`
	Query IndexQuery `json:"query"`
}
type IndexGroup struct {
	DriveID   string `json:"driveId"`
	DriveName string `json:"driveName"`
	Category  string `json:"category"`
	Count     int64  `json:"count"`
	Size      int64  `json:"size"`
}
type DataIndex struct {
	db        *sql.DB
	store     *Store
	getDriver func(string) (drivers.Driver, error)
	ctx       context.Context
	cancel    context.CancelFunc
	mu        sync.Mutex
	running   bool
	closed    bool
	jobCancel context.CancelFunc
	wg        sync.WaitGroup
	initErr   error
}

func NewDataIndex(store *Store, getDriver func(string) (drivers.Driver, error)) *DataIndex {
	ctx, c := context.WithCancel(context.Background())
	x := &DataIndex{store: store, getDriver: getDriver, ctx: ctx, cancel: c}
	p := filepath.Join(store.DataDir(), "index-v19.sqlite")
	db, e := sql.Open("sqlite", p)
	if e != nil {
		x.initErr = e
		return x
	}
	x.db = db
	db.SetMaxOpenConns(1)
	schema := []string{
		"PRAGMA journal_mode=WAL", "PRAGMA busy_timeout=5000", "PRAGMA foreign_keys=ON", "PRAGMA secure_delete=ON",
		"CREATE TABLE IF NOT EXISTS files(drive TEXT NOT NULL,path TEXT NOT NULL,name TEXT NOT NULL,category TEXT NOT NULL,size INTEGER NOT NULL,mtime INTEGER NOT NULL,content TEXT NOT NULL DEFAULT '',PRIMARY KEY(drive,path))",
		"CREATE INDEX IF NOT EXISTS files_category ON files(drive,category,size,mtime)",
		"CREATE VIRTUAL TABLE IF NOT EXISTS file_fts USING fts5(drive UNINDEXED,path,name,content,tokenize='trigram')",
		"CREATE TABLE IF NOT EXISTS status(drive TEXT PRIMARY KEY,status TEXT NOT NULL,count INTEGER NOT NULL DEFAULT 0,at INTEGER NOT NULL DEFAULT 0,content INTEGER NOT NULL DEFAULT 0,error TEXT NOT NULL DEFAULT '',fingerprint TEXT NOT NULL DEFAULT '')",
		"CREATE TABLE IF NOT EXISTS folders(id TEXT PRIMARY KEY,name TEXT NOT NULL,query TEXT NOT NULL)",
		"UPDATE status SET status='interrupted',error='上次构建已中断，保留最近成功的索引' WHERE status='running'",
	}
	for _, q := range schema {
		if _, e = db.Exec(q); e != nil {
			x.initErr = e
			db.Close()
			x.db = nil
			break
		}
	}
	if x.db != nil {
		_ = os.Chmod(p, 0600)
	}
	if x.Ready() {
		x.wg.Add(1)
		go x.autoIndexLoop()
	}
	return x
}
func (x *DataIndex) autoIndexLoop() {
	defer x.wg.Done()
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	attempt := map[string]time.Time{}
	for {
		select {
		case <-x.ctx.Done():
			return
		case <-ticker.C:
			if !x.store.GetSettings().AutoIndex || x.Busy() {
				continue
			}
			statuses, e := x.Status()
			if e != nil {
				continue
			}
			for _, s := range statuses {
				if s.IndexedAt.IsZero() {
					continue
				}
				drive, ok := x.store.GetDrive(s.DriveID)
				if !ok {
					continue
				}
				interval := 30 * time.Second
				if drive.Type != "local" {
					interval = 5 * time.Minute
				}
				if s.Status != "ready" {
					interval = 5 * time.Minute
				}
				if time.Since(s.IndexedAt) >= interval && time.Since(attempt[s.DriveID]) >= interval {
					if x.Start(s.DriveID, s.Content) == nil {
						attempt[s.DriveID] = time.Now()
						break
					}
				}
			}
		}
	}
}
func (x *DataIndex) Close() {
	x.mu.Lock()
	if !x.closed {
		x.closed = true
		x.cancel()
	}
	x.mu.Unlock()
	x.wg.Wait()
	if x.db != nil {
		x.db.Close()
	}
}
func (x *DataIndex) Ready() bool { return x.db != nil && x.initErr == nil }
func mountFingerprint(store *Store, d drivers.DriveConfig) string {
	b, _ := json.Marshal([]string{d.Type, d.RootPath, d.Endpoint, d.Bucket, d.Region, d.Username, d.AppID, d.AccessKey, d.AccessToken, d.Password, d.SecretKey, strconv.FormatBool(d.PathStyle)})
	h := hmac.New(sha256.New, store.masterKey)
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}
func (x *DataIndex) Status() ([]IndexStatus, error) {
	if !x.Ready() {
		return nil, errors.New("索引数据库不可用")
	}
	rows, e := x.db.Query("SELECT drive,status,count,at,content,error FROM status")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	m := map[string]IndexStatus{}
	for rows.Next() {
		var s IndexStatus
		var at int64
		if e = rows.Scan(&s.DriveID, &s.Status, &s.Count, &at, &s.Content, &s.Error); e != nil {
			return nil, e
		}
		if at > 0 {
			s.IndexedAt = time.Unix(at, 0).UTC()
		}
		m[s.DriveID] = s
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	out := []IndexStatus{}
	for _, d := range x.store.ListDrives(true) {
		s, ok := m[d.ID]
		if !ok {
			s = IndexStatus{DriveID: d.ID, Status: "not_indexed"}
		}
		out = append(out, s)
	}
	return out, nil
}
func (x *DataIndex) Start(drive string, content bool) error {
	if !x.Ready() {
		return errors.New("索引数据库不可用")
	}
	ds := []drivers.DriveConfig{}
	for _, d := range x.store.ListDrives(false) {
		if drive == "" || d.ID == drive {
			ds = append(ds, d)
		}
	}
	if len(ds) == 0 {
		return errors.New("没有可建立索引的网盘")
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.closed || x.running {
		return errors.New("索引正在构建或已关闭")
	}
	x.running = true
	ctx, c := context.WithTimeout(x.ctx, 30*time.Minute)
	x.jobCancel = c
	x.wg.Add(1)
	go func() {
		defer x.wg.Done()
		defer c()
		defer func() { x.mu.Lock(); x.running = false; x.jobCancel = nil; x.mu.Unlock() }()
		for _, d := range ds {
			if ctx.Err() != nil {
				return
			}
			if e := x.refresh(ctx, d, content); e != nil {
				status := "failed"
				if ctx.Err() != nil {
					status = "interrupted"
				}
				_, _ = x.db.Exec("UPDATE status SET status=?,error=? WHERE drive=?", status, "扫描或建立索引失败；保留最近成功的索引", d.ID)
			}
		}
	}()
	return nil
}
func (x *DataIndex) Cancel() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.jobCancel == nil {
		return errors.New("没有运行中的索引任务")
	}
	x.jobCancel()
	return nil
}
func (x *DataIndex) Busy() bool { x.mu.Lock(); defer x.mu.Unlock(); return x.running }

type cacheRow struct {
	entry   drivers.FileEntry
	content string
	mtime   int64
}

func mtimeKey(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}
func textIndexable(e drivers.FileEntry) bool {
	if e.Category != "doc" || e.Size <= 0 || e.Size > 65536 {
		return false
	}
	switch strings.ToLower(e.Ext) {
	case "txt", "md", "markdown", "csv", "json", "xml", "yaml", "yml", "toml", "ini", "log", "go", "js", "ts", "py", "java", "c", "cpp", "h", "rs", "html", "css", "sh", "sql":
		return true
	}
	return false
}
func (x *DataIndex) privateLocalPath(d drivers.DriveConfig, p string) bool {
	if d.Type != "local" {
		return false
	}
	actual := localActual(d.RootPath, p)
	data := localActual(x.store.DataDir(), "/")
	defaultDrive := localActual(x.store.DataDir(), "/MyCloudDrive")
	if localOverlap(defaultDrive, actual) && (actual == defaultDrive || strings.HasPrefix(actual, defaultDrive+string(filepath.Separator))) {
		return false
	}
	return actual == data || strings.HasPrefix(actual, strings.TrimRight(data, string(filepath.Separator))+string(filepath.Separator))
}
func (x *DataIndex) refresh(ctx context.Context, cfg drivers.DriveConfig, content bool) error {
	if _, e := x.db.ExecContext(ctx, "INSERT INTO status(drive,status) VALUES(?, 'running') ON CONFLICT(drive) DO UPDATE SET status='running',error=''", cfg.ID); e != nil {
		return e
	}
	drv, e := x.getDriver(cfg.ID)
	if e != nil {
		return e
	}
	if x.privateLocalPath(cfg, "/") {
		return errors.New("不索引 CloudDeck 私有数据目录")
	}
	old := map[string]cacheRow{}
	if content {
		// Only reuse plaintext if the same mount mapping was indexed successfully.
		var fp string
		_ = x.db.QueryRowContext(ctx, "SELECT fingerprint FROM status WHERE drive=?", cfg.ID).Scan(&fp)
		if fp == mountFingerprint(x.store, cfg) {
			rows, e := x.db.QueryContext(ctx, "SELECT path,size,mtime,content FROM files WHERE drive=? AND content<>''", cfg.ID)
			if e != nil {
				return e
			}
			for rows.Next() {
				var p string
				var r cacheRow
				if e = rows.Scan(&p, &r.entry.Size, &r.mtime, &r.content); e != nil {
					rows.Close()
					return e
				}
				old[p] = r
			}
			e = rows.Err()
			rows.Close()
			if e != nil {
				return e
			}
		}
	}
	var all []cacheRow
	stack := []string{"/"}
	seen := map[string]bool{}
	var contentBytes int64
	for len(stack) > 0 {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		dir := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[dir] || len(seen) >= 5000 {
			return errors.New("索引目录上限或循环")
		}
		seen[dir] = true
		list, e := drv.List(ctx, dir)
		if e != nil {
			return e
		}
		for _, f := range list {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			clean, e := drivers.CleanRemotePath(f.Path)
			if e != nil || path.Dir(clean) != dir || clean == dir {
				return errors.New("驱动返回不安全路径")
			}
			if reservedAuto(clean) || x.privateLocalPath(cfg, clean) {
				continue
			}
			if f.IsDir {
				if strings.Count(clean, "/") > 64 {
					return errors.New("目录深度限制")
				}
				stack = append(stack, clean)
				continue
			}
			if f.Size < 0 || len(all) >= 50000 {
				return errors.New("索引超过 50000 文件或存在未知大小")
			}
			f.Path = clean
			r := cacheRow{entry: f, mtime: mtimeKey(f.ModTime)}
			if content && textIndexable(f) && contentBytes < 32*1024*1024 {
				if prev, ok := old[clean]; ok && r.mtime != 0 && prev.mtime == r.mtime && prev.entry.Size == f.Size {
					r.content = prev.content
				} else {
					rc, _, _, err := drv.Open(ctx, clean, 0, 0)
					if err != nil {
						return err
					}
					b, err := io.ReadAll(io.LimitReader(&contextReader{ctx: ctx, r: rc}, 65537))
					rc.Close()
					if err != nil {
						return err
					}
					if int64(len(b)) == f.Size && utf8.Valid(b) {
						r.content = strings.ReplaceAll(string(b), "\x00", " ")
					}
				}
				if contentBytes+int64(len(r.content)) > 32*1024*1024 {
					r.content = ""
				}
				contentBytes += int64(len(r.content))
			}
			all = append(all, r)
		}
	}
	current, ok := x.store.GetDrive(cfg.ID)
	if !ok || mountFingerprint(x.store, current) != mountFingerprint(x.store, cfg) {
		return errors.New("挂载配置已变化")
	}
	tx, e := x.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	// Incremental transactional diff: metadata scan remains bounded; unchanged
	// rows and their FTS entries are retained, including text from the last scan.
	existing := map[string]cacheRow{}
	rows, e := tx.QueryContext(ctx, "SELECT path,name,category,size,mtime,content FROM files WHERE drive=?", cfg.ID)
	if e != nil {
		return e
	}
	for rows.Next() {
		var r cacheRow
		if e = rows.Scan(&r.entry.Path, &r.entry.Name, &r.entry.Category, &r.entry.Size, &r.mtime, &r.content); e != nil {
			rows.Close()
			return e
		}
		existing[r.entry.Path] = r
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	fstmt, e := tx.PrepareContext(ctx, "INSERT OR REPLACE INTO files(drive,path,name,category,size,mtime,content) VALUES(?,?,?,?,?,?,?)")
	if e != nil {
		return e
	}
	defer fstmt.Close()
	fts, e := tx.PrepareContext(ctx, "INSERT INTO file_fts(drive,path,name,content) VALUES(?,?,?,?)")
	if e != nil {
		return e
	}
	defer fts.Close()
	for _, r := range all {
		f := r.entry
		old, ok := existing[f.Path]
		delete(existing, f.Path)
		if ok && old.entry.Name == f.Name && old.entry.Category == f.Category && old.entry.Size == f.Size && old.mtime == r.mtime && old.content == r.content {
			continue
		}
		if ok {
			if _, e = tx.ExecContext(ctx, "DELETE FROM file_fts WHERE drive=? AND path=?", cfg.ID, f.Path); e != nil {
				return e
			}
		}
		if _, e = fstmt.ExecContext(ctx, cfg.ID, f.Path, f.Name, f.Category, f.Size, r.mtime, r.content); e != nil {
			return e
		}
		if _, e = fts.ExecContext(ctx, cfg.ID, f.Path, f.Name, r.content); e != nil {
			return e
		}
	}
	for p := range existing {
		if _, e = tx.ExecContext(ctx, "DELETE FROM file_fts WHERE drive=? AND path=?", cfg.ID, p); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, "DELETE FROM files WHERE drive=? AND path=?", cfg.ID, p); e != nil {
			return e
		}
	}
	if _, e = tx.ExecContext(ctx, "UPDATE status SET status='ready',count=?,at=?,content=?,error='',fingerprint=? WHERE drive=?", len(all), time.Now().Unix(), content, mountFingerprint(x.store, cfg), cfg.ID); e != nil {
		return e
	}
	return tx.Commit()
}
func (x *DataIndex) visibleDrives(allow []string) (map[string]string, error) {
	if !x.Ready() {
		return nil, errors.New("索引数据库不可用")
	}
	rows, e := x.db.Query("SELECT drive,fingerprint FROM status WHERE at>0")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	fp := map[string]string{}
	for rows.Next() {
		var id, k string
		if e = rows.Scan(&id, &k); e != nil {
			return nil, e
		}
		fp[id] = k
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	out := map[string]string{}
	allowed := map[string]bool{}
	for _, id := range allow {
		allowed[id] = true
	}
	for _, d := range x.store.ListDrives(false) {
		if allow != nil && !allowed[d.ID] {
			continue
		}
		if fp[d.ID] == mountFingerprint(x.store, d) {
			out[d.ID] = d.Name
		}
	}
	return out, nil
}
func placeholders(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }
func escapeLike(s string) string {
	return strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(s)
}
func (x *DataIndex) Search(ctx context.Context, q IndexQuery, allow []string) (IndexResults, error) {
	res := IndexResults{Items: []IndexedFile{}, Page: q.Page, Limit: q.Limit}
	if res.Page < 1 {
		res.Page = 1
	}
	if res.Page > 10000 {
		return res, errors.New("页码过大")
	}
	if res.Limit < 1 || res.Limit > 200 {
		res.Limit = 50
	}
	if len(q.Query) > 512 || q.MinBytes < 0 || q.MaxBytes < 0 || (q.MaxBytes > 0 && q.MinBytes > q.MaxBytes) {
		return res, errors.New("查询参数无效")
	}
	ds, e := x.visibleDrives(allow)
	if e != nil {
		return res, e
	}
	if q.DriveID != "" {
		if name, ok := ds[q.DriveID]; ok {
			ds = map[string]string{q.DriveID: name}
		} else {
			return res, nil
		}
	}
	if len(ds) == 0 {
		return res, nil
	}
	args := []any{}
	for id := range ds {
		args = append(args, id)
	}
	where := []string{"f.drive IN (" + placeholders(len(args)) + ")"}
	from := "files f"
	q.Query = strings.TrimSpace(q.Query)
	if q.Query != "" {
		if utf8.RuneCountInString(q.Query) >= 3 {
			from = "files f JOIN file_fts ON f.drive=file_fts.drive AND f.path=file_fts.path"
			where = append(where, "file_fts MATCH ?")
			args = append(args, "\""+strings.ReplaceAll(q.Query, "\"", "\"\"")+"\"")
		} else {
			where = append(where, "(f.name LIKE ? ESCAPE '\\' OR f.path LIKE ? ESCAPE '\\' OR f.content LIKE ? ESCAPE '\\')")
			v := "%" + escapeLike(q.Query) + "%"
			args = append(args, v, v, v)
		}
	}
	if q.Category != "" && q.Category != "all" {
		where = append(where, "f.category=?")
		args = append(args, q.Category)
	}
	if q.MinBytes > 0 {
		where = append(where, "f.size>=?")
		args = append(args, q.MinBytes)
	}
	if q.MaxBytes > 0 {
		where = append(where, "f.size<=?")
		args = append(args, q.MaxBytes)
	}
	for _, date := range []struct{ v, op string }{{q.Before, "<"}, {q.After, ">="}} {
		if date.v != "" {
			t, e := time.Parse("2006-01-02", date.v)
			if e != nil {
				return res, errors.New("日期格式需为 YYYY-MM-DD")
			}
			where = append(where, "f.mtime "+date.op+" ?")
			args = append(args, t.UnixNano())
		}
	}
	clause := " FROM " + from + " WHERE " + strings.Join(where, " AND ")
	if e = x.db.QueryRowContext(ctx, "SELECT COUNT(*)"+clause, args...).Scan(&res.Total); e != nil {
		return res, e
	}
	args = append(args, res.Limit, (res.Page-1)*res.Limit)
	rows, e := x.db.QueryContext(ctx, "SELECT f.drive,f.path,f.name,f.category,f.size,f.mtime,substr(f.content,1,160)"+clause+" ORDER BY f.mtime DESC,f.drive,f.path LIMIT ? OFFSET ?", args...)
	if e != nil {
		return res, e
	}
	defer rows.Close()
	for rows.Next() {
		var it IndexedFile
		var mt int64
		if e = rows.Scan(&it.DriveID, &it.Path, &it.Name, &it.Category, &it.Size, &mt, &it.Excerpt); e != nil {
			return res, e
		}
		it.DriveName = ds[it.DriveID]
		if mt != 0 {
			it.Modified = time.Unix(0, mt).UTC()
		}
		res.Items = append(res.Items, it)
	}
	return res, rows.Err()
}
func (x *DataIndex) Groups(ctx context.Context, allow []string) ([]IndexGroup, error) {
	ds, e := x.visibleDrives(allow)
	if e != nil {
		return nil, e
	}
	out := []IndexGroup{}
	if len(ds) == 0 {
		return out, nil
	}
	args := []any{}
	for id := range ds {
		args = append(args, id)
	}
	rows, e := x.db.QueryContext(ctx, "SELECT drive,category,COUNT(*),SUM(size) FROM files WHERE drive IN ("+placeholders(len(args))+") GROUP BY drive,category ORDER BY SUM(size) DESC", args...)
	if e != nil {
		return out, e
	}
	defer rows.Close()
	for rows.Next() {
		var g IndexGroup
		if e = rows.Scan(&g.DriveID, &g.Category, &g.Count, &g.Size); e != nil {
			return out, e
		}
		g.DriveName = ds[g.DriveID]
		out = append(out, g)
	}
	return out, rows.Err()
}
func (x *DataIndex) Folders() ([]SavedFolder, error) {
	rows, e := x.db.Query("SELECT id,name,query FROM folders ORDER BY name")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []SavedFolder{}
	for rows.Next() {
		var f SavedFolder
		var q string
		if e = rows.Scan(&f.ID, &f.Name, &q); e != nil {
			return nil, e
		}
		if e = json.Unmarshal([]byte(q), &f.Query); e != nil {
			return nil, e
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
func (x *DataIndex) SaveFolder(f SavedFolder) (SavedFolder, error) {
	if !x.Ready() {
		return f, errors.New("索引不可用")
	}
	f.Name = strings.TrimSpace(f.Name)
	if f.Name == "" || len(f.Name) > 120 || len(f.Query.Query) > 512 {
		return f, errors.New("名称或查询无效")
	}
	if f.ID == "" {
		var count int
		if e := x.db.QueryRow("SELECT COUNT(*) FROM folders").Scan(&count); e != nil {
			return f, e
		}
		if count >= 100 {
			return f, errors.New("智能文件夹已达上限")
		}
		id, e := randomHexStrict(12)
		if e != nil {
			return f, e
		}
		f.ID = id
	}
	f.Query.Page = 1
	f.Query.Limit = 50
	b, e := json.Marshal(f.Query)
	if e != nil {
		return f, e
	}
	_, e = x.db.Exec("INSERT INTO folders(id,name,query) VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name,query=excluded.query", f.ID, f.Name, string(b))
	return f, e
}
func (x *DataIndex) DeleteFolder(id string) error {
	if !x.Ready() {
		return errors.New("索引不可用")
	}
	_, e := x.db.Exec("DELETE FROM folders WHERE id=?", id)
	return e
}
func parseIndexInt(s string) int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }
