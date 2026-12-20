//go:build windows

package diskspace

import "golang.org/x/sys/windows"

func capacity(directory string) (int64, int64) {
	path, err := windows.UTF16PtrFromString(directory)
	if err != nil {
		return 0, 0
	}
	var free, total uint64
	if err := windows.GetDiskFreeSpaceEx(path, &free, &total, nil); err != nil {
		return 0, 0
	}
	return int64(free), int64(total)
}
