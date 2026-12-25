//go:build windows

package main

import (
	"syscall"
	"time"
	"unsafe"
)

var (
	sysmonKernel32          = syscall.NewLazyDLL("kernel32.dll")
	procGetSystemTimes      = sysmonKernel32.NewProc("GetSystemTimes")
	procGlobalMemoryStatus  = sysmonKernel32.NewProc("GlobalMemoryStatusEx")
	procGetDiskFreeSpaceExW = sysmonKernel32.NewProc("GetDiskFreeSpaceExW")
)

type winFileTime struct {
	LowDateTime  uint32
	HighDateTime uint32
}

func (ft winFileTime) uint64() uint64 {
	return uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime)
}

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

func readCPUSample() (cpuSample, bool) {
	var idle, kernel, user winFileTime
	r, _, _ := procGetSystemTimes.Call(
		uintptr(unsafe.Pointer(&idle)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user)),
	)
	if r == 0 {
		return cpuSample{}, false
	}
	// On Windows, kernel time includes idle time
	total := kernel.uint64() + user.uint64()
	return cpuSample{idle: idle.uint64(), total: total, at: time.Now()}, true
}

func readMemInfo() (used, total uint64, ok bool) {
	var ms memoryStatusEx
	ms.Length = uint32(unsafe.Sizeof(ms))
	r, _, _ := procGlobalMemoryStatus.Call(uintptr(unsafe.Pointer(&ms)))
	if r == 0 || ms.TotalPhys == 0 {
		return 0, 0, false
	}
	avail := ms.AvailPhys
	if avail > ms.TotalPhys {
		avail = ms.TotalPhys
	}
	return ms.TotalPhys - avail, ms.TotalPhys, true
}

func readDiskUsage(path string) (used, total uint64, ok bool) {
	if path == "" {
		path = "C:\\"
	}
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, false
	}
	var freeAvail, totalBytes, totalFree uint64
	r, _, _ := procGetDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&freeAvail)),
		uintptr(unsafe.Pointer(&totalBytes)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if r == 0 || totalBytes == 0 {
		return 0, 0, false
	}
	if freeAvail > totalBytes {
		freeAvail = totalBytes
	}
	return totalBytes - freeAvail, totalBytes, true
}

func readNetSample() (netSample, bool) {
	// Windows builds report CloudDeck active transfer throughput via TransferRxBps/TransferTxBps.
	return netSample{}, false
}
