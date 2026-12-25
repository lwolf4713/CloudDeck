package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"clouddeck/drivers"
)

type TransferRecord struct {
	ID           string    `json:"id"`
	Direction    string    `json:"direction"` // "upload", "download", "cross_copy", "cross_move"
	DriveID      string    `json:"driveId"`
	DstDriveID   string    `json:"dstDriveId,omitempty"`
	FileName     string    `json:"fileName"`
	RemotePath   string    `json:"remotePath"`
	DstPath      string    `json:"dstPath,omitempty"`
	LocalPath    string    `json:"localPath"`
	PartPath     string    `json:"partPath,omitempty"`
	ConflictRule string    `json:"conflictRule,omitempty"` // skip, rename, overwrite
	IsDir        bool      `json:"isDir,omitempty"`
	Verified     bool      `json:"verified,omitempty"`
	RetryCount   int       `json:"retryCount,omitempty"`
	TotalBytes   int64     `json:"totalBytes"`
	DoneBytes    int64     `json:"doneBytes"`
	SpeedBps     int64     `json:"speedBps"`
	ETASeconds   int64     `json:"etaSeconds"`
	Status       string    `json:"status"` // queued, running, paused, completed, failed, canceled
	Error        string    `json:"error,omitempty"`
	CreatedAt    time.Time `json:"createdAt"`
	CompletedAt  time.Time `json:"completedAt,omitempty"`
}

type CrossTransferRequest struct {
	SrcDriveID   string
	SrcPath      string
	DstDriveID   string
	DstPath      string
	Mode         string // "copy" or "move"
	ConflictRule string // "skip", "rename", "overwrite"
}

type activeTransfer struct {
	rec        TransferRecord
	cancel     context.CancelFunc
	paused     atomic.Bool
	resumeC    chan struct{}
	mu         sync.Mutex
	generation uint64
	running    bool
	inQueue    bool
}

type transferQueueItem struct {
	task       *activeTransfer
	generation uint64
}

// dynamicSem provides a race-free, dynamically resizable concurrency limiter.
type dynamicSem struct {
	mu    sync.Mutex
	cond  *sync.Cond
	inUse int
	limit int
}

func newDynamicSem(limit int) *dynamicSem {
	if limit < 1 {
		limit = 1
	}
	d := &dynamicSem{limit: limit}
	d.cond = sync.NewCond(&d.mu)
	return d
}

func (d *dynamicSem) SetLimit(limit int) {
	if limit < 1 {
		limit = 1
	}
	d.mu.Lock()
	d.limit = limit
	d.cond.Broadcast()
	d.mu.Unlock()
}

func (d *dynamicSem) Acquire(ctx context.Context) bool {
	stop := context.AfterFunc(ctx, func() {
		d.mu.Lock()
		d.cond.Broadcast()
		d.mu.Unlock()
	})
	defer stop()
	d.mu.Lock()
	defer d.mu.Unlock()
	for d.inUse >= d.limit {
		if ctx.Err() != nil {
			return false
		}
		d.cond.Wait()
	}
	if ctx.Err() != nil {
		return false
	}
	d.inUse++
	return true
}

func (d *dynamicSem) Release() {
	d.mu.Lock()
	if d.inUse > 0 {
		d.inUse--
	}
	d.cond.Signal()
	d.mu.Unlock()
}

// tokenBucket implements a thread-safe bandwidth rate limiter (bytes/sec).
type tokenBucket struct {
	mu       sync.Mutex
	rateBps  int64
	tokens   float64
	lastTime time.Time
}

func newTokenBucket(kbps int) *tokenBucket {
	return &tokenBucket{
		rateBps:  int64(kbps) * 1024,
		tokens:   float64(kbps) * 1024,
		lastTime: time.Now(),
	}
}

func (tb *tokenBucket) SetKBps(kbps int) {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	tb.rateBps = int64(kbps) * 1024
	if tb.rateBps > 0 && tb.tokens > float64(tb.rateBps) {
		tb.tokens = float64(tb.rateBps)
	}
	tb.lastTime = time.Now()
}

