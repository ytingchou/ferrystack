//go:build windows

package main

// Minimal Win32 helpers: folder picker, drives, free space, battery,
// open in Explorer, single instance. No cgo.

import (
	"sync"
	"syscall"
	"unsafe"
)

var (
	shell32           = syscall.NewLazyDLL("shell32.dll")
	kernel32          = syscall.NewLazyDLL("kernel32.dll")
	user32            = syscall.NewLazyDLL("user32.dll")
	ole32             = syscall.NewLazyDLL("ole32.dll")
	comdlg32          = syscall.NewLazyDLL("comdlg32.dll")
	procBrowseFolder  = shell32.NewProc("SHBrowseForFolderW")
	procGetPathFromID = shell32.NewProc("SHGetPathFromIDListW")
	procShellExecute  = shell32.NewProc("ShellExecuteW")
	procDragAccept    = shell32.NewProc("DragAcceptFiles")
	procDragQueryFile = shell32.NewProc("DragQueryFileW")
	procDragFinish    = shell32.NewProc("DragFinish")
	procCoTaskMemFree = ole32.NewProc("CoTaskMemFree")
	procRevokeDrag    = ole32.NewProc("RevokeDragDrop")
	procGetDrives     = kernel32.NewProc("GetLogicalDrives")
	procGetFreeSpace  = kernel32.NewProc("GetDiskFreeSpaceExW")
	procPowerStatus   = kernel32.NewProc("GetSystemPowerStatus")
	procCreateMutex   = kernel32.NewProc("CreateMutexW")
	procGetOpenFile   = comdlg32.NewProc("GetOpenFileNameW")
	procSetWindowLong = user32.NewProc("SetWindowLongPtrW")
	procCallWindow    = user32.NewProc("CallWindowProcW")
	procEnumChild     = user32.NewProc("EnumChildWindows")
	procChangeFilter  = user32.NewProc("ChangeWindowMessageFilterEx")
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

// ---------- multi-select file picker (GetOpenFileNameW) ----------

type openFilename struct {
	lStructSize       uint32
	hwndOwner         uintptr
	hInstance         uintptr
	lpstrFilter       uintptr
	lpstrCustomFilter uintptr
	nMaxCustFilter    uint32
	nFilterIndex      uint32
	lpstrFile         uintptr
	nMaxFile          uint32
	lpstrFileTitle    uintptr
	nMaxFileTitle     uint32
	lpstrInitialDir   uintptr
	lpstrTitle        uintptr
	flags             uint32
	nFileOffset       uint16
	nFileExtension    uint16
	lpstrDefExt       uintptr
	lCustData         uintptr
	lpfnHook          uintptr
	lpTemplateName    uintptr
	pvReserved        uintptr
	dwReserved        uint32
	flagsEx           uint32
}

const (
	ofnAllowMultiSelect = 0x00000200
	ofnExplorer         = 0x00080000
	ofnFileMustExist    = 0x00001000
	ofnPathMustExist    = 0x00000800
	ofnHideReadOnly     = 0x00000004
	ofnNoChangeDir      = 0x00000008
)

// pickFiles shows the standard Windows open dialog with multi-select and
// returns full paths (empty slice when cancelled).
func pickFiles(title string) []string {
	if title == "" {
		title = "選擇要備份的檔案（可多選）"
	}
	// 64K UTF-16 units: room for hundreds of selected files.
	buf := make([]uint16, 65536)
	filterBuf := append(append(syscall.StringToUTF16("所有檔案 (*.*)"), syscall.StringToUTF16("*.*")...), 0)
	titlePtr, _ := syscall.UTF16PtrFromString(title)
	ofn := openFilename{
		hwndOwner:    mainHWND,
		lpstrFilter:  uintptr(unsafe.Pointer(&filterBuf[0])),
		nFilterIndex: 1,
		lpstrFile:    uintptr(unsafe.Pointer(&buf[0])),
		nMaxFile:     uint32(len(buf)),
		lpstrTitle:   uintptr(unsafe.Pointer(titlePtr)),
		flags: ofnAllowMultiSelect | ofnExplorer | ofnFileMustExist |
			ofnPathMustExist | ofnHideReadOnly | ofnNoChangeDir,
	}
	ofn.lStructSize = uint32(unsafe.Sizeof(ofn))
	r, _, _ := procGetOpenFile.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		return nil // cancelled or error; either way nothing was chosen
	}
	return parseOpenFileNameBuffer(buf)
}

