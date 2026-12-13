package main

// Chrome/Edge 密碼安全渡送。
//
// 安全紅線：本檔只回報匯出 CSV 的路徑、筆數與修改時間，絕不把任何
// 密碼/帳號/網址內容放進回傳結構、UI、log 或 history。解析 CSV 時
// 逐列讀取後立即丟棄內容，只計數。
//
// 背景：Chrome 密碼存在 Login Data，用 Windows DPAPI 綁定舊電腦帳號
// 加密，複製檔案到新電腦解不開。正確流程是使用者本人在 Chrome
// 密碼管理員匯出 CSV（需 Windows 驗證，程式不碰密碼輸入），渡棧
// 立刻把明文 CSV 加密進憑證保險箱計畫打包，驗證可解密後，經使用者
// 確認覆寫清除明文。絕不明文上共用碟。

import (
	"crypto/rand"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// PasswordCSVInfo is metadata only — no credential content, ever.
type PasswordCSVInfo struct {
	Path     string `json:"path"`
	Browser  string `json:"browser"` // Chrome | Edge
	Count    int    `json:"count"`   // 筆數（不含表頭）
	Size     int64  `json:"size"`
	Modified string `json:"modified"`
}

var passwordCSVNameHints = []struct {
	browser string
	hints   []string
}{
	{"Chrome", []string{"chrome 密碼", "chrome passwords", "chrome密碼", "google chrome 密碼", "chrome_passwords"}},
	{"Edge", []string{"microsoft edge 密碼", "edge 密碼", "edge passwords", "microsoft edge passwords", "edge密碼"}},
}

// passwordCSVBrowser guesses the browser from the file name; "" if unknown.
func passwordCSVBrowser(name string) string {
	lower := strings.ToLower(name)
	for _, g := range passwordCSVNameHints {
		for _, h := range g.hints {
			if strings.Contains(lower, h) {
				return g.browser
			}
		}
	}
	// Generic password export names: still worth header-checking.
	if strings.Contains(lower, "密碼") || strings.Contains(lower, "password") {
		return "Chrome"
	}
	return ""
}

// inspectPasswordCSV validates the header (name,url,username,password in
// some order, Chrome/Edge export format) and counts data rows. Row content
// is read and immediately discarded; only the count survives.
func inspectPasswordCSV(path string) (count int, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	header, err := r.Read()
	if err != nil {
		return 0, false
	}
	cols := map[string]bool{}
	for _, h := range header {
		cols[strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, "\ufeff")))] = true
	}
	if !cols["name"] || !cols["url"] || !cols["username"] || !cols["password"] {
		return 0, false
	}
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			// Malformed row: count what we have; content is never kept.
			break
		}
		nonEmpty := false
		for _, v := range rec {
			if strings.TrimSpace(v) != "" {
				nonEmpty = true
				break
			}
		}
		if nonEmpty {
			count++
		}
		// rec (which contains a password) goes out of scope here.
	}
	return count, true
}

// detectPasswordCSVs scans Downloads/Desktop/Documents (top level plus one
// level of subfolders) for browser password export CSVs.
func detectPasswordCSVs(home string) []PasswordCSVInfo {
	var out []PasswordCSVInfo
	seen := map[string]bool{}
	for _, dir := range []string{"Downloads", "Desktop", "Documents"} {
		root := filepath.Join(home, dir)
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		var candidates []string
		for _, e := range entries {
			p := filepath.Join(root, e.Name())
			if e.IsDir() {
				sub, err := os.ReadDir(p)
				if err != nil {
					continue
				}
				for _, se := range sub {
					if !se.IsDir() {
						candidates = append(candidates, filepath.Join(p, se.Name()))
					}
				}
				continue
			}
			candidates = append(candidates, p)
		}
		for _, p := range candidates {
			if !strings.HasSuffix(strings.ToLower(p), ".csv") || seen[p] {
				continue
			}
			browser := passwordCSVBrowser(filepath.Base(p))
			if browser == "" {
				continue
			}
			count, ok := inspectPasswordCSV(p)
			if !ok {
				continue
			}
			info, err := os.Stat(p)
			if err != nil {
				continue
			}
			seen[p] = true
			out = append(out, PasswordCSVInfo{
				Path: p, Browser: browser, Count: count,
				Size: info.Size(), Modified: info.ModTime().Format(time.RFC3339),
			})
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Modified > out[b].Modified })
	if out == nil {
		out = []PasswordCSVInfo{}
	}
	return out
}

