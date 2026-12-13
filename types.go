package main

// 渡棧 FerryStack v0.2.0 — core types.
// Platform-independent: everything in this file (and scan/pack/ferry/coach)
// runs and is unit-tested on Linux; only main.go/win32.go are Windows-only.

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

const version = "0.2.0"

type Settings struct {
	Role           string          `json:"role"` // sender | receiver
	SharedDir      string          `json:"sharedDir"`
	ShipCapacityMB int             `json:"shipCapacityMB"` // 共用碟容量，預設 300
	BufferMB       int             `json:"bufferMB"`       // 保留緩衝，預設 20 → 可用 280
	CoachEnabled   bool            `json:"coachEnabled"`
	Onboarded      bool            `json:"onboarded"`
	Checklist      map[string]bool `json:"checklist"`
	CoachSeen      map[string]int  `json:"coachSeen"`
	CoachNever     map[string]bool `json:"coachNever"`
	// v0.2.0 搬家完成版
	AutoLoop         bool            `json:"autoLoop"`         // 網路渡口自動迴圈（預設關，使用者明確開啟才啟用）
	BatteryGuardOff  bool            `json:"batteryGuardOff"`  // 電池守護預設開（用 Off 欄位相容舊 state 的零值）
	BatteryThreshold int             `json:"batteryThreshold"` // 電量門檻 %，預設 40
	InventoryDone    map[string]bool `json:"inventoryDone"`    // 程式與設定搬家清單勾選狀態
}

// PasswordFerryState records only metadata about the Chrome/Edge password
// CSV ferry. It must NEVER contain any password, username or URL content.
type PasswordFerryState struct {
	ChromeDone  bool   `json:"chromeDone"`
	EdgeDone    bool   `json:"edgeDone"`
	ChromeCount int    `json:"chromeCount"`
	EdgeCount   int    `json:"edgeCount"`
	LastAt      string `json:"lastAt,omitempty"`
	PackID      string `json:"packId,omitempty"`
	PlainWiped  bool   `json:"plainWiped"`
	Imported    bool   `json:"imported"`
	ImportedAt  string `json:"importedAt,omitempty"`
	ImportWiped bool   `json:"importWiped"`
}

func (s Settings) usableBytes() int64 {
	capMB := s.ShipCapacityMB
	if capMB <= 0 {
		capMB = 300
	}
	buf := s.BufferMB
	if buf < 0 {
		buf = 0
	}
	usable := int64(capMB-buf) * 1024 * 1024
	if usable < 1024*1024 {
		usable = 1024 * 1024
	}
	return usable
}

type Plan struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Sources      []string `json:"sources"`
	Excludes     []string `json:"excludes"`
	Frequency    string   `json:"frequency"` // manual|daily|weekly|monthly
	NextDue      string   `json:"nextDue"`
	CapGB        float64  `json:"capGB"`
	Priority     int      `json:"priority"` // 小的先上船
	KeepVersions int      `json:"keepVersions"`
	Compression  string   `json:"compression"` // smart|fast|max
	Encrypt      bool     `json:"encrypt"`
	Enabled      bool     `json:"enabled"`
	Template     string   `json:"template"`
	LastRunAt    string   `json:"lastRunAt"`
	LastStatus   string   `json:"lastStatus"`
}

type PackRecord struct {
	ID        string `json:"id"`
	RunID     string `json:"runId"`
	PlanID    string `json:"planId"`
	PlanName  string `json:"planName"`
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	CreatedAt string `json:"createdAt"`
	FileCount int    `json:"fileCount"`
	TotalRaw  int64  `json:"totalRaw"`
	Encrypted bool   `json:"encrypted"`
	Wave      int    `json:"wave"`
	Status    string `json:"status"` // packed|loaded|acked|cleaned|evicted
	ShipID    string `json:"shipId"`
}

type Ship struct {
	ID        string   `json:"id"`
	PackIDs   []string `json:"packIds"`
	TotalSize int64    `json:"totalSize"`
	Status    string   `json:"status"` // queued|loaded|awaiting_ack|acked|cleaned
	LoadedAt  string   `json:"loadedAt"`
	AckAt     string   `json:"ackAt"`
	SpeedMBps float64  `json:"speedMBps"`
}

