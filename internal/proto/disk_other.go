//go:build !darwin && !linux && !windows

package proto

func Available(path string) int64 { return -1 }
