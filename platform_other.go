//go:build !windows

package main

// Non-Windows stubs so core logic and tests run on Linux.
// The shipped app is Windows-only; these never run in the released exe.

import "errors"

type driveInfo struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func drivesList() []driveInfo {
	return []driveInfo{{Name: "/", Path: "/"}}
}

func freeSpaceMB(path string) int64 { return -1 }

func batteryStatus() (percent int, charging bool, known bool) {
	return -1, false, false
}

func pickFolder(title string) string { return "" }

func pickFiles(title string) []string { return nil }

func setupDropTarget(hwnd uintptr) {}

func takeDroppedPaths() []string { return nil }

func openPath(path string) error {
	return errors.New("此平台不支援開啟檔案總管")
}

func readRegistryInventory() registryInventory {
	return registryInventory{Note: "非 Windows 平台：登錄（已安裝程式/網路磁碟機/印表機）無法讀取，清單只含檔案型偵測。"}
}

func openURL(url string) error {
	return errors.New("此平台不支援開啟網址")
}