type HistoryEntry struct {
	At      string `json:"at"`
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

type DedupRef struct {
	PackID string `json:"packId"`
	Stored string `json:"stored"`
}

type ScanSummary struct {
	At             string `json:"at"`
	TotalFiles     int    `json:"totalFiles"`
	TotalSize      int64  `json:"totalSize"`
	SmallFiles     int    `json:"smallFiles"`
	SensitiveCount int    `json:"sensitiveCount"`
	DupWasteBytes  int64  `json:"dupWasteBytes"`
	Unreadable     int    `json:"unreadable"`
}

type State struct {
	Settings      Settings                   `json:"settings"`
	Plans         []Plan                     `json:"plans"`
	Packs         []PackRecord               `json:"packs"`
	Ships         []Ship                     `json:"ships"`
	History       []HistoryEntry             `json:"history"`
	Dedup         map[string]DedupRef        `json:"dedup"`
	LastManifest  map[string][]ManifestEntry `json:"lastManifest"`
	LastScan      *ScanSummary               `json:"lastScan,omitempty"`
	PasswordFerry PasswordFerryState         `json:"passwordFerry"`
}

func defaultState() *State {
	return &State{
		Settings: Settings{
			Role: "sender", ShipCapacityMB: 300, BufferMB: 20, CoachEnabled: true,
			Checklist: map[string]bool{}, CoachSeen: map[string]int{}, CoachNever: map[string]bool{},
			BatteryThreshold: 40, InventoryDone: map[string]bool{},
		},
		Plans: []Plan{}, Packs: []PackRecord{}, Ships: []Ship{}, History: []HistoryEntry{},
		Dedup: map[string]DedupRef{}, LastManifest: map[string][]ManifestEntry{},
	}
}

func (st *State) normalize() {
	if st.Settings.ShipCapacityMB <= 0 {
		st.Settings.ShipCapacityMB = 300
	}
	if st.Settings.Role == "" {
		st.Settings.Role = "sender"
	}
	if st.Settings.Checklist == nil {
		st.Settings.Checklist = map[string]bool{}
	}
	if st.Settings.CoachSeen == nil {
		st.Settings.CoachSeen = map[string]int{}
	}
	if st.Settings.CoachNever == nil {
		st.Settings.CoachNever = map[string]bool{}
	}
	if st.Settings.BatteryThreshold <= 0 || st.Settings.BatteryThreshold > 100 {
		st.Settings.BatteryThreshold = 40
	}
	if st.Settings.InventoryDone == nil {
		st.Settings.InventoryDone = map[string]bool{}
	}
	if st.Plans == nil {
		st.Plans = []Plan{}
	}
	if st.Packs == nil {
		st.Packs = []PackRecord{}
	}
	if st.Ships == nil {
		st.Ships = []Ship{}
	}
	if st.History == nil {
		st.History = []HistoryEntry{}
	}
	if st.Dedup == nil {
		st.Dedup = map[string]DedupRef{}
	}
	if st.LastManifest == nil {
		st.LastManifest = map[string][]ManifestEntry{}
	}
	for i := range st.Plans {
		if st.Plans[i].Template == "vault" {
			st.Plans[i].Encrypt = true // 憑證保險箱強制加密
		}
	}
}

func (st *State) addHistory(kind, msg string) {
	st.History = append([]HistoryEntry{{At: time.Now().Format(time.RFC3339), Kind: kind, Message: msg}}, st.History...)
	if len(st.History) > 200 {
		st.History = st.History[:200]
	}
}

func (st *State) planByID(id string) *Plan {
	for i := range st.Plans {
		if st.Plans[i].ID == id {
			return &st.Plans[i]
		}
	}
	return nil
}

func (st *State) packByID(id string) *PackRecord {
	for i := range st.Packs {
		if st.Packs[i].ID == id {
			return &st.Packs[i]
		}
	}
	return nil
}

func (st *State) shipByID(id string) *Ship {
	for i := range st.Ships {
		if st.Ships[i].ID == id {
			return &st.Ships[i]
		}
	}
	return nil
}

// idCounter guarantees uniqueness within a process even when many IDs are
// minted in the same instant. Windows' clock granularity (~15ms) made
// UnixNano-only IDs collide for ships/packs created back-to-back, which
// broke loadShip (second ship looked like the first, already awaiting ACK).
var idCounter atomic.Uint64

func newID(prefix string) string {
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), idCounter.Add(1))
}

func nextDue(freq string, from time.Time) string {
	switch freq {
	case "daily":
		return from.AddDate(0, 0, 1).Format(time.RFC3339)
	case "weekly":
		return from.AddDate(0, 0, 7).Format(time.RFC3339)
	case "monthly":
		return from.AddDate(0, 1, 0).Format(time.RFC3339)
	}
	return ""
}

