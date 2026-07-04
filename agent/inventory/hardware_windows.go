//go:build windows

package inventory

import (
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/eavalenzuela/Moebius/shared/models"
)

var (
	kernel32                 = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalMemoryStatusEx = kernel32.NewProc("GlobalMemoryStatusEx")
)

func collectHardware() (*models.HardwareInventory, error) {
	hw := &models.HardwareInventory{}

	if cpu, err := readWindowsCPUInfo(); err == nil {
		hw.CPU = cpu
	}
	if ram, err := readWindowsMemory(); err == nil {
		hw.RAMMB = ram
	}
	if disks, err := readWindowsDisks(); err == nil {
		hw.Disks = disks
	}
	if nics, err := readNetworkInterfaces(); err == nil {
		hw.NetworkInterfaces = nics
	}

	return hw, nil
}

// readWindowsCPUInfo reads the processor description from the registry.
func readWindowsCPUInfo() (*models.CPUInfo, error) {
	info := &models.CPUInfo{Threads: runtime.NumCPU()}
	// Physical core count is not cheaply available without WMI; report
	// logical processors for both, mirroring the Linux fallback when core
	// ids are absent.
	info.Cores = info.Threads

	k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`HARDWARE\DESCRIPTION\System\CentralProcessor\0`, registry.READ)
	if err != nil {
		return info, nil // still useful without the model string
	}
	defer func() { _ = k.Close() }()

	if model, _, err := k.GetStringValue("ProcessorNameString"); err == nil {
		info.Model = model
	}
	return info, nil
}

// memoryStatusEx mirrors the Win32 MEMORYSTATUSEX struct.
type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

// readWindowsMemory returns total physical memory in MB via GlobalMemoryStatusEx.
func readWindowsMemory() (int64, error) {
	var ms memoryStatusEx
	ms.Length = uint32(unsafe.Sizeof(ms))
	ret, _, err := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms))) //nolint:gosec // required Win32 call
	if ret == 0 {
		return 0, fmt.Errorf("GlobalMemoryStatusEx: %w", err)
	}
	return int64(ms.TotalPhys / (1024 * 1024)), nil //nolint:gosec // physical RAM fits in int64
}

// readWindowsDisks enumerates fixed logical drives and their total sizes.
func readWindowsDisks() ([]models.DiskInfo, error) {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil, fmt.Errorf("GetLogicalDrives: %w", err)
	}

	var disks []models.DiskInfo
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		root := string(rune('A'+i)) + `:\`
		rootPtr, err := windows.UTF16PtrFromString(root)
		if err != nil {
			continue
		}
		if windows.GetDriveType(rootPtr) != windows.DRIVE_FIXED {
			continue
		}

		var freeBytesAvailable, totalBytes, totalFreeBytes uint64
		if err := windows.GetDiskFreeSpaceEx(rootPtr, &freeBytesAvailable, &totalBytes, &totalFreeBytes); err != nil {
			continue
		}

		disks = append(disks, models.DiskInfo{
			Device:     root,
			SizeBytes:  int64(totalBytes), //nolint:gosec // overflow unlikely for filesystem sizes
			MountPoint: root,
		})
	}

	return disks, nil
}