func (tb *tokenBucket) Wait(ctx context.Context, n int) error {
	if n <= 0 {
		return nil
	}
	for {
		tb.mu.Lock()
		rate := tb.rateBps
		if rate <= 0 {
			tb.mu.Unlock()
			return nil
		}
		now := time.Now()
		elapsed := now.Sub(tb.lastTime).Seconds()
		tb.lastTime = now
		tb.tokens += elapsed * float64(rate)
		maxBurst := float64(rate)
		if maxBurst < 64*1024 {
			maxBurst = 64 * 1024
		}
		if tb.tokens > maxBurst {
			tb.tokens = maxBurst
		}
		if tb.tokens >= float64(n) {
			tb.tokens -= float64(n)
			tb.mu.Unlock()
			return nil
		}
		need := float64(n) - tb.tokens
		waitDur := time.Duration(need / float64(rate) * float64(time.Second))
		if waitDur < 10*time.Millisecond {
			waitDur = 10 * time.Millisecond
		}
		tb.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(waitDur):
		}
	}
}

type TransferManager struct {
	store             *Store
	getDriver         func(driveID string) (drivers.Driver, error)
	mu                sync.Mutex
	tasks             map[string]*activeTransfer
	queue             chan transferQueueItem
	limiter           *tokenBucket
	sem               *dynamicSem
	ctx               context.Context
	cancel            context.CancelFunc
	closed            bool
	wg                sync.WaitGroup
	closeOnce         sync.Once
	onBeforeOverwrite func(ctx context.Context, driveID, vpath, reason string)
	onTransferDone    func(rec TransferRecord)
}

func NewTransferManager(store *Store, getDriver func(string) (drivers.Driver, error)) *TransferManager {
	st := store.GetSettings()
	mc := st.MaxConcurrent
	if mc < 1 {
		mc = 3
	}
	ctx, cancel := context.WithCancel(context.Background())
	tm := &TransferManager{
		store:     store,
		getDriver: getDriver,
		tasks:     map[string]*activeTransfer{},
		queue:     make(chan transferQueueItem, 256),
		limiter:   newTokenBucket(st.SpeedLimitKBps),
		sem:       newDynamicSem(mc),
		ctx:       ctx,
		cancel:    cancel,
	}
	// Restore interrupted/failed tasks from previous session for one-click resume/retry
	for _, rec := range store.ListPendingTransfers() {
		if rec.ID == "" {
			continue
		}
		if rec.Status == "running" || rec.Status == "queued" {
			rec.Status = "paused"
		}
		rec.SpeedBps = 0
		rec.ETASeconds = 0
		at := &activeTransfer{
			rec:     rec,
			resumeC: make(chan struct{}, 1),
		}
		if rec.Status == "paused" {
			at.paused.Store(true)
		}
		tm.tasks[rec.ID] = at
	}
	tm.wg.Add(1)
	go tm.dispatchLoop()
	return tm
}

func (tm *TransferManager) SetHooks(
	onBeforeOverwrite func(ctx context.Context, driveID, vpath, reason string),
	onTransferDone func(rec TransferRecord),
) {
	tm.mu.Lock()
	tm.onBeforeOverwrite = onBeforeOverwrite
	tm.onTransferDone = onTransferDone
	tm.mu.Unlock()
}

func (tm *TransferManager) UpdateLimits(maxConcurrent, speedLimitKBps int) {
	tm.limiter.SetKBps(speedLimitKBps)
	if maxConcurrent < 1 {
		maxConcurrent = 1
	}
	if maxConcurrent > 5 {
		maxConcurrent = 5
	}
	tm.sem.SetLimit(maxConcurrent)
}

func (tm *TransferManager) ApplySettings(st AppSettings) {
	tm.limiter.SetKBps(st.SpeedLimitKBps)
	mc := st.MaxConcurrent
	if mc < 1 {
		mc = 1
	}
	if mc > 5 {
		mc = 5
	}
	tm.sem.SetLimit(mc)
}

