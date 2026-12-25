package main

import (
	"runtime"
	"sync"
	"time"
)

type SystemMetrics struct {
	CPUPercent     float64   `json:"cpuPercent"`
	MemUsedBytes   uint64    `json:"memUsedBytes"`
	MemTotalBytes  uint64    `json:"memTotalBytes"`
	MemPercent     float64   `json:"memPercent"`
	DiskPath       string    `json:"diskPath"`
	DiskUsedBytes  uint64    `json:"diskUsedBytes"`
	DiskTotalBytes uint64    `json:"diskTotalBytes"`
	DiskPercent    float64   `json:"diskPercent"`
	NetRxBps       int64     `json:"netRxBps"`
	NetTxBps       int64     `json:"netTxBps"`
	TransferRxBps  int64     `json:"transferRxBps"`
	TransferTxBps  int64     `json:"transferTxBps"`
	GoAllocBytes   uint64    `json:"goAllocBytes"`
	Goroutines     int       `json:"goroutines"`
	UptimeSec      int64     `json:"uptimeSec"`
	OS             string    `json:"os"`
	Arch           string    `json:"arch"`
	Timestamp      time.Time `json:"timestamp"`
}

type SystemMonitor struct {
	mu        sync.Mutex
	startedAt time.Time
	dataDir   string
	lastCPU   cpuSample
	lastNet   netSample
	hasCPU    bool
	hasNet    bool
}

type cpuSample struct {
	idle  uint64
	total uint64
	at    time.Time
}

type netSample struct {
	rx uint64
	tx uint64
	at time.Time
}

func NewSystemMonitor(dataDir string) *SystemMonitor {
	sm := &SystemMonitor{
		startedAt: time.Now(),
		dataDir:   dataDir,
	}
	// Prime baseline samples for accurate delta on first API call
	if s, ok := readCPUSample(); ok {
		sm.lastCPU = s
		sm.hasCPU = true
	}
	if n, ok := readNetSample(); ok {
		sm.lastNet = n
		sm.hasNet = true
	}
	return sm
}

func (sm *SystemMonitor) Collect(transferRxBps, transferTxBps int64) SystemMetrics {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	now := time.Now().UTC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	out := SystemMetrics{
		DiskPath:      sm.dataDir,
		TransferRxBps: transferRxBps,
		TransferTxBps: transferTxBps,
		GoAllocBytes:  ms.Alloc,
		Goroutines:    runtime.NumGoroutine(),
		UptimeSec:     int64(time.Since(sm.startedAt).Seconds()),
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		Timestamp:     now,
	}

	if cur, ok := readCPUSample(); ok {
		if sm.hasCPU && cur.total > sm.lastCPU.total {
			dTotal := cur.total - sm.lastCPU.total
			dIdle := uint64(0)
			if cur.idle >= sm.lastCPU.idle {
				dIdle = cur.idle - sm.lastCPU.idle
			}
			if dTotal > 0 {
				pct := float64(dTotal-dIdle) / float64(dTotal) * 100.0
				if pct < 0 {
					pct = 0
				}
				if pct > 100 {
					pct = 100
				}
				out.CPUPercent = float64(int(pct*10+0.5)) / 10.0
			}
		}
		sm.lastCPU = cur
		sm.hasCPU = true
	}

	if used, total, ok := readMemInfo(); ok && total > 0 {
		out.MemUsedBytes = used
		out.MemTotalBytes = total
		pct := float64(used) / float64(total) * 100.0
		out.MemPercent = float64(int(pct*10+0.5)) / 10.0
	}

	if used, total, ok := readDiskUsage(sm.dataDir); ok && total > 0 {
		out.DiskUsedBytes = used
		out.DiskTotalBytes = total
		pct := float64(used) / float64(total) * 100.0
		out.DiskPercent = float64(int(pct*10+0.5)) / 10.0
	}

	if cur, ok := readNetSample(); ok {
		if sm.hasNet && cur.at.After(sm.lastNet.at) {
			dt := cur.at.Sub(sm.lastNet.at).Seconds()
			if dt >= 0.1 {
				if cur.rx >= sm.lastNet.rx {
					out.NetRxBps = int64(float64(cur.rx-sm.lastNet.rx) / dt)
				}
				if cur.tx >= sm.lastNet.tx {
					out.NetTxBps = int64(float64(cur.tx-sm.lastNet.tx) / dt)
				}
			}
		}
		sm.lastNet = cur
		sm.hasNet = true
	}
	if out.NetRxBps < transferRxBps {
		out.NetRxBps = transferRxBps
	}
	if out.NetTxBps < transferTxBps {
		out.NetTxBps = transferTxBps
	}
	return out
}
