//go:build windows

package executor

import (
	"fmt"

	"golang.org/x/sys/windows"
)

func checkDiskSpace(path string, fileSize int64, threshold float64) error {
	dir, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fmt.Errorf("invalid path: %w", err)
	}

	var freeBytesAvailable, totalBytes, totalFreeBytes uint64
	if err := windows.GetDiskFreeSpaceEx(dir, &freeBytesAvailable, &totalBytes, &totalFreeBytes); err != nil {
		return fmt.Errorf("GetDiskFreeSpaceEx: %w", err)
	}

	freeBytes := int64(freeBytesAvailable) //nolint:gosec // overflow unlikely for filesystem sizes
	maxSize := int64(float64(freeBytes) * threshold)
	if fileSize > maxSize {
		return fmt.Errorf("insufficient_disk_space: file %d bytes exceeds threshold (%.0f%% of %d free)",
			fileSize, threshold*100, freeBytes)
	}
	return nil
}
