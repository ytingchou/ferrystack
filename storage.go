package main

// Storage: 盡量用 D 槽。Windows 上預設 D:\FerryStack（打包暫存、封存包、
// WebView2 DataPath 都在這裡，避免佔 C 槽）；沒有 D 槽或不可寫時退回
// exe 旁的 FerryStackData，並在 UI 明示（dataDirNote）。
// 狀態原子寫入（tmp+fsync+rename，舊檔留 .bak），斷電/強制重開可回復。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
)

var dataDir string
var dataDirNote string
var exePath string

func resolveDataDir() string {
	if runtime.GOOS == "windows" {
		if _, err := os.Stat(`D:\`); err == nil {
			candidate := `D:\FerryStack`
			if probeWritable(candidate) {
				dataDirNote = "使用 D 槽暫存（D:\\FerryStack），不佔 C 槽"
				return candidate
			}
		}
		dataDirNote = "找不到可寫的 D 槽，退回 exe 旁 FerryStackData（會佔用該磁碟空間）"
	} else {
		dataDirNote = "非 Windows 測試環境，使用 exe 旁 FerryStackData"
	}
	if exe, err := os.Executable(); err == nil {
		exePath = exe
		candidate := filepath.Join(filepath.Dir(exe), "FerryStackData")
		if probeWritable(candidate) {
			return candidate
		}
	}
	home, _ := os.UserHomeDir()
	fallback := filepath.Join(home, "FerryStackData")
	_ = os.MkdirAll(fallback, 0o755)
	return fallback
}

func probeWritable(dir string) bool {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false
	}
	probe := filepath.Join(dir, ".write-probe")
	f, err := os.OpenFile(probe, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return false
	}
	_, werr := f.WriteString("ok")
	cerr := f.Close()
	_ = os.Remove(probe)
	return werr == nil && cerr == nil
}

func statePath() string  { return filepath.Join(dataDir, "state.json") }
func packsDir() string   { return filepath.Join(dataDir, "packs") }
func archiveDir() string { return filepath.Join(dataDir, "archive") }
func exportsDir() string { return filepath.Join(dataDir, "exports") }
func tmpDir() string     { return filepath.Join(dataDir, "tmp") }

func loadStateFile() *State {
	for _, p := range []string{statePath(), statePath() + ".bak"} {
		b, err := os.ReadFile(p)
		if err == nil && len(b) > 0 {
			st := defaultState()
			if json.Unmarshal(b, st) == nil {
				st.normalize()
				return st
			}
		}
	}
	return defaultState()
}

func saveStateFile(st *State) error {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := statePath() + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if _, err := os.Stat(statePath()); err == nil {
		_ = os.Rename(statePath(), statePath()+".bak")
	}
	return os.Rename(tmp, statePath())
}

// journal: 打包中斷（斷電/關機）時留下紀錄；已完成的包已逐包存入 state，
// 重新打包會靠去重+增量跳過已完成部分，等於續跑。殘留 .tmp 在啟動時清掉。
type journal struct {
	Kind    string `json:"kind"`
	PlanID  string `json:"planId"`
	Started string `json:"started"`
	Note    string `json:"note"`
}

func writeJournal(j journal) {
	b, _ := json.Marshal(j)
	_ = os.MkdirAll(dataDir, 0o755)
	_ = os.WriteFile(filepath.Join(dataDir, "journal.json"), b, 0o644)
}

func clearJournal() { _ = os.Remove(filepath.Join(dataDir, "journal.json")) }

func recoverJournal(st *State) {
	b, err := os.ReadFile(filepath.Join(dataDir, "journal.json"))
	if err == nil && len(b) > 0 {
		var j journal
		if json.Unmarshal(b, &j) == nil {
			st.addHistory("recover", "偵測到上次打包中斷（"+j.Started+"）。已完成的封存包都保留著，重新按打包會自動跳過已完成的部分續跑，不會重來。")
		}
		clearJournal()
	}
	// 清掉半成品 .tmp（不是封存包，刪了安全；絕不刪來源檔）
	for _, dir := range []string{packsDir(), tmpDir()} {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if filepath.Ext(e.Name()) == ".tmp" {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
}
