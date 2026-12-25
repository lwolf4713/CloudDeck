//go:build !linux && !windows

package main

func readCPUSample() (cpuSample, bool)          { return cpuSample{}, false }
func readMemInfo() (uint64, uint64, bool)       { return 0, 0, false }
func readDiskUsage(string) (uint64, uint64, bool) { return 0, 0, false }
func readNetSample() (netSample, bool)          { return netSample{}, false }
