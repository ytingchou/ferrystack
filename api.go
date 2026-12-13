package main

// JS bridge: single binding ferryCall(method, argsJSON) -> JSON string.
// All logic lives in Go; UI is presentation only.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type app struct {
	mu             sync.Mutex
	state          *State
	jobs           *jobManager
	coachShownSess bool
	coachLater     map[string]bool
}

var theApp *app

func initApp() {
	dataDir = resolveDataDir()
	st := loadStateFile()
	recoverJournal(st)
	theApp = &app{state: st, jobs: newJobManager(), coachLater: map[string]bool{}}
}

func (a *app) save() {
	_ = saveStateFile(a.state)
}

func okJSON(v map[string]interface{}) string {
	v["ok"] = true
	b, _ := json.Marshal(v)
	return string(b)
}

func errJSON(format string, args ...interface{}) string {
	b, _ := json.Marshal(map[string]interface{}{"ok": false, "error": fmt.Sprintf(format, args...)})
	return string(b)
}

func homeDir() string {
	h, _ := os.UserHomeDir()
	return h
}

func (a *app) info() map[string]interface{} {
	sharedFree := int64(-1)
	if a.state.Settings.SharedDir != "" {
		sharedFree = freeSpaceMB(a.state.Settings.SharedDir)
	}
	pct, charging, known := batteryStatus()
	return map[string]interface{}{
		"version": version, "dataDir": dataDir, "dataDirNote": dataDirNote,
		"home": homeDir(), "drives": drivesList(), "sharedFreeMB": sharedFree,
		"battery":        map[string]interface{}{"known": known, "percent": pct, "charging": charging},
		"knownLocations": knownLocations(homeDir()),
	}
}

