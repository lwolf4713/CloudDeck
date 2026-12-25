//go:build !linux && !windows

package main

import "errors"

func publishFolder(src, dst string) error {
	return errors.New("Safe folder publication unavailable on this platform")
}
