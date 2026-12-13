package main

// 快速建立備份（v0.1.2）：新手引導與「一鍵建立推薦備份」的後端。
// 先預覽（將建立哪些計畫、來源、第一船估算），使用者確認後才建立計畫；
// 絕不未經確認就打包或裝船。已存在同範本或同名計畫不重複建立。

import (
	"sort"
	"strings"
	"time"
)

// recommendedTemplates is the quick-setup bundle, in creation order:
// rescue first (documents + bookmarks + Quick Access), then the focused
// browser/Quick Access plan.
var recommendedTemplates = []string{"rescue", "browser"}

type RecommendedPlanPreview struct {
	Template string   `json:"template"`
	Name     string   `json:"name"`
	Exists   bool     `json:"exists"` // 已有同範本/同名計畫，不會重複建
	PlanID   string   `json:"planId,omitempty"`
	Sources  []string `json:"sources"`
	Reason   string   `json:"reason"`
}

type FirstShipEstimate struct {
	PlanName      string          `json:"planName"`
	Wave0Files    int             `json:"wave0Files"`
	Wave0Size     int64           `json:"wave0Size"`
	TotalFiles    int             `json:"totalFiles"`
	TotalSize     int64           `json:"totalSize"`
	UsableBytes   int64           `json:"usableBytes"`
	EstimatedShip int             `json:"estimatedShips"`
	TopFiles      []FileCandidate `json:"topFiles"`
}

type QuickSetupPreview struct {
	Plans         []RecommendedPlanPreview `json:"plans"`
	ToCreate      int                      `json:"toCreate"`
	Detected      []DetectedSource         `json:"detected"` // 書籤 + Quick Access 偵測結果
	SharedDirSet  bool                     `json:"sharedDirSet"`
	FirstShip     FirstShipEstimate        `json:"firstShip"`
	AlreadyPacked bool                     `json:"alreadyPacked"`
}

// existingRecommendedPlan finds a plan that already covers a template,
// matched by template id or by (case-insensitive) name, so quick setup
// never creates duplicates even if the user renamed things slightly.
func existingRecommendedPlan(st *State, template, name string) *Plan {
	for i := range st.Plans {
		if st.Plans[i].Template == template {
			return &st.Plans[i]
		}
	}
	for i := range st.Plans {
		if strings.EqualFold(strings.TrimSpace(st.Plans[i].Name), name) {
			return &st.Plans[i]
		}
	}
	return nil
}

// recommendedPlanPreviews builds the would-be plans (not yet added to state)
// plus existence info, without mutating state.
func recommendedPlanPreviews(st *State, home string) ([]RecommendedPlanPreview, []Plan) {
	reasons := map[string]string{
		"rescue":  "桌面/文件/下載 + VSCode 未存檔 + 書籤 + Quick Access，價值密度排序先救最重要的",
		"browser": "Chrome/Edge 所有 profile 書籤（含 .bak）+ Quick Access 釘選，體積小、每天備份不心疼",
	}
	var previews []RecommendedPlanPreview
	var toCreate []Plan
	for _, tpl := range recommendedTemplates {
		candidate := templatePlan(tpl, home)
		pv := RecommendedPlanPreview{
			Template: tpl, Name: candidate.Name,
			Sources: candidate.Sources, Reason: reasons[tpl],
		}
		if pv.Sources == nil {
			pv.Sources = []string{}
		}
		if ex := existingRecommendedPlan(st, tpl, candidate.Name); ex != nil {
			pv.Exists = true
			pv.PlanID = ex.ID
			pv.Name = ex.Name
			pv.Sources = ex.Sources
			if pv.Sources == nil {
				pv.Sources = []string{}
			}
		} else {
			toCreate = append(toCreate, candidate)
		}
		previews = append(previews, pv)
	}
	return previews, toCreate
}