func ferryCall(method, argsJSON string) string {
	a := theApp
	var args map[string]json.RawMessage
	_ = json.Unmarshal([]byte(argsJSON), &args)
	getStr := func(k string) string {
		var s string
		if raw, ok := args[k]; ok {
			_ = json.Unmarshal(raw, &s)
		}
		return s
	}
	getBool := func(k string) bool {
		var b bool
		if raw, ok := args[k]; ok {
			_ = json.Unmarshal(raw, &b)
		}
		return b
	}
	getInt := func(k string) int {
		var n int
		if raw, ok := args[k]; ok {
			_ = json.Unmarshal(raw, &n)
		}
		return n
	}

	switch method {
	case "getState":
		a.mu.Lock()
		defer a.mu.Unlock()
		return okJSON(map[string]interface{}{"state": a.state, "info": a.info()})

	case "saveSettings":
		var wrap struct {
			Settings Settings `json:"settings"`
		}
		if err := json.Unmarshal([]byte(argsJSON), &wrap); err != nil {
			return errJSON("設定格式錯誤：%v", err)
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		// 保留教練統計（UI 不送這些欄位時不要洗掉）
		seen, never := a.state.Settings.CoachSeen, a.state.Settings.CoachNever
		a.state.Settings = wrap.Settings
		if a.state.Settings.CoachSeen == nil {
			a.state.Settings.CoachSeen = seen
		}
		if a.state.Settings.CoachNever == nil {
			a.state.Settings.CoachNever = never
		}
		a.state.normalize()
		if a.state.Settings.SharedDir != "" {
			a.state.Settings.Checklist["sharedDir"] = true
		}
		a.save()
		return okJSON(map[string]interface{}{"state": a.state})

	case "setRole":
		a.mu.Lock()
		defer a.mu.Unlock()
		role := getStr("role")
		if role != "sender" && role != "receiver" {
			return errJSON("角色只能是 sender（舊電腦送出）或 receiver（新電腦接收）。")
		}
		a.state.Settings.Role = role
		a.state.Settings.Checklist["role"] = true
		a.save()
		return okJSON(map[string]interface{}{"state": a.state})

	case "planFromTemplate":
		a.mu.Lock()
		defer a.mu.Unlock()
		p := templatePlan(getStr("template"), homeDir())
		// 優先順序排到現有同級之後
		for _, ex := range a.state.Plans {
			if ex.Priority >= p.Priority {
				p.Priority = ex.Priority + 1
			}
		}
		if p.Frequency != "manual" {
			p.NextDue = nextDue(p.Frequency, time.Now())
		}
		a.state.Plans = append(a.state.Plans, p)
		a.state.Settings.Checklist["plan"] = true
		a.state.addHistory("plan", "建立計畫："+p.Name)
		a.save()
		return okJSON(map[string]interface{}{"state": a.state, "plan": p})

	case "planUpsert":
		var wrap struct {
			Plan Plan `json:"plan"`
		}
		if err := json.Unmarshal([]byte(argsJSON), &wrap); err != nil {
			return errJSON("計畫格式錯誤：%v", err)
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		p := wrap.Plan
		if strings.TrimSpace(p.Name) == "" {
			return errJSON("計畫名稱不能空白。")
		}
		if p.Template == "vault" {
			p.Encrypt = true
		}
		if p.ID == "" {
			p.ID = newID("plan")
			p.Priority = len(a.state.Plans)
			a.state.Plans = append(a.state.Plans, p)
		} else if ex := a.state.planByID(p.ID); ex != nil {
			p.Priority = ex.Priority
			p.LastRunAt, p.LastStatus = ex.LastRunAt, ex.LastStatus
			*ex = p
		} else {
			a.state.Plans = append(a.state.Plans, p)
		}
		if p.Frequency != "manual" && p.NextDue == "" {
			if ex := a.state.planByID(p.ID); ex != nil {
				ex.NextDue = nextDue(p.Frequency, time.Now())
			}
		}
		a.state.Settings.Checklist["plan"] = true
		a.save()
		return okJSON(map[string]interface{}{"state": a.state})

	case "planDelete":
		a.mu.Lock()
		defer a.mu.Unlock()
		id := getStr("id")
		var kept []Plan
		for _, p := range a.state.Plans {
			if p.ID != id {
				kept = append(kept, p)
			}
		}
		a.state.Plans = kept
		a.save()
		return okJSON(map[string]interface{}{"state": a.state})

	case "planMove":
		a.mu.Lock()
		defer a.mu.Unlock()
		id, dir := getStr("id"), getInt("dir")
		sort.SliceStable(a.state.Plans, func(i, j int) bool { return a.state.Plans[i].Priority < a.state.Plans[j].Priority })
		for i := range a.state.Plans {
			if a.state.Plans[i].ID == id {
				j := i + dir
				if j >= 0 && j < len(a.state.Plans) {
					a.state.Plans[i], a.state.Plans[j] = a.state.Plans[j], a.state.Plans[i]
				}
				break
			}
		}
		for i := range a.state.Plans {
			a.state.Plans[i].Priority = i
		}
		a.save()
		return okJSON(map[string]interface{}{"state": a.state})

	case "quickSetupPreview":
		a.mu.Lock()
		preview := quickSetupPreview(a.state, homeDir())
		a.mu.Unlock()
		return okJSON(map[string]interface{}{"preview": preview})

	case "quickSetupApply":
		a.mu.Lock()
		defer a.mu.Unlock()
		created, skipped := applyQuickSetup(a.state, homeDir())
		a.save()
		if created == nil {
			created = []Plan{}
		}
		if skipped == nil {
			skipped = []string{}
		}
		return okJSON(map[string]interface{}{
			"state": a.state, "created": created, "skipped": skipped,
			"preview": quickSetupPreview(a.state, homeDir()),
		})

	case "scanRadar":
		jobID := a.jobs.start("scan", func(ctl *jobCtl) (interface{}, error) {
			res, err := scanRadar(homeDir(), ctl)
			if err != nil {
				return nil, err
			}
			a.mu.Lock()
			a.state.LastScan = &res.Summary
			a.state.Settings.Checklist["scan"] = true
			a.state.addHistory("scan", fmt.Sprintf("散落偵測雷達：%d 檔、%.1f MB，敏感 %d、讀不到 %d", res.TotalFiles, float64(res.TotalSize)/1024/1024, len(res.Sensitive), len(res.Unreadable)))
			a.save()
			a.mu.Unlock()
			return res, nil
		})
		return okJSON(map[string]interface{}{"jobId": jobID})

	case "planWaves":
		a.mu.Lock()
		plan := a.state.planByID(getStr("planId"))
		if plan == nil {
			a.mu.Unlock()
			return errJSON("找不到這個計畫。")
		}
		planCopy := *plan
		usable := a.state.Settings.usableBytes()
		a.mu.Unlock()
		cands, omitted, _ := collectFiles(planCopy.Sources, planCopy.Excludes, nil)
		cands = scoreCandidates(cands, usable, time.Now())
		type waveOut struct {
			Wave      int             `json:"wave"`
			Label     string          `json:"label"`
			FileCount int             `json:"fileCount"`
			TotalSize int64           `json:"totalSize"`
			Files     []FileCandidate `json:"files"`
		}
		labels := []string{"Wave 0 必救（先塞滿第一船）", "Wave 1 工作", "Wave 2 大檔"}
		waves := []waveOut{{Wave: 0, Label: labels[0], Files: []FileCandidate{}}, {Wave: 1, Label: labels[1], Files: []FileCandidate{}}, {Wave: 2, Label: labels[2], Files: []FileCandidate{}}}
		var total int64
		for _, c := range cands {
			w := &waves[c.Wave]
			w.FileCount++
			w.TotalSize += c.Size
			total += c.Size
			if len(w.Files) < 50 {
				w.Files = append(w.Files, c)
			}
		}
		return okJSON(map[string]interface{}{"waves": waves, "omitted": omitted, "totalSize": total})

	case "packPlan":
		planID, password, rescue := getStr("planId"), getStr("password"), getBool("rescueOnly")
		jobID := a.jobs.start("pack", func(ctl *jobCtl) (interface{}, error) {
			a.mu.Lock()
			plan := a.state.planByID(planID)
			if plan == nil {
				a.mu.Unlock()
				return nil, fmt.Errorf("找不到這個計畫，請重新整理。")
			}
			a.mu.Unlock()
			// 打包期間不持有全域鎖（UI 可輪詢），逐包存檔
			res, err := packPlan(a.state, plan, password, rescue, ctl, func() {
				a.mu.Lock()
				a.save()
				a.mu.Unlock()
			})
			a.mu.Lock()
			if err == nil {
				a.state.Settings.Checklist["packed"] = true
				rebuildShips(a.state)
			}
			a.save()
			a.mu.Unlock()
			return res, err
		})
		return okJSON(map[string]interface{}{"jobId": jobID})

	case "packAll":
		password := getStr("password")
		jobID := a.jobs.start("packAll", func(ctl *jobCtl) (interface{}, error) {
			var results []*packResult
			a.mu.Lock()
			plans := append([]Plan{}, a.state.Plans...)
			a.mu.Unlock()
			sort.SliceStable(plans, func(i, j int) bool { return plans[i].Priority < plans[j].Priority })
			for _, pc := range plans {
				if !pc.Enabled {
					continue
				}
				a.mu.Lock()
				plan := a.state.planByID(pc.ID)
				a.mu.Unlock()
				if plan == nil {
					continue
				}
				res, err := packPlan(a.state, plan, password, false, ctl, func() {
					a.mu.Lock()
					a.save()
					a.mu.Unlock()
				})
				if err != nil {
					return results, fmt.Errorf("計畫「%s」打包失敗：%v", pc.Name, err)
				}
				results = append(results, res)
			}
			a.mu.Lock()
			a.state.Settings.Checklist["packed"] = true
			rebuildShips(a.state)
			a.save()
			a.mu.Unlock()
			return results, nil
		})
		return okJSON(map[string]interface{}{"jobId": jobID})

	case "shipsRebuild":
		a.mu.Lock()
		defer a.mu.Unlock()
		rebuildShips(a.state)
		a.save()
		return okJSON(map[string]interface{}{"state": a.state})

	case "shipLoad", "shipLoadNext":
		shipID := getStr("shipId")
		jobID := a.jobs.start("shipLoad", func(ctl *jobCtl) (interface{}, error) {
			a.mu.Lock()
			if shipID == "" {
				rebuildShips(a.state)
				for _, s := range a.state.Ships {
					if s.Status == "queued" {
						shipID = s.ID
						break
					}
				}
			}
			a.mu.Unlock()
			if shipID == "" {
				return nil, fmt.Errorf("沒有待裝的船。請先打包計畫，再重新排船。")
			}
			res, err := loadShip(a.state, shipID, ctl)
			a.mu.Lock()
			a.save()
			a.mu.Unlock()
			return res, err
		})
		return okJSON(map[string]interface{}{"jobId": jobID})

	case "shipCheckAck":
		a.mu.Lock()
		defer a.mu.Unlock()
		acked, err := checkAck(a.state)
		if err != nil {
			return errJSON("%v", err)
		}
		a.save()
		return okJSON(map[string]interface{}{"state": a.state, "acked": acked})

	case "shipCleanup":
		a.mu.Lock()
		defer a.mu.Unlock()
		if err := cleanupShip(a.state, getStr("shipId")); err != nil {
			return errJSON("%v", err)
		}
		a.save()
		return okJSON(map[string]interface{}{"state": a.state})

	case "recvScan":
		shared := getStr("sharedDir")
		if shared == "" {
			a.mu.Lock()
			shared = a.state.Settings.SharedDir
			a.mu.Unlock()
		}
		ships, err := recvScan(shared)
		if err != nil {
			return errJSON("%v", err)
		}
		return okJSON(map[string]interface{}{"ships": ships})

	case "recvPreview":
		files, warnings, err := recvPreview(getStr("shipPath"), getStr("password"), getStr("restoreRoot"))
		if err != nil {
			return errJSON("%v", err)
		}
		return okJSON(map[string]interface{}{"files": files, "warnings": warnings})

	case "recvRestore":
		shipPath, password, root, overwrite := getStr("shipPath"), getStr("password"), getStr("restoreRoot"), getBool("overwriteNewer")
		jobID := a.jobs.start("restore", func(ctl *jobCtl) (interface{}, error) {
			res, err := recvRestore(a.state, shipPath, password, root, overwrite, ctl)
			a.mu.Lock()
			a.save()
			a.mu.Unlock()
			return res, err
		})
		return okJSON(map[string]interface{}{"jobId": jobID})

	case "verifyDrill":
		password := getStr("password")
		jobID := a.jobs.start("drill", func(ctl *jobCtl) (interface{}, error) {
			res, err := verifyDrill(a.state, password, ctl)
			a.mu.Lock()
			a.save()
			a.mu.Unlock()
			return res, err
		})
		return okJSON(map[string]interface{}{"jobId": jobID})

	case "evictionPreview":
		a.mu.Lock()
		defer a.mu.Unlock()
		cands, total, capBytes := evictionPreview(a.state, getStr("planId"))
		return okJSON(map[string]interface{}{"candidates": cands, "totalSize": total, "capBytes": capBytes})

	case "evictionApply":
		var wrap struct {
			PackIDs []string `json:"packIds"`
		}
		_ = json.Unmarshal([]byte(argsJSON), &wrap)
		a.mu.Lock()
		defer a.mu.Unlock()
		evictionApply(a.state, wrap.PackIDs)
		a.save()
		return okJSON(map[string]interface{}{"state": a.state})

	case "exportConfig":
		a.mu.Lock()
		defer a.mu.Unlock()
		export := map[string]interface{}{
			"app": "FerryStack", "version": version, "exportedAt": time.Now().Format(time.RFC3339),
			"settings": a.state.Settings, "plans": a.state.Plans,
			"note": "不含任何密碼。加密包密碼需另外保管。",
		}
		b, _ := json.MarshalIndent(export, "", "  ")
		_ = os.MkdirAll(exportsDir(), 0o755)
		path := filepath.Join(exportsDir(), "ferrystack-config-"+time.Now().Format("20060102-150405")+".json")
		_ = os.WriteFile(path, b, 0o644)
		return okJSON(map[string]interface{}{"path": path, "content": string(b)})

	case "importConfig":
		var imp struct {
			Settings Settings `json:"settings"`
			Plans    []Plan   `json:"plans"`
		}
		if err := json.Unmarshal([]byte(getStr("content")), &imp); err != nil {
			return errJSON("匯入內容不是有效的渡棧設定 JSON：%v。請貼上 exportConfig 匯出的完整內容。", err)
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		seen, never := a.state.Settings.CoachSeen, a.state.Settings.CoachNever
		a.state.Settings = imp.Settings
		a.state.Settings.CoachSeen, a.state.Settings.CoachNever = seen, never
		if len(imp.Plans) > 0 {
			a.state.Plans = imp.Plans
		}
		a.state.normalize()
		a.state.addHistory("import", "匯入設定與計畫")
		a.save()
		return okJSON(map[string]interface{}{"state": a.state})

	case "exportManifest":
		a.mu.Lock()
		defer a.mu.Unlock()
		planID := getStr("planId")
		type packOut struct {
			PackRecord
			Entries []ManifestEntry `json:"entries,omitempty"`
		}
		var out []packOut
		for _, p := range a.state.Packs {
			if planID != "" && p.PlanID != planID {
				continue
			}
			po := packOut{PackRecord: p}
			po.Entries = a.state.LastManifest[p.PlanID]
			out = append(out, po)
		}
		export := map[string]interface{}{
			"app": "FerryStack 備份清單", "exportedAt": time.Now().Format(time.RFC3339),
			"packs": out, "ships": a.state.Ships,
			"note": "每檔 hash 與船次對照；加密包 manifest 在包內，匯出清單不含密碼。",
		}
		b, _ := json.MarshalIndent(export, "", "  ")
		_ = os.MkdirAll(exportsDir(), 0o755)
		path := filepath.Join(exportsDir(), "ferrystack-manifest-"+time.Now().Format("20060102-150405")+".json")
		_ = os.WriteFile(path, b, 0o644)
		return okJSON(map[string]interface{}{"path": path, "content": string(b)})

	case "coachCheck":
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.coachShownSess {
			return okJSON(map[string]interface{}{"tip": nil})
		}
		pct, charging, known := batteryStatus()
		free := int64(-1)
		if a.state.Settings.SharedDir != "" {
			free = freeSpaceMB(a.state.Settings.SharedDir)
		}
		event := getStr("event")
		var detectedMissing []string
		if event == "scanDone" {
			for _, d := range detectedMissingFromPlans(a.state, homeDir()) {
				detectedMissing = append(detectedMissing, d.Label)
			}
		}
		largeRatio := -1.0
		if raw, ok := args["largeRatio"]; ok {
			_ = json.Unmarshal(raw, &largeRatio)
		}
		tip := evaluateCoach(a.state, coachContext{
			Event: event, SharedFreeMB: free,
			BatteryKnown: known, BatteryPct: pct, Charging: charging, Now: time.Now(),
			PlanName: getStr("planName"), SourceCount: getInt("sourceCount"),
			ManualPathAdds: getInt("manualPathAdds"), LargeRatio: largeRatio,
			DetectedMissing: detectedMissing,
		})
		if tip != nil && a.coachLater[tip.ID] {
			tip = nil
		}
		if tip != nil {
			a.coachShownSess = true
		}
		return okJSON(map[string]interface{}{"tip": tip})

	case "coachFeedback":
		a.mu.Lock()
		defer a.mu.Unlock()
		id, action := getStr("tipId"), getStr("action")
		switch action {
		case "never":
			a.state.Settings.CoachNever[id] = true
		case "later":
			a.coachLater[id] = true
		case "try", "done":
			a.state.Settings.CoachSeen[id]++
		}
		a.save()
		return okJSON(map[string]interface{}{})

	case "helpSearch":
		return okJSON(map[string]interface{}{"results": helpSearch(getStr("query"))})

	case "pickFolder":
		path := pickFolder(getStr("title"))
		return okJSON(map[string]interface{}{"path": path})

	case "pickFiles":
		paths := pickFiles(getStr("title"))
		if paths == nil {
			paths = []string{}
		}
		return okJSON(map[string]interface{}{"paths": paths})

	case "takeDroppedPaths":
		paths := takeDroppedPaths()
		if paths == nil {
			paths = []string{}
		}
		return okJSON(map[string]interface{}{"paths": paths})

	case "detectSources":
		// kind: chrome | edge | quickaccess | all
		found := detectedPaths(homeDir(), getStr("kind"))
		if found == nil {
			found = []DetectedSource{}
		}
		return okJSON(map[string]interface{}{"sources": found})

	case "statPaths":
		var wrap struct {
			Paths []string `json:"paths"`
		}
		_ = json.Unmarshal([]byte(argsJSON), &wrap)
		type statEntry struct {
			Path   string `json:"path"`
			Exists bool   `json:"exists"`
			IsDir  bool   `json:"isDir"`
		}
		entries := []statEntry{}
		for _, p := range wrap.Paths {
			e := statEntry{Path: p}
			if info, err := os.Stat(p); err == nil {
				e.Exists = true
				e.IsDir = info.IsDir()
			}
			entries = append(entries, e)
		}
		return okJSON(map[string]interface{}{"entries": entries})

	case "openPath":
		if err := openPath(getStr("path")); err != nil {
			return errJSON("開啟失敗：%v", err)
		}
		return okJSON(map[string]interface{}{})

	case "jobStatus":
		j := a.jobs.get(getStr("id"))
		if j == nil {
			return errJSON("找不到這個工作（程式可能重開過）。已完成的部分都保留著，重新執行會續跑。")
		}
		return okJSON(map[string]interface{}{"job": j.snapshot()})

	case "jobCancel":
		if j := a.jobs.get(getStr("id")); j != nil {
			j.ctl.cancelled.Store(true)
		}
		return okJSON(map[string]interface{}{})

	case "jobPause":
		if j := a.jobs.get(getStr("id")); j != nil {
			j.ctl.paused.Store(getBool("paused"))
		}
		return okJSON(map[string]interface{}{})
	}
	return errJSON("未知的方法 %s", method)
}
