package main

// 散落偵測雷達 + 遺漏保險：掃已知位置，回報大小/檔案數/最近修改/大檔/
// 重複檔/敏感檔/讀不到清單；自動排除垃圾目錄並說明排除了什麼、為什麼。

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type KnownLocation struct {
	Label string `json:"label"`
	Path  string `json:"path"`
	Kind  string `json:"kind"`
}

func knownLocations(home string) []KnownLocation {
	j := func(parts ...string) string { return filepath.Join(append([]string{home}, parts...)...) }
	locs := []KnownLocation{
		{"桌面 Desktop", j("Desktop"), "folder"},
		{"文件 Documents", j("Documents"), "folder"},
		{"下載 Downloads", j("Downloads"), "folder"},
		{"圖片 Pictures", j("Pictures"), "folder"},
		{"影片 Videos", j("Videos"), "folder"},
		{"音樂 Music", j("Music"), "folder"},
		{"VSCode 未存檔備份", j("AppData", "Roaming", "Code", "Backups"), "vscode"},
	}
	// Browser bookmarks: every detected Chrome/Edge profile; if none is
	// detected, keep one placeholder row so the radar shows it as missing.
	bookmarks := browserBookmarkPaths(home, "")
	if len(bookmarks) == 0 {
		locs = append(locs,
			KnownLocation{"Chrome 書籤（未偵測到）", j("AppData", "Local", "Google", "Chrome", "User Data", "Default", "Bookmarks"), "bookmark"},
			KnownLocation{"Edge 書籤（未偵測到）", j("AppData", "Local", "Microsoft", "Edge", "User Data", "Default", "Bookmarks"), "bookmark"})
	}
	for _, b := range bookmarks {
		locs = append(locs, KnownLocation{b.Label, b.Path, "bookmark"})
	}
	qa := quickAccessPaths(home)
	if len(qa) == 0 {
		locs = append(locs, KnownLocation{"快速存取 Quick Access（未偵測到）",
			j("AppData", "Roaming", "Microsoft", "Windows", "Recent", "AutomaticDestinations"), "quickaccess"})
	}
	for _, q := range qa {
		locs = append(locs, KnownLocation{q.Label, q.Path, "quickaccess"})
	}
	locs = append(locs,
		KnownLocation{`D 槽專案區 D:\Projects`, `D:\Projects`, "drive"},
		KnownLocation{`D 槽工作區 D:\工作`, `D:\工作`, "drive"},
		KnownLocation{`D 槽 FileStack 倉庫`, `D:\FileStack倉庫`, "drive"})
	return locs
}

type OmitItem struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
	Size   int64  `json:"size"`
}

type LocationStat struct {
	Label        string `json:"label"`
	Path         string `json:"path"`
	Exists       bool   `json:"exists"`
	FileCount    int    `json:"fileCount"`
	TotalSize    int64  `json:"totalSize"`
	LastModified string `json:"lastModified"`
}

type ScanResult struct {
	Locations    []LocationStat    `json:"locations"`
	LargeFiles   []FileCandidate   `json:"largeFiles"`
	Duplicates   []DuplicateGroup  `json:"duplicates"`
	Sensitive    []SensitiveHit    `json:"sensitive"`
	Unreadable   []OmitItem        `json:"unreadable"`
	Omitted      []OmitItem        `json:"omitted"` // 遺漏保險
	TotalSize    int64             `json:"totalSize"`
	TotalFiles   int               `json:"totalFiles"`
	SmallFiles   int               `json:"smallFiles"`
	Summary      ScanSummary       `json:"summary"`
	PasswordCSVs []PasswordCSVInfo `json:"passwordCsvs"`
}

type DuplicateGroup struct {
	Size  int64    `json:"size"`
	Paths []string `json:"paths"`
}

type SensitiveHit struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// collectFiles walks sources, applying exclusions. Returns candidates and
// omitted list (aggregated junk dirs + excluded files, capped samples).
func collectFiles(sources, excludes []string, ctl *jobCtl) ([]FileCandidate, []OmitItem, []OmitItem) {
	return collectFilesOpts(sources, excludes, ctl, false)
}