func (tm *TransferManager) persistPending() {
	if tm.store == nil {
		return
	}
	tm.mu.Lock()
	out := make([]TransferRecord, 0, len(tm.tasks))
	for _, t := range tm.tasks {
		t.mu.Lock()
		if t.rec.Status == "queued" || t.rec.Status == "running" || t.rec.Status == "paused" || t.rec.Status == "failed" {
			out = append(out, t.rec)
		}
		t.mu.Unlock()
	}
	tm.mu.Unlock()
	tm.store.SavePendingTransfers(out)
}

func (tm *TransferManager) dispatchLoop() {
	defer tm.wg.Done()
	for {
		select {
		case <-tm.ctx.Done():
			return
		case item := <-tm.queue:
			if item.task == nil || !tm.sem.Acquire(tm.ctx) {
				return
			}
			tm.wg.Add(1)
			go func(q transferQueueItem) {
				defer tm.wg.Done()
				defer tm.sem.Release()
				tm.execute(q.task, q.generation)
			}(item)
		}
	}
}

// Close stops accepting work, persists recoverable tasks, cancels queued/running work and waits for workers.
func (tm *TransferManager) Close() {
	tm.closeOnce.Do(func() {
		tm.persistPending()
		tm.mu.Lock()
		tm.closed = true
		for _, task := range tm.tasks {
			task.paused.Store(false)
			task.mu.Lock()
			if task.cancel != nil {
				task.cancel()
			}
			task.rec.Status = "canceled"
			task.generation++
			task.mu.Unlock()
		}
		tm.mu.Unlock()
		tm.cancel()
		tm.wg.Wait()
	})
}

func (tm *TransferManager) enqueue(t *activeTransfer) (TransferRecord, error) {
	tm.mu.Lock()
	if tm.closed {
		tm.mu.Unlock()
		return TransferRecord{}, errors.New("transfer manager is closed")
	}
	t.mu.Lock()
	t.generation++
	t.inQueue = true
	item := transferQueueItem{task: t, generation: t.generation}
	record := t.rec
	t.mu.Unlock()
	select {
	case tm.queue <- item:
		tm.tasks[record.ID] = t
		tm.mu.Unlock()
		tm.persistPending()
		return record, nil
	default:
		t.mu.Lock()
		t.inQueue = false
		t.mu.Unlock()
		tm.mu.Unlock()
		return TransferRecord{}, errors.New("transfer queue is full")
	}
}

func (tm *TransferManager) EnqueueDownload(driveID, remotePath, localDir string) (TransferRecord, error) {
	drv, err := tm.getDriver(driveID)
	if err != nil {
		return TransferRecord{}, err
	}
	stat, err := drv.Stat(context.Background(), remotePath)
	if err != nil {
		return TransferRecord{}, err
	}
	if localDir == "" {
		localDir = tm.store.GetSettings().DefaultDownloadDir
	}
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		return TransferRecord{}, fmt.Errorf("create download directory: %w", err)
	}
	fileName := filepath.Base(stat.Name)
	if fileName == "." || fileName == string(filepath.Separator) || fileName == "" {
		fileName = filepath.Base(remotePath)
	}
	localPath := filepath.Join(localDir, fileName)
	id, err := randomHexStrict(6)
	if err != nil {
		return TransferRecord{}, err
	}
	t := &activeTransfer{
		rec: TransferRecord{
			ID:         "dl-" + id,
			Direction:  "download",
			DriveID:    driveID,
			FileName:   stat.Name,
			RemotePath: stat.Path,
			LocalPath:  localPath,
			PartPath:   filepath.Join(localDir, ".clouddeck-"+id+".part"),
			TotalBytes: stat.Size,
			Status:     "queued",
			CreatedAt:  time.Now().UTC(),
		},
		resumeC: make(chan struct{}, 1),
	}
	return tm.enqueue(t)
}

