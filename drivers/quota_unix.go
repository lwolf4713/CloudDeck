//go:build !windows

package drivers

import "syscall"

func diskQuota(root string) (QuotaInfo, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(root, &st); err != nil {
		return QuotaInfo{}, err
	}
	total := int64(st.Blocks) * int64(st.Bsize)
	free := int64(st.Bavail) * int64(st.Bsize)
	used := total - free
	if used < 0 {
		used = 0
	}
	return QuotaInfo{Total: total, Used: used, Free: free}, nil
}
