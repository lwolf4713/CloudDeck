//go:build !windows && !linux

package main

func cpuCounters() (uint64, uint64, bool) { return 0, 0, false }
func physicalMemory() (uint64, uint64)    { return 0, 0 }

func networkCounters() (uint64, uint64, bool) { return 0, 0, false }