func (tm *TransferManager) EnqueueUpload(driveID, remotePath, tempLocalPath string, totalBytes int64) (TransferRecord, error) {
	id, err := randomHexStrict(6)
	if err != nil {
		return TransferRecord{}, err
	}
	t := &activeTransfer{
		rec: TransferRecord{
			ID:         "ul-" + id,
			Direction:  "upload",
			DriveID:    driveID,
			FileName:   path.Base(remotePath),
			RemotePath: remotePath,
			LocalPath:  tempLocalPath,
			TotalBytes: totalBytes,
			Status:     "queued",
			CreatedAt:  time.Now().UTC(),
		},
		resumeC: make(chan struct{}, 1),
	}
	return tm.enqueue(t)
}

func (tm *TransferManager) EnqueueCrossTransfer(req CrossTransferRequest) (TransferRecord, error) {
	srcDrv, err := tm.getDriver(req.SrcDriveID)
	if err != nil {
		return TransferRecord{}, fmt.Errorf("source drive: %w", err)
	}
	if _, err := tm.getDriver(req.DstDriveID); err != nil {
		return TransferRecord{}, fmt.Errorf("destination drive: %w", err)
	}
	stat, err := srcDrv.Stat(context.Background(), req.SrcPath)
	if err != nil {
		return TransferRecord{}, fmt.Errorf("stat source: %w", err)
	}
	dir := "cross_copy"
	if req.Mode == "move" {
		dir = "cross_move"
	}
	rule := req.ConflictRule
	if rule != "skip" && rule != "overwrite" {
		rule = "rename"
	}
	id, err := randomHexStrict(6)
	if err != nil {
		return TransferRecord{}, err
	}
	t := &activeTransfer{
		rec: TransferRecord{
			ID:           "xf-" + id,
			Direction:    dir,
			DriveID:      req.SrcDriveID,
			DstDriveID:   req.DstDriveID,
			FileName:     stat.Name,
			RemotePath:   stat.Path,
			DstPath:      cleanVPath(req.DstPath),
			ConflictRule: rule,
			IsDir:        stat.IsDir,
			TotalBytes:   stat.Size,
			Status:       "queued",
			CreatedAt:    time.Now().UTC(),
		},
		resumeC: make(chan struct{}, 1),
	}
	return tm.enqueue(t)
}

func (tm *TransferManager) execute(t *activeTransfer, generation uint64) {
	ctx, cancel := context.WithCancel(tm.ctx)
	t.mu.Lock()
	if t.generation != generation || (t.rec.Status != "queued" && t.rec.Status != "paused") || t.running {
		t.mu.Unlock()
		cancel()
		return
	}
	t.running = true
	t.inQueue = false
	t.cancel = cancel
	if t.rec.Status != "paused" {
		t.rec.Status = "running"
	}
	t.rec.Error = ""
	recSnap := t.rec
	t.mu.Unlock()
	defer cancel()
	defer func() {
		t.mu.Lock()
		t.running = false
		t.cancel = nil
		t.mu.Unlock()
	}()

	var err error
	switch recSnap.Direction {
	case "download":
		var drv drivers.Driver
		drv, err = tm.getDriver(recSnap.DriveID)
		if err == nil {
			err = tm.runDownload(ctx, t, drv, recSnap.RemotePath, recSnap.LocalPath, recSnap.PartPath)
		}
	case "upload":
		var drv drivers.Driver
		drv, err = tm.getDriver(recSnap.DriveID)
		if err == nil {
			err = tm.runUpload(ctx, t, drv, recSnap.RemotePath, recSnap.LocalPath)
		}
	case "cross_copy", "cross_move":
		err = tm.runCrossTransfer(ctx, t, recSnap)
	default:
		err = fmt.Errorf("unknown transfer direction: %s", recSnap.Direction)
	}

	var doneHook func(TransferRecord)
	tm.mu.Lock()
	doneHook = tm.onTransferDone
	tm.mu.Unlock()

	t.mu.Lock()
	if errors.Is(err, context.Canceled) || t.rec.Status == "canceled" {
		t.rec.Status = "canceled"
		t.rec.SpeedBps = 0
		t.rec.ETASeconds = 0
		t.mu.Unlock()
		tm.persistPending()
		return
	}
	if err != nil {
		t.rec.Status = "failed"
		t.rec.Error = RedactSecrets(err.Error())
		t.rec.SpeedBps = 0
		t.rec.ETASeconds = 0
		rec := t.rec
		t.mu.Unlock()
		tm.persistPending()
		if doneHook != nil {
			go doneHook(rec)
		}
		return
	}
	t.rec.Status = "completed"
	if t.rec.TotalBytes > 0 {
		t.rec.DoneBytes = t.rec.TotalBytes
	}
	t.rec.SpeedBps = 0
	t.rec.ETASeconds = 0
	t.rec.CompletedAt = time.Now().UTC()
	record := t.rec
	t.mu.Unlock()

	tm.store.AddTransferHistory(record)
	tm.mu.Lock()
	delete(tm.tasks, record.ID)
	tm.mu.Unlock()
	tm.persistPending()
	if doneHook != nil {
		go doneHook(record)
	}
}