// ---------- native drag & drop (WM_DROPFILES) ----------
//
// WebView2's HTML5 drop events do not expose full file paths, so real
// paths come from the shell: DragAcceptFiles + WM_DROPFILES. The WebView2
// child windows cover the client area and register an OLE drop target, so
// we (a) subclass the top window and every descendant, intercepting only
// WM_DROPFILES and forwarding everything else to the original proc, and
// (b) RevokeDragDrop on descendants so the shell falls back to
// WM_DROPFILES instead of OLE. Descendants are re-scanned on every
// takeDroppedPaths poll because Chromium creates/recreates child windows.
// Dropped paths are queued for the UI to collect via takeDroppedPaths.

const (
	wmDropFiles      = 0x0233
	wmCopyData       = 0x004A
	wmCopyGlobalData = 0x0049
	msgfltAllow      = 1
	gwlpWndProc      = ^uintptr(3) // -4
)

var (
	mainHWND    uintptr
	dropMu      sync.Mutex
	dropQueue   []string
	origProcs   = map[uintptr]uintptr{}
	dropWndCb   uintptr
	enumChildCb uintptr
)

func setupDropTarget(hwnd uintptr) {
	mainHWND = hwnd
	dropWndCb = syscall.NewCallback(dropWndProc)
	enumChildCb = syscall.NewCallback(func(child, _ uintptr) uintptr {
		hookDropWindow(child)
		return 1 // continue enumerating
	})
	hookDropWindow(hwnd)
	refreshDropTargets()
}

// refreshDropTargets hooks any descendant windows created since last time.
// Called from the UI poll (takeDroppedPaths), i.e. on the UI thread.
func refreshDropTargets() {
	if mainHWND == 0 {
		return
	}
	procEnumChild.Call(mainHWND, enumChildCb, 0)
}

func hookDropWindow(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	// Let a non-elevated Explorer drop onto us even if we run elevated (UIPI).
	for _, msg := range []uintptr{wmDropFiles, wmCopyData, wmCopyGlobalData} {
		procChangeFilter.Call(hwnd, msg, msgfltAllow, 0)
	}
	procRevokeDrag.Call(hwnd) // drop OLE target so WM_DROPFILES is delivered
	procDragAccept.Call(hwnd, 1)
	dropMu.Lock()
	_, hooked := origProcs[hwnd]
	dropMu.Unlock()
	if hooked {
		return
	}
	orig, _, _ := procSetWindowLong.Call(hwnd, gwlpWndProc, dropWndCb)
	if orig != 0 {
		dropMu.Lock()
		origProcs[hwnd] = orig
		dropMu.Unlock()
	}
}

func dropWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	if msg == wmDropFiles {
		count, _, _ := procDragQueryFile.Call(wParam, 0xFFFFFFFF, 0, 0)
		var paths []string
		for i := uintptr(0); i < count; i++ {
			n, _, _ := procDragQueryFile.Call(wParam, i, 0, 0)
			if n == 0 {
				continue
			}
			buf := make([]uint16, n+1)
			procDragQueryFile.Call(wParam, i, uintptr(unsafe.Pointer(&buf[0])), n+1)
			if p := syscall.UTF16ToString(buf); p != "" {
				paths = append(paths, p)
			}
		}
		procDragFinish.Call(wParam)
		if len(paths) > 0 {
			dropMu.Lock()
			dropQueue = append(dropQueue, paths...)
			dropMu.Unlock()
		}
		return 0
	}
	dropMu.Lock()
	orig := origProcs[hwnd]
	dropMu.Unlock()
	if orig != 0 {
		ret, _, _ := procCallWindow.Call(orig, hwnd, uintptr(msg), wParam, lParam)
		return ret
	}
	return 0
}

// takeDroppedPaths drains the native drop queue (UI polls this).
func takeDroppedPaths() []string {
	refreshDropTargets()
	dropMu.Lock()
	defer dropMu.Unlock()
	if len(dropQueue) == 0 {
		return nil
	}
	out := dropQueue
	dropQueue = nil
	return out
}

// --- registry inventory (advapi32, no cgo) ---

var (
	advapi32          = syscall.NewLazyDLL("advapi32.dll")
	procRegOpenKey    = advapi32.NewProc("RegOpenKeyExW")
	procRegEnumKey    = advapi32.NewProc("RegEnumKeyExW")
	procRegQueryValue = advapi32.NewProc("RegQueryValueExW")
	procRegEnumValue  = advapi32.NewProc("RegEnumValueW")
	procRegCloseKey   = advapi32.NewProc("RegCloseKey")
)

