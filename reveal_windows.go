//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Launch the Windows directory shell verb with a literal directory and no arguments.
func nativeRevealFolder(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("目录必须是绝对路径")
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("路径不是文件夹")
	}
	verb, _ := windows.UTF16PtrFromString("open")
	target, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	res, _, _ := procShellExecW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, 1)
	if res <= 32 {
		return fmt.Errorf("Windows ShellExecute 错误 %d", res)
	}
	return nil
}
func desktopRevealFunc() func(string) error { return nativeRevealFolder }