type progressReader struct {
	ctx     context.Context
	r       io.Reader
	task    *activeTransfer
	limiter *tokenBucket
	started time.Time
	base    int64
	done    int64
}

func (pr *progressReader) waitForRate(n int64) error {
	for {
		for pr.task.paused.Load() {
			select {
			case <-pr.ctx.Done():
				return pr.ctx.Err()
			case <-pr.task.resumeC:
			case <-time.After(100 * time.Millisecond):
			}
		}
		if err := pr.ctx.Err(); err != nil {
			return err
		}
		waitCtx, cancel := context.WithTimeout(pr.ctx, 100*time.Millisecond)
		err := pr.limiter.Wait(waitCtx, int(n))
		cancel()
		if err == nil {
			return nil
		}
		if errors.Is(err, context.DeadlineExceeded) && pr.ctx.Err() == nil {
			continue
		}
		return err
	}
}

func (pr *progressReader) Read(p []byte) (int, error) {
	for pr.task.paused.Load() {
		select {
		case <-pr.ctx.Done():
			return 0, pr.ctx.Err()
		case <-pr.task.resumeC:
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err := pr.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) > 32*1024 {
		p = p[:32*1024]
	}
	n, err := pr.r.Read(p)
	if n > 0 {
		if werr := pr.waitForRate(int64(n)); werr != nil {
			return n, werr
		}
		pr.done += int64(n)
		elapsed := time.Since(pr.started).Seconds()
		if elapsed < 0.05 {
			elapsed = 0.05
		}
		speed := int64(float64(pr.done) / elapsed)
		totalDone := pr.base + pr.done
		pr.task.mu.Lock()
		pr.task.rec.DoneBytes = totalDone
		pr.task.rec.SpeedBps = speed
		if speed > 0 && pr.task.rec.TotalBytes > totalDone {
			pr.task.rec.ETASeconds = (pr.task.rec.TotalBytes - totalDone) / speed
		} else {
			pr.task.rec.ETASeconds = 0
		}
		pr.task.mu.Unlock()
	}
	return n, err
}

func (tm *TransferManager) runDownload(ctx context.Context, t *activeTransfer, drv drivers.Driver, remotePath, localPath, partPath string) error {
	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		return err
	}
	var offset int64
	if partPath != "" {
		if info, err := os.Stat(partPath); err == nil && info.Size() > 0 {
			offset = info.Size()
		}
	}
	rc, total, _, err := drv.Open(ctx, remotePath, offset, 0)
	if err != nil && offset > 0 {
		// Fallback to full download if driver/server rejects range resume
		offset = 0
		rc, total, _, err = drv.Open(ctx, remotePath, 0, 0)
	}
	if err != nil {
		return err
	}
	defer rc.Close()
	if total > 0 {
		t.mu.Lock()
		t.rec.TotalBytes = total
		t.mu.Unlock()
	}

	var f *os.File
	tmp := partPath
	if tmp == "" {
		f, err = os.CreateTemp(filepath.Dir(localPath), ".clouddeck-download-*.part")
		if err != nil {
			return err
		}
		tmp = f.Name()
	} else if offset > 0 {
		f, err = os.OpenFile(tmp, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
	} else {
		f, err = os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
	}
	cleanupOnCancel := partPath == ""
	defer func() {
		if cleanupOnCancel {
			_ = os.Remove(tmp)
		}
	}()
	pr := &progressReader{ctx: ctx, r: rc, task: t, limiter: tm.limiter, started: time.Now(), base: offset}
	_, copyErr := io.Copy(f, pr)
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if _, err := os.Lstat(localPath); err == nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("download target already exists: %s", localPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(tmp, localPath); err != nil {
		return err
	}
	cleanupOnCancel = false
	return nil
}

func (tm *TransferManager) runUpload(ctx context.Context, t *activeTransfer, drv drivers.Driver, remotePath, localPath string) error {
	f, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.rec.TotalBytes = info.Size()
	t.mu.Unlock()
	tm.mu.Lock()
	beforeOverwrite := tm.onBeforeOverwrite
	tm.mu.Unlock()
	if beforeOverwrite != nil {
		beforeOverwrite(ctx, t.rec.DriveID, remotePath, "上传覆盖前自动备份版本")
	}
	pr := &progressReader{ctx: ctx, r: f, task: t, limiter: tm.limiter, started: time.Now()}
	return drv.Upload(ctx, remotePath, pr, info.Size())
}

// resolveConflictPath resolves destination path according to skip/rename/overwrite.
func resolveConflictPath(ctx context.Context, dstDrv drivers.Driver, dstPath, rule string) (finalPath string, skipped bool, existed bool, err error) {
	_, statErr := dstDrv.Stat(ctx, dstPath)
	if statErr != nil {
		if errors.Is(statErr, drivers.ErrNotFound) || os.IsNotExist(statErr) {
			return dstPath, false, false, nil
		}
		return "", false, false, statErr
	}
	switch rule {
	case "skip":
		return dstPath, true, true, nil
	case "overwrite":
		return dstPath, false, true, nil
	default: // rename
		dir := path.Dir(dstPath)
		base := path.Base(dstPath)
		ext := path.Ext(base)
		stem := strings.TrimSuffix(base, ext)
		for i := 1; i <= 999; i++ {
			cand := path.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
			if _, e := dstDrv.Stat(ctx, cand); e != nil {
				return cand, false, false, nil
			}
		}
		return "", false, true, fmt.Errorf("too many naming conflicts for %s", dstPath)
	}
}

func (tm *TransferManager) crossTransferSingleFile(
	ctx context.Context,
	t *activeTransfer,
	srcDrv, dstDrv drivers.Driver,
	srcDriveID, dstDriveID, srcPath, dstPath, mode, conflictRule string,
	baseDone int64,
) (int64, error) {
	finalDst, skipped, existed, err := resolveConflictPath(ctx, dstDrv, dstPath, conflictRule)
	if err != nil {
		return 0, err
	}
	if skipped {
		return 0, nil
	}
	if existed && conflictRule == "overwrite" {
		tm.mu.Lock()
		beforeOverwrite := tm.onBeforeOverwrite
		tm.mu.Unlock()
		if beforeOverwrite != nil {
			beforeOverwrite(ctx, dstDriveID, finalDst, "跨网盘覆盖前自动备份版本")
		}
	}

	parent := path.Dir(finalDst)
	if parent != "/" && parent != "." {
		_ = dstDrv.Mkdir(ctx, parent)
	}

	// Stage through temp file so destination receives exact Content-Length (needed by S3/WebDAV/Open115)
	stageDir := filepath.Join(tm.store.DataDir(), "tmp-xfer")
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(stageDir, "cross-*.tmp")
	if err != nil {
		return 0, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	rc, _, _, err := srcDrv.Open(ctx, srcPath, 0, 0)
	if err != nil {
		_ = tmp.Close()
		return 0, fmt.Errorf("open source %s: %w", srcPath, err)
	}
	prDown := &progressReader{ctx: ctx, r: rc, task: t, limiter: tm.limiter, started: time.Now(), base: baseDone}
	n, copyErr := io.Copy(tmp, prDown)
	_ = rc.Close()
	closeErr := tmp.Close()
	if copyErr != nil {
		return 0, fmt.Errorf("read source %s: %w", srcPath, copyErr)
	}
	if closeErr != nil {
		return 0, closeErr
	}

	uf, err := os.Open(tmpName)
	if err != nil {
		return 0, err
	}
	defer uf.Close()
	if err := dstDrv.Upload(ctx, finalDst, uf, n); err != nil {
		return 0, fmt.Errorf("upload to %s: %w", finalDst, err)
	}

	// DATA SAFETY: Verify destination exists and size matches BEFORE deleting source on move!
	dstStat, verr := dstDrv.Stat(ctx, finalDst)
	if verr != nil {
		return 0, fmt.Errorf("verify destination %s failed (source preserved): %w", finalDst, verr)
	}
	if dstStat.Size != n {
		return 0, fmt.Errorf("destination size mismatch (%d != %d), source preserved", dstStat.Size, n)
	}
	t.mu.Lock()
	t.rec.Verified = true
	t.mu.Unlock()

	if mode == "cross_move" {
		if err := srcDrv.Delete(ctx, srcPath, false); err != nil {
			return n, fmt.Errorf("copied & verified, but deleting source %s failed: %w", srcPath, err)
		}
	}
	return n, nil
}

func (tm *TransferManager) runCrossTransfer(ctx context.Context, t *activeTransfer, rec TransferRecord) error {
	srcDrv, err := tm.getDriver(rec.DriveID)
	if err != nil {
		return err
	}
	dstDrv, err := tm.getDriver(rec.DstDriveID)
	if err != nil {
		return err
	}
	if !rec.IsDir {
		_, err := tm.crossTransferSingleFile(ctx, t, srcDrv, dstDrv, rec.DriveID, rec.DstDriveID, rec.RemotePath, rec.DstPath, rec.Direction, rec.ConflictRule, 0)
		return err
	}

	// Recursive directory cross-transfer
	files, err := walkDriveBounded(ctx, srcDrv, rec.RemotePath, 32, 10000)
	if err != nil {
		return err
	}
	var totalBytes int64
	for _, f := range files {
		totalBytes += f.Size
	}
	t.mu.Lock()
	t.rec.TotalBytes = totalBytes
	t.mu.Unlock()

	if err := dstDrv.Mkdir(ctx, rec.DstPath); err != nil {
		return fmt.Errorf("create destination folder %s: %w", rec.DstPath, err)
	}
	var doneSoFar int64
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		rel := strings.TrimPrefix(f.Path, rec.RemotePath)
		rel = strings.TrimPrefix(rel, "/")
		targetPath := path.Join(rec.DstPath, rel)
		n, ferr := tm.crossTransferSingleFile(ctx, t, srcDrv, dstDrv, rec.DriveID, rec.DstDriveID, f.Path, targetPath, rec.Direction, rec.ConflictRule, doneSoFar)
		if ferr != nil {
			return ferr
		}
		doneSoFar += n
	}
	if rec.Direction == "cross_move" {
		// All files verified & moved; remove now-empty source folder
		_ = srcDrv.Delete(ctx, rec.RemotePath, false)
	}
	return nil
}

func (tm *TransferManager) Pause(id string) error {
	tm.mu.Lock()
	t, ok := tm.tasks[id]
	tm.mu.Unlock()
	if !ok {
		return os.ErrNotExist
	}
	t.mu.Lock()
	if t.rec.Status != "running" && t.rec.Status != "queued" {
		status := t.rec.Status
		t.mu.Unlock()
		return fmt.Errorf("task cannot be paused in status: %s", status)
	}
	t.paused.Store(true)
	t.rec.Status = "paused"
	t.rec.SpeedBps = 0
	t.mu.Unlock()
	tm.persistPending()
	return nil
}

func (tm *TransferManager) Resume(id string) error {
	tm.mu.Lock()
	t, ok := tm.tasks[id]
	tm.mu.Unlock()
	if !ok {
		return os.ErrNotExist
	}
	t.mu.Lock()
	if t.rec.Status != "paused" {
		status := t.rec.Status
		t.mu.Unlock()
		return fmt.Errorf("task cannot be resumed in status: %s", status)
	}
	t.paused.Store(false)
	if t.running {
		t.rec.Status = "running"
		t.mu.Unlock()
		select {
		case t.resumeC <- struct{}{}:
		default:
		}
		tm.persistPending()
		return nil
	}
	t.rec.Status = "queued"
	needEnqueue := !t.inQueue
	t.mu.Unlock()
	if needEnqueue {
		if _, err := tm.enqueue(t); err != nil {
			return err
		}
	} else {
		select {
		case t.resumeC <- struct{}{}:
		default:
		}
		tm.persistPending()
	}
	return nil
}

func (tm *TransferManager) Cancel(id string) error {
	tm.mu.Lock()
	t, ok := tm.tasks[id]
	tm.mu.Unlock()
	if !ok {
		return os.ErrNotExist
	}
	t.mu.Lock()
	t.rec.Status = "canceled"
	t.generation++
	cancel := t.cancel
	partPath := t.rec.PartPath
	t.mu.Unlock()
	t.paused.Store(false)
	if cancel != nil {
		cancel()
	}
	if partPath != "" {
		_ = os.Remove(partPath)
	}
	tm.persistPending()
	return nil
}

func (tm *TransferManager) Retry(id string) error {
	tm.mu.Lock()
	if tm.closed {
		tm.mu.Unlock()
		return errors.New("transfer manager is closed")
	}
	t, ok := tm.tasks[id]
	if !ok {
		tm.mu.Unlock()
		return os.ErrNotExist
	}
	t.mu.Lock()
	prevStatus := t.rec.Status
	if t.running {
		t.mu.Unlock()
		tm.mu.Unlock()
		return errors.New("task is still stopping; retry after cancellation completes")
	}
	if prevStatus != "failed" && prevStatus != "canceled" {
		t.mu.Unlock()
		tm.mu.Unlock()
		return fmt.Errorf("task cannot be retried in status: %s", prevStatus)
	}
	t.rec.Status = "queued"
	t.rec.RetryCount++
	t.rec.SpeedBps = 0
	t.rec.ETASeconds = 0
	t.rec.Error = ""
	t.paused.Store(false)
	t.generation++
	t.inQueue = true
	item := transferQueueItem{task: t, generation: t.generation}
	select {
	case tm.queue <- item:
		t.mu.Unlock()
		tm.mu.Unlock()
		tm.persistPending()
		return nil
	default:
		t.rec.Status = prevStatus
		t.inQueue = false
		t.generation++
		t.mu.Unlock()
		tm.mu.Unlock()
		return errors.New("transfer queue is full")
	}
}

func (tm *TransferManager) List() ([]TransferRecord, []TransferRecord) {
	tm.mu.Lock()
	active := make([]TransferRecord, 0, len(tm.tasks))
	for _, t := range tm.tasks {
		t.mu.Lock()
		active = append(active, t.rec)
		t.mu.Unlock()
	}
	tm.mu.Unlock()
	sort.Slice(active, func(i, j int) bool { return active[i].CreatedAt.After(active[j].CreatedAt) })
	history := tm.store.ListTransferHistory()
	return active, history
}
