//go:build !windows

package main

func autostartEnabled() (bool, error) { return false, nil }
func setAutostart(enabled bool) error { return nil }
