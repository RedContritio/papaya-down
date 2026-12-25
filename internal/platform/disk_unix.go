//go:build !windows

package platform

import (
	"math"
	"syscall"
)

func FreeBytes(path string) int64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return -1
	}
	blocks, size := uint64(st.Bavail), int64(st.Bsize)
	if size <= 0 || blocks > uint64(math.MaxInt64/size) {
		return -1
	}
	return int64(blocks) * size
}
