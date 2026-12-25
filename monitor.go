package main

import (
	"net/http"
	"runtime"
	"time"
)

type SystemMonitor struct {
	NetworkRxBps *float64 `json:"networkRxBps"`
	NetworkTxBps *float64 `json:"networkTxBps"`
	CPUPercent   *float64 `json:"cpuPercent"`
	MemoryTotal  uint64   `json:"memoryTotal"`
	MemoryUsed   uint64   `json:"memoryUsed"`
	AppMemory    uint64   `json:"appMemory"`
	CPUCores     int      `json:"cpuCores"`
}

func (s *Server) handleSystemMonitor(w http.ResponseWriter, r *http.Request) {
	total, idle, ok := cpuCounters()
	rx, tx, netOK := networkCounters()
	started := time.Now()
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-r.Context().Done():
		return
	}
	total2, idle2, ok2 := cpuCounters()
	rx2, tx2, netOK2 := networkCounters()
	var netRX, netTX *float64
	elapsed := time.Since(started).Seconds()
	if netOK && netOK2 && rx2 >= rx && tx2 >= tx && elapsed > 0 {
		a, b := float64(rx2-rx)/elapsed, float64(tx2-tx)/elapsed
		netRX = &a
		netTX = &b
	}
	var pct *float64
	if ok && ok2 && total2 > total && idle2 >= idle && idle2-idle <= total2-total {
		value := 100 * float64((total2-total)-(idle2-idle)) / float64(total2-total)
		pct = &value
	}
	memTotal, memUsed := physicalMemory()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	writeJSON(w, 200, SystemMonitor{NetworkRxBps: netRX, NetworkTxBps: netTX, CPUPercent: pct, MemoryTotal: memTotal, MemoryUsed: memUsed, AppMemory: m.Sys, CPUCores: runtime.NumCPU()})
}
