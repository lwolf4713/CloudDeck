//go:build windows

package drivers

import (
	"golang.org/x/sys/windows"
)

func diskQuota(root string) (QuotaInfo, error) {
	ptr, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return QuotaInfo{}, err
	}
	var freeBytesAvailable, totalBytes, totalFreeBytes uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &freeBytesAvailable, &totalBytes, &totalFreeBytes); err != nil {
		return QuotaInfo{}, err
	}
	total := int64(totalBytes)
	free := int64(freeBytesAvailable)
	used := total - free
	if used < 0 {
		used = 0
	}
	return QuotaInfo{Total: total, Used: used, Free: free}, nil
}
