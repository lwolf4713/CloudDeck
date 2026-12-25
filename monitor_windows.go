//go:build windows

package main

import (
	"golang.org/x/sys/windows"
	"syscall"
	"unsafe"
)

var monitorKernel = syscall.NewLazyDLL("kernel32.dll")
var getSystemTimes = monitorKernel.NewProc("GetSystemTimes")
var globalMemoryStatusEx = monitorKernel.NewProc("GlobalMemoryStatusEx")

type monitorFileTime struct{ Low, High uint32 }

func (f monitorFileTime) n() uint64 { return uint64(f.High)<<32 | uint64(f.Low) }
func cpuCounters() (uint64, uint64, bool) {
	var idle, kernel, user monitorFileTime
	r, _, _ := getSystemTimes.Call(uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user)))
	return kernel.n() + user.n(), idle.n(), r != 0
}

type memoryStatusEx struct {
	Length, MemoryLoad                                                                                   uint32
	TotalPhys, AvailPhys, TotalPageFile, AvailPageFile, TotalVirtual, AvailVirtual, AvailExtendedVirtual uint64
}

func physicalMemory() (uint64, uint64) {
	var m memoryStatusEx
	m.Length = uint32(unsafe.Sizeof(m))
	r, _, _ := globalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m)))
	if r == 0 || m.AvailPhys > m.TotalPhys {
		return 0, 0
	}
	return m.TotalPhys, m.TotalPhys - m.AvailPhys
}

func networkCounters() (rx, tx uint64, ok bool) {
	var table *windows.MibIfTable2
	if err := windows.GetIfTable2Ex(windows.MibIfTableNormal, &table); err != nil || table == nil {
		return
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))
	if table.NumEntries > 10000 {
		return
	}
	for _, row := range unsafe.Slice(&table.Table[0], int(table.NumEntries)) {
		if row.Type == windows.IF_TYPE_SOFTWARE_LOOPBACK {
			continue
		}
		rx += row.InOctets
		tx += row.OutOctets
		ok = true
	}
	return
}