// estimateFirstShip collects the rescue plan's files (existing or would-be)
// and estimates Wave 0 (first ship) contents and total ship count.
// Read-only: it never packs or loads anything.
func estimateFirstShip(st *State, home string, previews []RecommendedPlanPreview) FirstShipEstimate {
	usable := st.Settings.usableBytes()
	est := FirstShipEstimate{UsableBytes: usable, TopFiles: []FileCandidate{}}
	var rescue *RecommendedPlanPreview
	for i := range previews {
		if previews[i].Template == "rescue" {
			rescue = &previews[i]
		}
	}
	if rescue == nil || len(rescue.Sources) == 0 {
		return est
	}
	est.PlanName = rescue.Name
	excludes := templatePlan("rescue", home).Excludes
	if ex := existingRecommendedPlan(st, "rescue", rescue.Name); ex != nil {
		excludes = ex.Excludes
	}
	cands, _, _ := collectFiles(rescue.Sources, excludes, nil)
	cands = scoreCandidates(cands, usable, time.Now())
	for _, c := range cands {
		est.TotalFiles++
		est.TotalSize += c.Size
		if c.Wave == 0 {
			est.Wave0Files++
			est.Wave0Size += c.Size
			if len(est.TopFiles) < 8 {
				est.TopFiles = append(est.TopFiles, c)
			}
		}
	}
	if est.TotalSize > 0 && usable > 0 {
		est.EstimatedShip = int((est.TotalSize + usable - 1) / usable)
	}
	return est
}

func quickSetupPreview(st *State, home string) QuickSetupPreview {
	previews, toCreate := recommendedPlanPreviews(st, home)
	detected := detectedPaths(home, "all")
	if detected == nil {
		detected = []DetectedSource{}
	}
	alreadyPacked := false
	for _, p := range st.Packs {
		if p.Status != "evicted" {
			alreadyPacked = true
		}
	}
	return QuickSetupPreview{
		Plans:         previews,
		ToCreate:      len(toCreate),
		Detected:      detected,
		SharedDirSet:  strings.TrimSpace(st.Settings.SharedDir) != "",
		FirstShip:     estimateFirstShip(st, home, previews),
		AlreadyPacked: alreadyPacked,
	}
}

// applyQuickSetup creates the missing recommended plans. It only creates
// plan settings; packing/shipping still need explicit user action.
func applyQuickSetup(st *State, home string) (created []Plan, skipped []string) {
	_, toCreate := recommendedPlanPreviews(st, home)
	createdTemplates := map[string]bool{}
	for _, p := range toCreate {
		createdTemplates[p.Template] = true
	}
	for _, tpl := range recommendedTemplates {
		if !createdTemplates[tpl] {
			skipped = append(skipped, tpl)
		}
	}
	// Recommended plans go to the front of the ferry queue: rescue first,
	// then browser. Negative priorities keep existing plans' relative order.
	for i, p := range toCreate {
		p.Priority = i - len(toCreate)
		if p.Frequency != "manual" && p.Frequency != "" {
			p.NextDue = nextDue(p.Frequency, time.Now())
		}
		st.Plans = append(st.Plans, p)
		created = append(created, p)
		st.addHistory("plan", "快速建立推薦計畫："+p.Name)
	}
	if len(created) > 0 {
		if st.Settings.Checklist == nil {
			st.Settings.Checklist = map[string]bool{}
		}
		st.Settings.Checklist["plan"] = true
		st.Settings.Checklist["quickSetup"] = true
	}
	sort.SliceStable(st.Plans, func(i, j int) bool { return st.Plans[i].Priority < st.Plans[j].Priority })
	return created, skipped
}

// detectedMissingFromPlans returns detected bookmark/Quick Access sources
// that no plan covers yet (for the coach: radar found them, plans missed).
func detectedMissingFromPlans(st *State, home string) []DetectedSource {
	covered := map[string]bool{}
	for _, p := range st.Plans {
		for _, s := range p.Sources {
			covered[normalizePathKey(s)] = true
		}
	}
	var missing []DetectedSource
	for _, d := range detectedPaths(home, "all") {
		if !covered[normalizePathKey(d.Path)] {
			missing = append(missing, d)
		}
	}
	return missing
}

func normalizePathKey(p string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(p), `/\`))
}
