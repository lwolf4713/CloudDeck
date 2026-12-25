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
	"sync"
	"sync/atomic"
	"time"

	"clouddeck/drivers"
)

type TransferRecord struct {
	ID          string    `json:"id"`
	Direction   string    `json:"direction"` // "upload" or "download"
	DriveID     string    `json:"driveId"`
	FileName    string    `json:"fileName"`
	RemotePath  string    `json:"remotePath"`
	LocalPath   string    `json:"localPath"`
	TotalBytes  int64     `json:"totalBytes"`
	DoneBytes   int64     `json:"doneBytes"`
	SpeedBps    int64     `json:"speedBps"`
	ETASeconds  int64     `json:"etaSeconds"`
	Status      string    `json:"status"` // queued, running, paused, completed, failed, canceled
	Error       string    `json:"error,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	CompletedAt time.Time `json:"completedAt,omitempty"`
}

type activeTransfer struct {
	rec     TransferRecord
	cancel  context.CancelFunc
	paused  atomic.Bool
	resumeC chan struct{}
	mu      sync.Mutex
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

func (d *dynamicSem) Acquire() {
	d.mu.Lock()
	for d.inUse >= d.limit {
		d.cond.Wait()
	}
	d.inUse++
	d.mu.Unlock()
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
		if maxBurst < 32*1024 {
			maxBurst = 32 * 1024
		}
		if tb.tokens > maxBurst {
			tb.tokens = maxBurst
		}
		if tb.tokens >= float64(n) {
			tb.tokens -= float64(n)
			tb.mu.Unlock()
			return nil
		}
		deficit := float64(n) - tb.tokens
		waitDur := time.Duration(deficit/float64(rate)*float64(time.Second)) + 5*time.Millisecond
		tb.mu.Unlock()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(waitDur):
		}
	}
}

type TransferManager struct {
	store     *Store
	getDriver func(driveID string) (drivers.Driver, error)
	mu        sync.Mutex
	tasks     map[string]*activeTransfer
	queue     chan *activeTransfer
	limiter   *tokenBucket
	sem       *dynamicSem
}

func NewTransferManager(store *Store, getDriver func(string) (drivers.Driver, error)) *TransferManager {
	st := store.GetSettings()
	mc := st.MaxConcurrent
	if mc < 1 {
		mc = 3
	}
	tm := &TransferManager{
		store:     store,
		getDriver: getDriver,
		tasks:     map[string]*activeTransfer{},
		queue:     make(chan *activeTransfer, 256),
		limiter:   newTokenBucket(st.SpeedLimitKBps),
		sem:       newDynamicSem(mc),
	}
	go tm.dispatchLoop()
	return tm
}

func (tm *TransferManager) UpdateLimits(maxConc, speedLimitKBps int) {
	if maxConc < 1 {
		maxConc = 1
	}
	if maxConc > 5 {
		maxConc = 5
	}
	tm.sem.SetLimit(maxConc)
	tm.limiter.SetKBps(speedLimitKBps)
}

func (tm *TransferManager) dispatchLoop() {
	for task := range tm.queue {
		tm.sem.Acquire()
		go func(t *activeTransfer) {
			defer tm.sem.Release()
			tm.execute(t)
		}(task)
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
	_ = os.MkdirAll(localDir, 0o755)
	localPath := filepath.Join(localDir, filepath.Base(stat.Name))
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
			TotalBytes: stat.Size,
			Status:     "queued",
			CreatedAt:  time.Now().UTC(),
		},
		resumeC: make(chan struct{}, 1),
	}
	tm.mu.Lock()
	tm.tasks[t.rec.ID] = t
	tm.mu.Unlock()
	select {
	case tm.queue <- t:
		return t.rec, nil
	default:
		tm.mu.Lock()
		delete(tm.tasks, t.rec.ID)
		tm.mu.Unlock()
		return TransferRecord{}, errors.New("transfer queue is full")
	}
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
	tm.mu.Lock()
	tm.tasks[t.rec.ID] = t
	tm.mu.Unlock()
	select {
	case tm.queue <- t:
		return t.rec, nil
	default:
		tm.mu.Lock()
		delete(tm.tasks, t.rec.ID)
		tm.mu.Unlock()
		return TransferRecord{}, errors.New("transfer queue is full")
	}
}

func (tm *TransferManager) execute(t *activeTransfer) {
	ctx, cancel := context.WithCancel(context.Background())
	t.mu.Lock()
	if t.rec.Status == "canceled" {
		t.mu.Unlock()
		cancel()
		return
	}
	t.cancel = cancel
	t.rec.Status = "running"
	t.rec.Error = ""
	dir := t.rec.Direction
	driveID := t.rec.DriveID
	remotePath := t.rec.RemotePath
	localPath := t.rec.LocalPath
	t.mu.Unlock()
	defer cancel()

	drv, err := tm.getDriver(driveID)
	if err == nil {
		if dir == "download" {
			err = tm.runDownload(ctx, t, drv, remotePath, localPath)
		} else {
			err = tm.runUpload(ctx, t, drv, remotePath, localPath)
		}
	}

	t.mu.Lock()
	if errors.Is(err, context.Canceled) || t.rec.Status == "canceled" {
		t.rec.Status = "canceled"
		t.rec.SpeedBps = 0
		t.rec.ETASeconds = 0
	} else if err != nil {
		t.rec.Status = "failed"
		t.rec.Error = err.Error()
		t.rec.SpeedBps = 0
		t.rec.ETASeconds = 0
	} else {
		t.rec.Status = "completed"
		t.rec.DoneBytes = t.rec.TotalBytes
		t.rec.SpeedBps = 0
		t.rec.ETASeconds = 0
		t.rec.CompletedAt = time.Now().UTC()
		tm.store.AddTransferHistory(t.rec)
	}
	t.mu.Unlock()
}

type progressReader struct {
	ctx     context.Context
	r       io.Reader
	task    *activeTransfer
	limiter *tokenBucket
	started time.Time
	done    int64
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
		if werr := pr.limiter.Wait(pr.ctx, n); werr != nil {
			return n, werr
		}
		pr.done += int64(n)
		elapsed := time.Since(pr.started).Seconds()
		if elapsed < 0.05 {
			elapsed = 0.05
		}
		speed := int64(float64(pr.done) / elapsed)
		pr.task.mu.Lock()
		pr.task.rec.DoneBytes = pr.done
		pr.task.rec.SpeedBps = speed
		if speed > 0 && pr.task.rec.TotalBytes > pr.done {
			pr.task.rec.ETASeconds = (pr.task.rec.TotalBytes - pr.done) / speed
		} else {
			pr.task.rec.ETASeconds = 0
		}
		pr.task.mu.Unlock()
	}
	return n, err
}

func (tm *TransferManager) runDownload(ctx context.Context, t *activeTransfer, drv drivers.Driver, remotePath, localPath string) error {
	rc, total, _, err := drv.Open(ctx, remotePath, 0, 0)
	if err != nil {
		return err
	}
	defer rc.Close()
	if total > 0 {
		t.mu.Lock()
		t.rec.TotalBytes = total
		t.mu.Unlock()
	}
	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		return err
	}
	tmp := localPath + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	pr := &progressReader{ctx: ctx, r: rc, task: t, limiter: tm.limiter, started: time.Now()}
	_, copyErr := io.Copy(f, pr)
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(tmp, localPath); err != nil {
		return err
	}
	cleanup = false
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
	pr := &progressReader{ctx: ctx, r: f, task: t, limiter: tm.limiter, started: time.Now()}
	return drv.Upload(ctx, remotePath, pr, info.Size())
}

func (tm *TransferManager) Pause(id string) error {
	tm.mu.Lock()
	t, ok := tm.tasks[id]
	tm.mu.Unlock()
	if !ok {
		return os.ErrNotExist
	}
	t.paused.Store(true)
	t.mu.Lock()
	if t.rec.Status == "running" {
		t.rec.Status = "paused"
		t.rec.SpeedBps = 0
	}
	t.mu.Unlock()
	return nil
}

func (tm *TransferManager) Resume(id string) error {
	tm.mu.Lock()
	t, ok := tm.tasks[id]
	tm.mu.Unlock()
	if !ok {
		return os.ErrNotExist
	}
	t.paused.Store(false)
	t.mu.Lock()
	if t.rec.Status == "paused" {
		t.rec.Status = "running"
	}
	t.mu.Unlock()
	select {
	case t.resumeC <- struct{}{}:
	default:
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
	cancel := t.cancel
	t.mu.Unlock()
	t.paused.Store(false)
	if cancel != nil {
		cancel()
	}
	return nil
}

func (tm *TransferManager) Retry(id string) error {
	tm.mu.Lock()
	t, ok := tm.tasks[id]
	tm.mu.Unlock()
	if !ok {
		return os.ErrNotExist
	}
	t.mu.Lock()
	prevStatus := t.rec.Status
	switch prevStatus {
	case "failed", "canceled", "completed":
		t.rec.Status = "queued"
		t.rec.DoneBytes = 0
		t.rec.Error = ""
	default:
		t.mu.Unlock()
		return fmt.Errorf("task cannot be retried in status: %s", prevStatus)
	}
	t.mu.Unlock()
	t.paused.Store(false)
	select {
	case tm.queue <- t:
		return nil
	default:
		t.mu.Lock()
		t.rec.Status = prevStatus
		t.mu.Unlock()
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
