//go:build windows

package main

// Minimal Win32 helpers: folder picker, drives, free space, battery,
// open in Explorer, single instance. No cgo.

import (
	"syscall"
	"unsafe"
)

var (
	shell32           = syscall.NewLazyDLL("shell32.dll")
	kernel32          = syscall.NewLazyDLL("kernel32.dll")
	procBrowseFolder  = shell32.NewProc("SHBrowseForFolderW")
	procGetPathFromID = shell32.NewProc("SHGetPathFromIDListW")
	procShellExecute  = shell32.NewProc("ShellExecuteW")
	procCoTaskMemFree = syscall.NewLazyDLL("ole32.dll").NewProc("CoTaskMemFree")
	procGetDrives     = kernel32.NewProc("GetLogicalDrives")
	procGetFreeSpace  = kernel32.NewProc("GetDiskFreeSpaceExW")
	procPowerStatus   = kernel32.NewProc("GetSystemPowerStatus")
	procCreateMutex   = kernel32.NewProc("CreateMutexW")
)

type driveInfo struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func checkSingleInstance() bool {
	name, _ := syscall.UTF16PtrFromString("FerryStackSingleInstance")
	_, _, err := procCreateMutex.Call(0, 0, uintptr(unsafe.Pointer(name)))
	if err != nil {
		if errno, ok := err.(syscall.Errno); ok && errno == 183 { // ERROR_ALREADY_EXISTS
			return true
		}
	}
	return false
}

func drivesList() []driveInfo {
	mask, _, _ := procGetDrives.Call()
	var drives []driveInfo
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) != 0 {
			letter := string(rune('A' + i))
			drives = append(drives, driveInfo{Name: letter + " 槽", Path: letter + `:\`})
		}
	}
	return drives
}

func freeSpaceMB(path string) int64 {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return -1
	}
	var freeAvail, total, totalFree uint64
	r, _, _ := procGetFreeSpace.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&freeAvail)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if r == 0 {
		return -1
	}
	return int64(freeAvail / 1024 / 1024)
}

type systemPowerStatus struct {
	ACLineStatus        byte
	BatteryFlag         byte
	BatteryLifePercent  byte
	SystemStatusFlag    byte
	BatteryLifeTime     uint32
	BatteryFullLifeTime uint32
}

func batteryStatus() (percent int, charging bool, known bool) {
	var s systemPowerStatus
	r, _, _ := procPowerStatus.Call(uintptr(unsafe.Pointer(&s)))
	if r == 0 || s.BatteryLifePercent == 255 {
		return -1, false, false
	}
	return int(s.BatteryLifePercent), s.ACLineStatus == 1, true
}

type browseInfo struct {
	HwndOwner      uintptr
	PidlRoot       uintptr
	PszDisplayName uintptr
	LpszTitle      uintptr
	UlFlags        uint32
	Lpfn           uintptr
	LParam         uintptr
	IImage         int32
}

const (
	bifReturnOnlyFSDirs = 0x00000001
	bifNewDialogStyle   = 0x00000040
)

func pickFolder(title string) string {
	if title == "" {
		title = "選擇資料夾"
	}
	titlePtr, _ := syscall.UTF16PtrFromString(title)
	display := make([]uint16, 260)
	bi := browseInfo{
		PszDisplayName: uintptr(unsafe.Pointer(&display[0])),
		LpszTitle:      uintptr(unsafe.Pointer(titlePtr)),
		UlFlags:        bifReturnOnlyFSDirs | bifNewDialogStyle,
	}
	pidl, _, _ := procBrowseFolder.Call(uintptr(unsafe.Pointer(&bi)))
	if pidl == 0 {
		return ""
	}
	defer procCoTaskMemFree.Call(pidl)
	buf := make([]uint16, 1024)
	r, _, _ := procGetPathFromID.Call(pidl, uintptr(unsafe.Pointer(&buf[0])))
	if r == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

func openPath(path string) error {
	verb, _ := syscall.UTF16PtrFromString("open")
	file, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	r, _, _ := procShellExecute.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(file)), 0, 0, 1)
	if r <= 32 {
		return syscall.Errno(r)
	}
	return nil
}
