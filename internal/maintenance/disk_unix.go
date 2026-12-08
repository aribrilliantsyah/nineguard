//go:build !windows

package maintenance

import "syscall"

// diskSpace returns free and total bytes of the filesystem holding path.
func diskSpace(path string) (free, total int64, ok bool) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, 0, false
	}
	return int64(s.Bavail) * int64(s.Bsize), int64(s.Blocks) * int64(s.Bsize), true
}