const (
	hkeyCurrentUser  = 0x80000001
	hkeyLocalMachine = 0x80000002
	keyRead          = 0x20019
	regSZ            = 1
	regExpandSZ      = 2
)

func regOpen(root uintptr, path string) (uintptr, bool) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, false
	}
	var h uintptr
	r, _, _ := procRegOpenKey.Call(root, uintptr(unsafe.Pointer(p)), 0, keyRead, uintptr(unsafe.Pointer(&h)))
	return h, r == 0
}

func regClose(h uintptr) {
	if h != 0 {
		procRegCloseKey.Call(h)
	}
}

func regSubKeys(h uintptr) []string {
	var out []string
	for i := 0; ; i++ {
		buf := make([]uint16, 512)
		size := uint32(len(buf))
		r, _, _ := procRegEnumKey.Call(h, uintptr(i), uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&size)), 0, 0, 0, 0)
		if r != 0 {
			break
		}
		out = append(out, syscall.UTF16ToString(buf[:size]))
	}
	return out
}

func regString(h uintptr, name string) string {
	p, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return ""
	}
	var typ uint32
	buf := make([]uint16, 1024)
	size := uint32(len(buf) * 2)
	r, _, _ := procRegQueryValue.Call(h, uintptr(unsafe.Pointer(p)), 0,
		uintptr(unsafe.Pointer(&typ)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if r != 0 || (typ != regSZ && typ != regExpandSZ) {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

func regValueNames(h uintptr) []string {
	var out []string
	for i := 0; ; i++ {
		buf := make([]uint16, 512)
		size := uint32(len(buf))
		r, _, _ := procRegEnumValue.Call(h, uintptr(i), uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&size)), 0, 0, 0, 0)
		if r != 0 {
			break
		}
		out = append(out, syscall.UTF16ToString(buf[:size]))
	}
	return out
}

// readRegistryInventory reads installed programs (HKLM/HKCU, 64/32-bit
// Uninstall keys), mapped network drives (HKCU\Network) and printers
// (HKCU Devices). Anything unreadable is reported in Note, not hidden.
func readRegistryInventory() registryInventory {
	var inv registryInventory
	seen := map[string]bool{}
	uninstallKeys := []struct {
		root uintptr
		path string
	}{
		{hkeyLocalMachine, `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`},
		{hkeyLocalMachine, `SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall`},
		{hkeyCurrentUser, `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`},
	}
	anyUninstall := false
	for _, uk := range uninstallKeys {
		h, ok := regOpen(uk.root, uk.path)
		if !ok {
			continue
		}
		anyUninstall = true
		for _, sub := range regSubKeys(h) {
			sh, ok := regOpen(h, sub)
			if !ok {
				continue
			}
			name := regString(sh, "DisplayName")
			if name != "" && regString(sh, "SystemComponent") != "1" {
				key := lowerASCII(name)
				if !seen[key] {
					seen[key] = true
					inv.Programs = append(inv.Programs, InstalledProgram{
						Name: name, Version: regString(sh, "DisplayVersion"),
						Publisher: regString(sh, "Publisher"),
					})
				}
			}
			regClose(sh)
		}
		regClose(h)
	}
	if !anyUninstall {
		inv.Note = "登錄 Uninstall 機碼讀不到，已安裝程式清單可能不完整。"
	}
	if h, ok := regOpen(hkeyCurrentUser, `Network`); ok {
		for _, drive := range regSubKeys(h) {
			if sh, ok := regOpen(h, drive); ok {
				remote := regString(sh, "RemotePath")
				if remote != "" {
					inv.NetworkDrives = append(inv.NetworkDrives, drive+": -> "+remote)
				}
				regClose(sh)
			}
		}
		regClose(h)
	}
	if h, ok := regOpen(hkeyCurrentUser, `Software\Microsoft\Windows NT\CurrentVersion\Devices`); ok {
		inv.Printers = regValueNames(h)
		regClose(h)
	} else if inv.Note == "" {
		inv.Note = "印表機登錄讀不到，清單可能不含印表機。"
	}
	return inv
}

func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

// openURL opens a URL (e.g. chrome://password-manager/settings) via the
// shell. chrome:// URLs only work when Chrome handles them; the UI also
// offers copy-to-clipboard as a fallback.
func openURL(url string) error {
	return openPath(url)
}
