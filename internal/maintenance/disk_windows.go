//go:build windows

package maintenance

// diskSpace is not probed on Windows; compaction is attempted and reports its own error.
func diskSpace(string) (free, total int64, ok bool) { return 0, 0, false }
