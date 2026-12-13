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