// collectFilesOpts: allowPasswordCSV only for encrypted vault plans.
// A plaintext browser password export must never enter a plain plan
// (e.g. via a broad Downloads/Desktop source) and sail unencrypted.
func collectFilesOpts(sources, excludes []string, ctl *jobCtl, allowPasswordCSV bool) ([]FileCandidate, []OmitItem, []OmitItem) {
	var cands []FileCandidate
	var omitted []OmitItem
	var unreadable []OmitItem
	seen := map[string]bool{}

	addOmitted := func(path, reason string, size int64) {
		if len(omitted) < 300 {
			omitted = append(omitted, OmitItem{Path: path, Reason: reason, Size: size})
		}
	}

	for _, src := range sources {
		src = strings.TrimSpace(src)
		if src == "" {
			continue
		}
		info, err := os.Stat(src)
		if err != nil {
			unreadable = append(unreadable, OmitItem{Path: src, Reason: "來源不存在或讀不到（可能已被移動）。檢查路徑，或在計畫裡移除這個來源。"})
			continue
		}
		if !info.IsDir() {
			if !allowPasswordCSV && isPasswordCSVFile(src) {
				addOmitted(src, "明文密碼 CSV 不進一般計畫：請走「搬家完成」頁的加密渡送流程，絕不明文上共用碟", info.Size())
				continue
			}
			rel := filepath.Base(src)
			if ex, reason := matchExclude(rel, excludes); ex {
				addOmitted(src, reason, info.Size())
				continue
			}
			if !seen[src] {
				seen[src] = true
				cands = append(cands, FileCandidate{Path: src, Rel: rel, Size: info.Size(), ModTime: info.ModTime()})
			}
			continue
		}
		rootName := filepath.Base(src)
		_ = filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
			if ctl != nil && ctl.cancelled.Load() {
				return errCancelled
			}
			if err != nil {
				if len(unreadable) < 200 {
					unreadable = append(unreadable, OmitItem{Path: path, Reason: "讀不到：" + err.Error() + "（檔案可能被程式鎖定，關閉該程式後重試）"})
				}
				if d != nil && d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			relWithin, _ := filepath.Rel(src, path)
			rel := rootName
			if relWithin != "." {
				rel = rootName + "/" + filepath.ToSlash(relWithin)
			}
			if d.IsDir() {
				if relWithin != "." {
					if ex, reason := matchExclude(rel, excludes); ex {
						addOmitted(path, reason, dirSizeQuick(path))
						return filepath.SkipDir
					}
				}
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				if len(unreadable) < 200 {
					unreadable = append(unreadable, OmitItem{Path: path, Reason: "讀不到檔案資訊：" + err.Error()})
				}
				return nil
			}
			if !allowPasswordCSV && isPasswordCSVFile(path) {
				addOmitted(path, "明文密碼 CSV 不進一般計畫：請走「搬家完成」頁的加密渡送流程，絕不明文上共用碟", fi.Size())
				return nil
			}
			if ex, reason := matchExclude(rel, excludes); ex {
				addOmitted(path, reason, fi.Size())
				return nil
			}
			if seen[path] {
				return nil
			}
			seen[path] = true
			cands = append(cands, FileCandidate{Path: path, Rel: rel, Size: fi.Size(), ModTime: fi.ModTime()})
			return nil
		})
	}
	return cands, omitted, unreadable
}

func dirSizeQuick(root string) int64 {
	var total int64
	count := 0
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, e := d.Info(); e == nil {
				total += fi.Size()
			}
			count++
			if count > 5000 {
				return filepath.SkipAll
			}
		}
		return nil
	})
	return total
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func hashBytes(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// scanRadar scans known locations. Duplicate detection: group by size
// (>1MB), then hash only same-size candidates.
func scanRadar(home string, ctl *jobCtl) (*ScanResult, error) {
	locs := knownLocations(home)
	res := &ScanResult{
		Locations: []LocationStat{}, LargeFiles: []FileCandidate{},
		Duplicates: []DuplicateGroup{}, Sensitive: []SensitiveHit{},
		Unreadable: []OmitItem{}, Omitted: []OmitItem{},
	}
	bySize := map[int64][]string{}
	var all []FileCandidate

	for i, loc := range locs {
		if ctl != nil {
			if err := ctl.check(); err != nil {
				return nil, err
			}
			ctl.progress(float64(i)/float64(len(locs)), "掃描 "+loc.Label+"…")
		}
		stat := LocationStat{Label: loc.Label, Path: loc.Path}
		if _, err := os.Stat(loc.Path); err != nil {
			res.Locations = append(res.Locations, stat)
			continue
		}
		stat.Exists = true
		cands, omitted, unreadable := collectFiles([]string{loc.Path}, nil, ctl)
		var lastMod time.Time
		for _, c := range cands {
			stat.FileCount++
			stat.TotalSize += c.Size
			if c.ModTime.After(lastMod) {
				lastMod = c.ModTime
			}
			if c.Size < 64*1024 {
				res.SmallFiles++
			}
			if r := sensitiveReason(c.Path); r != "" && len(res.Sensitive) < 100 {
				res.Sensitive = append(res.Sensitive, SensitiveHit{Path: c.Path, Reason: r})
			}
			if c.Size > 1024*1024 {
				bySize[c.Size] = append(bySize[c.Size], c.Path)
			}
			all = append(all, c)
		}
		if !lastMod.IsZero() {
			stat.LastModified = lastMod.Format(time.RFC3339)
		}
		res.Omitted = append(res.Omitted, omitted...)
		res.Unreadable = append(res.Unreadable, unreadable...)
		res.Locations = append(res.Locations, stat)
		res.TotalFiles += stat.FileCount
		res.TotalSize += stat.TotalSize
	}
	if len(res.Omitted) > 300 {
		res.Omitted = res.Omitted[:300]
	}
	if len(res.Unreadable) > 200 {
		res.Unreadable = res.Unreadable[:200]
	}

	sort.Slice(all, func(a, b int) bool { return all[a].Size > all[b].Size })
	for i := 0; i < len(all) && i < 20; i++ {
		res.LargeFiles = append(res.LargeFiles, all[i])
	}

	var dupWaste int64
	for size, paths := range bySize {
		if len(paths) < 2 {
			continue
		}
		byHash := map[string][]string{}
		for _, p := range paths {
			if h, err := hashFile(p); err == nil {
				byHash[h] = append(byHash[h], p)
			}
		}
		for _, ps := range byHash {
			if len(ps) > 1 {
				res.Duplicates = append(res.Duplicates, DuplicateGroup{Size: size, Paths: ps})
				dupWaste += size * int64(len(ps)-1)
			}
		}
	}
	sort.Slice(res.Duplicates, func(a, b int) bool { return res.Duplicates[a].Size > res.Duplicates[b].Size })
	if len(res.Duplicates) > 50 {
		res.Duplicates = res.Duplicates[:50]
	}

	res.PasswordCSVs = detectPasswordCSVs(home)
	res.Summary = ScanSummary{
		At: time.Now().Format(time.RFC3339), TotalFiles: res.TotalFiles,
		TotalSize: res.TotalSize, SmallFiles: res.SmallFiles,
		SensitiveCount: len(res.Sensitive), DupWasteBytes: dupWaste,
		Unreadable: len(res.Unreadable),
	}
	return res, nil
}