// ensurePasswordVaultPlan finds or creates the dedicated encrypted plan for
// password CSVs. It must NOT reuse a vault plan whose sources include a
// whole folder (e.g. Desktop) — packing that would drag unrelated files
// into the password pack and slow the urgent ferry.
func ensurePasswordVaultPlan(st *State, csvPath, browser string) *Plan {
	name := browser + " 密碼保險箱"
	for i := range st.Plans {
		p := &st.Plans[i]
		if p.Template == "vault" && p.Name == name {
			found := false
			for _, s := range p.Sources {
				if strings.EqualFold(s, csvPath) {
					found = true
				}
			}
			if !found {
				p.Sources = append(p.Sources, csvPath)
			}
			p.Encrypt = true
			p.Enabled = true
			return p
		}
	}
	plan := Plan{
		ID: newID("plan"), Name: name, Template: "vault",
		Sources: []string{csvPath}, Excludes: []string{},
		Frequency: "manual", CapGB: 2, KeepVersions: 3,
		Compression: "smart", Encrypt: true, Enabled: true, Priority: 0,
	}
	st.Plans = append([]Plan{plan}, st.Plans...)
	return &st.Plans[0]
}

// verifyPackDecryptable opens an encrypted pack with the password and
// confirms the manifest lists the expected file base name. Used before
// wiping the plaintext CSV: never destroy the only copy unverified.
func verifyPackDecryptable(packPath, password, expectBase string) error {
	rc, manifest, cleanup, err := openPack(packPath, password)
	if err != nil {
		return fmt.Errorf("封存包解密驗證失敗：%v。明文 CSV 尚未清除，請確認密碼後重試", err)
	}
	defer cleanup()
	_ = rc
	for _, e := range manifest.Entries {
		if filepath.Base(e.Rel) == expectBase || filepath.Base(e.Source) == expectBase {
			return nil
		}
	}
	return errors.New("封存包裡找不到密碼 CSV 條目，明文尚未清除。請重新執行加密渡送")
}

// secureWipeFile overwrites the file with random bytes, then zeros, syncs,
// renames to a random name and removes it. On SSDs this does not guarantee
// physical erasure (wear leveling / TRIM) — callers must say so honestly.
func secureWipeFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return errors.New("拒絕清除資料夾：明文清除只針對單一 CSV 檔案")
	}
	size := info.Size()
	// Clear a possible read-only attribute first: on Windows a read-only
	// file cannot be opened for writing at all.
	_ = os.Chmod(path, 0o600)
	f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	buf := make([]byte, 64*1024)
	for pass := 0; pass < 2; pass++ {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			f.Close()
			return err
		}
		var written int64
		for written < size {
			n := int64(len(buf))
			if size-written < n {
				n = size - written
			}
			if pass == 0 {
				if _, err := rand.Read(buf[:n]); err != nil {
					f.Close()
					return err
				}
			} else {
				for i := range buf[:n] {
					buf[i] = 0
				}
			}
			if _, err := f.Write(buf[:n]); err != nil {
				f.Close()
				return err
			}
			written += n
		}
		if err := f.Sync(); err != nil {
			f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	// Rename-then-remove, retrying briefly: on Windows, antivirus or the
	// search indexer may hold a just-written file open without
	// share-delete for a moment, making rename/remove fail transiently
	// even though the content is already overwritten. Retry instead of
	// reporting failure (or worse, leaving the wiped file behind).
	renamed := filepath.Join(filepath.Dir(path), ".ferry-wiped-"+newID("x"))
	cur := path // where the wiped file currently lives
	var lastErr error
	for attempt := 0; attempt < 20; attempt++ {
		if attempt > 0 {
			time.Sleep(100 * time.Millisecond)
		}
		if cur == path {
			if err := os.Rename(path, renamed); err == nil {
				cur = renamed
			}
			// rename blocked (lock): fall through, try removing in place
		}
		if err := os.Remove(cur); err == nil || os.IsNotExist(err) {
			return nil
		} else {
			lastErr = err
		}
	}
	return lastErr
}

// isPasswordCSVFile: filename hint + header validation (content discarded).
func isPasswordCSVFile(path string) bool {
	if !strings.HasSuffix(strings.ToLower(path), ".csv") {
		return false
	}
	if passwordCSVBrowser(filepath.Base(path)) == "" {
		return false
	}
	_, ok := inspectPasswordCSV(path)
	return ok
}