func planDue(p Plan, now time.Time) bool {
	if !p.Enabled || p.Frequency == "manual" || p.Frequency == "" {
		return false
	}
	if p.NextDue == "" {
		return true
	}
	t, err := time.Parse(time.RFC3339, p.NextDue)
	return err == nil && !now.Before(t)
}

// --- templates ---

func templatePlan(template, home string) Plan {
	j := func(parts ...string) string { return filepath.Join(append([]string{home}, parts...)...) }
	p := Plan{
		ID: newID("plan"), Frequency: "manual", CapGB: 20, KeepVersions: 3,
		Compression: "smart", Enabled: true, Template: template,
		Excludes: []string{"*.tmp", "*.log", "~$*"},
	}
	switch template {
	case "rescue":
		p.Name = "救命包"
		p.Priority = 0
		p.Frequency = "daily"
		p.Sources = []string{
			j("Desktop"), j("Documents"), j("Downloads"),
			j("AppData", "Roaming", "Code", "Backups"),
		}
		// Detected at creation time: every Chrome/Edge profile's bookmarks
		// plus Quick Access pins; nothing hard-coded that may not exist.
		p.Sources = append(p.Sources, detectedSourcePaths(home, "all")...)
	case "browser":
		p.Name = "瀏覽器與快速存取"
		p.Priority = 0
		p.Frequency = "daily"
		p.CapGB = 2
		p.Sources = detectedSourcePaths(home, "all")
	case "work":
		p.Name = "工作專案"
		p.Priority = 1
		p.Frequency = "weekly"
		p.Sources = []string{j("Documents"), `D:\Projects`, `D:\工作`}
	case "media":
		p.Name = "照片與媒體"
		p.Priority = 2
		p.Frequency = "monthly"
		p.CapGB = 100
		p.Compression = "fast"
		p.Sources = []string{j("Pictures"), j("Videos"), j("Music")}
	case "vault":
		p.Name = "憑證保險箱"
		p.Priority = 0
		p.Encrypt = true
		p.CapGB = 2
		p.Sources = []string{j("Desktop")}
		p.Excludes = []string{}
	default:
		p.Name = "自訂計畫"
		p.Priority = 3
		p.Template = "custom"
	}
	return p
}

// --- exclusion & sensitivity ---

var junkDirs = map[string]string{
	"node_modules":              "node_modules 依賴目錄（可重新安裝）",
	".git":                      ".git 版本庫內部檔案",
	".svn":                      ".svn 版本庫內部檔案",
	"__pycache__":               "Python 快取",
	".cache":                    "快取目錄",
	"cache":                     "快取目錄",
	"temp":                      "暫存目錄",
	"tmp":                       "暫存目錄",
	"$recycle.bin":              "資源回收筒",
	"system volume information": "系統還原資訊",
	".next":                     "建置快取",
	"dist":                      "建置輸出（可重新產生）",
	"target":                    "建置輸出（可重新產生）",
	".gradle":                   "建置快取",
	"appdata":                   "AppData（程式資料，書籤等重要檔請用救命包單獨指定）",
}

// matchExclude returns (excluded, reason). Patterns: "*.ext", "name", "dir/name", substring with *.
func matchExclude(rel string, patterns []string) (bool, string) {
	relSlash := strings.ReplaceAll(rel, "\\", "/")
	base := relSlash
	if i := strings.LastIndex(relSlash, "/"); i >= 0 {
		base = relSlash[i+1:]
	}
	for _, part := range strings.Split(relSlash, "/") {
		if reason, ok := junkDirs[strings.ToLower(part)]; ok {
			// AppData only excluded when it appears mid-path from a broad source;
			// a source explicitly pointing inside AppData yields rel without it.
			return true, "自動排除：" + reason
		}
	}
	for _, pat := range patterns {
		pat = strings.TrimSpace(strings.ReplaceAll(pat, "\\", "/"))
		if pat == "" {
			continue
		}
		if ok, _ := filepath.Match(pat, base); ok {
			return true, "符合排除樣式 " + pat
		}
		if ok, _ := filepath.Match(pat, relSlash); ok {
			return true, "符合排除樣式 " + pat
		}
		if !strings.Contains(pat, "*") && strings.Contains(strings.ToLower(relSlash), strings.ToLower(pat)) {
			return true, "符合排除樣式 " + pat
		}
	}
	return false, ""
}

