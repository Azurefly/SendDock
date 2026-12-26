//go:build darwin || linux

package proto

import "golang.org/x/sys/unix"

// Available returns space available to this process, excluding reserved blocks.
func Available(path string) int64 {
	var s unix.Statfs_t
	if unix.Statfs(path, &s) != nil {
		return -1
	}
	return int64(s.Bavail) * int64(s.Bsize)
}
