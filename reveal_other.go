//go:build !windows

package main

// Non-Windows builds use browser-based local management. Do not launch the
// hosting machine's graphical session from a remote/headless request.
func desktopRevealFunc() func(string) error { return nil }