func sensitiveReason(path string) string {
	base := strings.ToLower(filepath.Base(path))
	lower := strings.ToLower(path)
	switch {
	case base == ".env" || strings.HasPrefix(base, ".env."):
		return ".env 環境設定（常含金鑰）"
	case base == "id_rsa" || base == "id_ed25519" || strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") || strings.HasSuffix(base, ".pfx") || strings.HasSuffix(base, ".p12"):
		return "私鑰/憑證檔案"
	case strings.Contains(base, "credential") || strings.Contains(base, "password") || strings.Contains(base, "passwd") || strings.Contains(base, "密碼") || strings.Contains(base, "帳號"):
		return "檔名含憑證/密碼字樣"
	case strings.HasSuffix(base, ".kdbx") || strings.Contains(lower, "keepass"):
		return "密碼管理器資料庫"
	case base == "bookmarks":
		return "瀏覽器書籤"
	}
	return ""
}

// --- value density ---

type FileCandidate struct {
	Path    string    `json:"path"`
	Rel     string    `json:"rel"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"-"`
	Score   float64   `json:"score"`
	Reason  string    `json:"reason"`
	Wave    int       `json:"wave"`
}

func importance(c FileCandidate, now time.Time) (float64, string) {
	ext := strings.ToLower(filepath.Ext(c.Path))
	base := strings.ToLower(filepath.Base(c.Path))
	imp := 30.0
	reason := "一般檔案"
	switch {
	case sensitiveReason(c.Path) != "":
		imp, reason = 100, "敏感/憑證類（"+sensitiveReason(c.Path)+"）"
	case strings.Contains(strings.ToLower(c.Path), "backups") && strings.Contains(strings.ToLower(c.Path), "code"):
		imp, reason = 98, "VSCode 未存檔備份"
	case containsAny(ext, ".docx", ".xlsx", ".pptx", ".doc", ".xls", ".ppt", ".pdf", ".md", ".txt", ".odt", ".csv"):
		imp, reason = 85, "文件"
	case containsAny(ext, ".go", ".py", ".js", ".ts", ".tsx", ".java", ".c", ".cpp", ".cs", ".rs", ".json", ".yaml", ".yml", ".toml", ".sql", ".html", ".css"):
		imp, reason = 80, "程式碼/設定"
	case containsAny(ext, ".jpg", ".jpeg", ".png", ".heic", ".gif", ".webp"):
		imp, reason = 55, "照片"
	case containsAny(ext, ".mp4", ".mov", ".mkv", ".avi", ".zip", ".7z", ".rar", ".iso", ".exe", ".msi"):
		imp, reason = 20, "大檔/安裝檔（可再取得）"
	case strings.HasPrefix(base, "~$"):
		imp, reason = 1, "Office 鎖定暫存檔"
	}
	age := now.Sub(c.ModTime)
	switch {
	case age < 7*24*time.Hour:
		imp *= 1.5
		reason += "・最近修改"
	case age < 30*24*time.Hour:
		imp *= 1.2
	case age > 365*24*time.Hour:
		imp *= 0.6
		reason += "・一年未動"
	}
	return imp, reason
}

func containsAny(s string, opts ...string) bool {
	for _, o := range opts {
		if s == o {
			return true
		}
	}
	return false
}

// scoreCandidates computes 價值密度 = 重要性 / sqrt(大小KB+10)，並分波次。
// Wave 0 必救：依密度排序先塞滿第一船可用容量；Wave 2：大檔；其餘 Wave 1。
func scoreCandidates(cands []FileCandidate, usable int64, now time.Time) []FileCandidate {
	for i := range cands {
		imp, reason := importance(cands[i], now)
		sizeKB := float64(cands[i].Size) / 1024
		cands[i].Score = imp * 100 / sqrtApprox(sizeKB+10)
		cands[i].Reason = reason
	}
	sort.SliceStable(cands, func(a, b int) bool { return cands[a].Score > cands[b].Score })
	var filled int64
	for i := range cands {
		switch {
		case filled+cands[i].Size <= usable:
			cands[i].Wave = 0
			filled += cands[i].Size
		case cands[i].Size > 50*1024*1024:
			cands[i].Wave = 2
		default:
			cands[i].Wave = 1
		}
	}
	return cands
}

func sqrtApprox(x float64) float64 {
	if x <= 0 {
		return 1
	}
	// Newton iterations; avoids math import noise, plenty accurate here.
	g := x / 2
	if g < 1 {
		g = 1
	}
	for i := 0; i < 20; i++ {
		g = (g + x/g) / 2
	}
	return g
}
