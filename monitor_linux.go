//go:build linux

package main

import (
	"os"
	"strconv"
	"strings"
)

func cpuCounters() (total, idle uint64, ok bool) {
	b, e := os.ReadFile("/proc/stat")
	if e != nil {
		return
	}
	f := strings.Fields(strings.SplitN(string(b), "\n", 2)[0])
	if len(f) < 9 || f[0] != "cpu" {
		return
	}
	for i := 1; i <= 8; i++ {
		n, e := strconv.ParseUint(f[i], 10, 64)
		if e != nil {
			return 0, 0, false
		}
		total += n
		if i == 4 || i == 5 {
			idle += n
		}
	}
	return total, idle, true
}
func physicalMemory() (total, used uint64) {
	b, e := os.ReadFile("/proc/meminfo")
	if e != nil {
		return
	}
	var available uint64
	found := false
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		n, e := strconv.ParseUint(f[1], 10, 64)
		if e != nil {
			continue
		}
		switch f[0] {
		case "MemTotal:":
			total = n * 1024
		case "MemAvailable:":
			available = n * 1024
			found = true
		}
	}
	if !found || available > total {
		return 0, 0
	}
	return total, total - available
}

// /proc/net/dev counts non-loopback network interfaces (including VPNs).
func networkCounters() (rx, tx uint64, ok bool) {
	b, e := os.ReadFile("/proc/net/dev")
	if e != nil {
		return
	}
	for _, line := range strings.Split(string(b), "\n") {
		name, rest, found := strings.Cut(line, ":")
		if !found || strings.TrimSpace(name) == "lo" {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 16 {
			continue
		}
		a, e1 := strconv.ParseUint(f[0], 10, 64)
		z, e2 := strconv.ParseUint(f[8], 10, 64)
		if e1 == nil && e2 == nil {
			rx += a
			tx += z
			ok = true
		}
	}
	return
}
