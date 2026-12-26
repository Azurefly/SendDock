package proto

import "golang.org/x/sys/windows"

func Available(path string) int64 {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return -1
	}
	var available, total, free uint64
	if windows.GetDiskFreeSpaceEx(ptr, &available, &total, &free) != nil {
		return -1
	}
	return int64(available)
}
