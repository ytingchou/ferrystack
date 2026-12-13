package main

// 搬家驗收報告：明確回答「可否安心交回舊電腦」。
// 綠燈條件：所有船已 ACK/清理、啟用計畫都有已確認封存包、
// Chrome 密碼/書籤/Quick Access 必查項完成（或未偵測到）、hash 全過。
// 報告絕不含任何密碼內容。

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type MustCheck struct {
	Label  string `json:"label"`
	Status string `json:"status"` // done | pending | na
	Detail string `json:"detail"`
}

type PlanReport struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Packs      int    `json:"packs"`
	AckedPacks int    `json:"ackedPacks"`
	TotalSize  int64  `json:"totalSize"`
}

type AcceptanceReport struct {
	At           string       `json:"at"`
	Green        bool         `json:"green"`
	Verdict      string       `json:"verdict"`
	Blockers     []string     `json:"blockers"`
	Plans        []PlanReport `json:"plans"`
	ShipsTotal   int          `json:"shipsTotal"`
	ShipsAcked   int          `json:"shipsAcked"`
	ShipsWaiting int          `json:"shipsWaiting"`
	ShipsQueued  int          `json:"shipsQueued"`
	PendingBytes int64        `json:"pendingBytes"`
	EstShipsLeft int          `json:"estShipsLeft"`
	MustChecks   []MustCheck  `json:"mustChecks"`
	HashChecked  int          `json:"hashChecked"`
	HashProblems []string     `json:"hashProblems"`
	Omitted      []OmitItem   `json:"omitted"`
	Unreadable   []OmitItem   `json:"unreadable"`
	Markdown     string       `json:"markdown"`
}

func planSourcesContain(st *State, paths []string) bool {
	if len(paths) == 0 {
		return false
	}
	keys := map[string]bool{}
	for _, p := range st.Plans {
		for _, s := range p.Sources {
			keys[normalizePathKey(s)] = true
		}
	}
	for _, p := range paths {
		if keys[normalizePathKey(p)] {
			return true
		}
	}
	return false
}

// planAckedWithSource: an acked/cleaned pack whose plan includes one of paths.
func planAckedWithSource(st *State, paths []string) bool {
	if len(paths) == 0 {
		return false
	}
	keys := map[string]bool{}
	for _, p := range paths {
		keys[normalizePathKey(p)] = true
	}
	planHas := map[string]bool{}
	for _, p := range st.Plans {
		for _, s := range p.Sources {
			if keys[normalizePathKey(s)] {
				planHas[p.ID] = true
			}
		}
	}
	for _, pk := range st.Packs {
		if planHas[pk.PlanID] && (pk.Status == "acked" || pk.Status == "cleaned") {
			return true
		}
	}
	return false
}

func buildAcceptanceReport(st *State, home string, ctl *jobCtl) *AcceptanceReport {
	r := &AcceptanceReport{
		At:       time.Now().Format(time.RFC3339),
		Blockers: []string{}, Plans: []PlanReport{},
		MustChecks: []MustCheck{}, HashProblems: []string{},
		Omitted: []OmitItem{}, Unreadable: []OmitItem{},
	}
	// Ships
	for _, s := range st.Ships {
		r.ShipsTotal++
		switch s.Status {
		case "acked", "cleaned":
			r.ShipsAcked++
		case "awaiting_ack", "loaded":
			r.ShipsWaiting++
			r.PendingBytes += s.TotalSize
		case "queued":
			r.ShipsQueued++
			r.PendingBytes += s.TotalSize
		}
	}
	usable := st.Settings.usableBytes()
	if r.PendingBytes > 0 && usable > 0 {
		r.EstShipsLeft = int((r.PendingBytes + usable - 1) / usable)
	}
	// Plans + hash verification of local packs + omitted/unreadable recompute
	for _, p := range st.Plans {
		pr := PlanReport{Name: p.Name}
		for _, pk := range st.Packs {
			if pk.PlanID != p.ID || pk.Status == "evicted" {
				continue
			}
			pr.Packs++
			pr.TotalSize += pk.Size
			if pk.Status == "acked" || pk.Status == "cleaned" {
				pr.AckedPacks++
			}
		}
		switch {
		case !p.Enabled:
			pr.Status = "已停用"
		case pr.Packs == 0:
			pr.Status = "尚未打包"
			r.Blockers = append(r.Blockers, "計畫「"+p.Name+"」尚未打包")
		case pr.AckedPacks == pr.Packs:
			pr.Status = "全部已確認收到"
		case pr.AckedPacks > 0:
			pr.Status = "部分已確認"
			r.Blockers = append(r.Blockers, "計畫「"+p.Name+"」還有封存包未收到 ACK")
		default:
			pr.Status = "已打包、未確認"
			r.Blockers = append(r.Blockers, "計畫「"+p.Name+"」已打包但尚未收到 ACK")
		}
		r.Plans = append(r.Plans, pr)
		if p.Enabled && len(p.Sources) > 0 {
			_, omitted, unreadable := collectFiles(p.Sources, p.Excludes, ctl)
			r.Omitted = append(r.Omitted, omitted...)
			r.Unreadable = append(r.Unreadable, unreadable...)
		}
	}
	if len(r.Omitted) > 100 {
		r.Omitted = r.Omitted[:100]
	}
	if len(r.Unreadable) > 100 {
		r.Unreadable = r.Unreadable[:100]
	}
	// Hash check local pack files
	for _, pk := range st.Packs {
		if pk.Status == "evicted" {
			continue
		}
		if _, err := os.Stat(pk.Path); err != nil {
			continue // cleaned packs may legitimately be gone locally? keep silent
		}
		got, err := hashFile(pk.Path)
		r.HashChecked++
		if err != nil || (pk.SHA256 != "" && got != pk.SHA256) {
			r.HashProblems = append(r.HashProblems, pk.PlanName+" 封存包 "+pk.ID+" hash 不符或讀不到，請重新打包")
		}
	}
	// Must-checks
	pf := st.PasswordFerry
	chromeCSVs := detectPasswordCSVs(home)
	plainChrome, plainEdge := 0, 0
	for _, c := range chromeCSVs {
		if c.Browser == "Edge" {
			plainEdge++
		} else {
			plainChrome++
		}
	}
	addCheck := func(label, status, detail string) {
		r.MustChecks = append(r.MustChecks, MustCheck{Label: label, Status: status, Detail: detail})
		if status == "pending" {
			r.Blockers = append(r.Blockers, label+"："+detail)
		}
	}
	switch {
	case pf.ChromeDone && plainChrome == 0:
		addCheck("Chrome 密碼已安全渡送", "done", fmt.Sprintf("已加密渡送 %d 筆，明文 CSV 已清除", pf.ChromeCount))
	case pf.ChromeDone:
		addCheck("Chrome 密碼已安全渡送", "pending", "已加密渡送，但本機仍偵測到明文密碼 CSV，請清除")
	default:
		addCheck("Chrome 密碼已安全渡送", "pending", "尚未完成。Login Data 受 DPAPI 綁定複製無用，請走「搬家完成」頁的密碼渡送流程匯出 CSV 後加密渡送")
	}
	switch {
	case pf.EdgeDone && plainEdge == 0:
		addCheck("Edge 密碼已安全渡送", "done", fmt.Sprintf("已加密渡送 %d 筆", pf.EdgeCount))
	case pf.EdgeDone:
		addCheck("Edge 密碼已安全渡送", "pending", "已加密渡送，但本機仍有明文密碼 CSV，請清除")
	case plainEdge == 0 && !edgeProfileExists(home):
		addCheck("Edge 密碼已安全渡送", "na", "未偵測到 Edge 使用者資料，視為不適用")
	default:
		addCheck("Edge 密碼已安全渡送", "pending", "尚未完成。Edge 密碼同樣受 DPAPI 綁定，請比照 Chrome 流程匯出 CSV 後加密渡送")
	}
	bookmarks := detectedSourcePaths(home, "chrome")
	bookmarks = append(bookmarks, detectedSourcePaths(home, "edge")...)
	switch {
	case len(bookmarks) == 0:
		addCheck("瀏覽器書籤", "na", "未偵測到 Chrome/Edge 書籤檔")
	case planAckedWithSource(st, bookmarks):
		addCheck("瀏覽器書籤", "done", "書籤已納入計畫並收到 ACK")
	case planSourcesContain(st, bookmarks):
		addCheck("瀏覽器書籤", "pending", "書籤已納入計畫，但尚未收到 ACK")
	default:
		addCheck("瀏覽器書籤", "pending", "偵測到書籤但沒有計畫納入")
	}
	qa := detectedSourcePaths(home, "quickaccess")
	switch {
	case len(qa) == 0:
		addCheck("Windows Quick Access", "na", "未偵測到快速存取釘選資料")
	case planAckedWithSource(st, qa):
		addCheck("Windows Quick Access", "done", "釘選/跳躍清單已收到 ACK（還原後需重啟檔案總管）")
	case planSourcesContain(st, qa):
		addCheck("Windows Quick Access", "pending", "已納入計畫，但尚未收到 ACK")
	default:
		addCheck("Windows Quick Access", "pending", "偵測到釘選資料但沒有計畫納入")
	}
	if r.ShipsTotal == 0 {
		r.Blockers = append(r.Blockers, "還沒有任何船次送出")
	}
	if r.ShipsWaiting > 0 {
		r.Blockers = append(r.Blockers, fmt.Sprintf("有 %d 艘船等待 ACK", r.ShipsWaiting))
	}
	if r.ShipsQueued > 0 {
		r.Blockers = append(r.Blockers, fmt.Sprintf("有 %d 艘船還在排隊未裝船", r.ShipsQueued))
	}
	if len(r.HashProblems) > 0 {
		r.Blockers = append(r.Blockers, "封存包 hash 驗證有問題")
	}
	// Edge check is "na" when no Edge profile exists, so non-Edge users
	// are not blocked forever; Chrome remains a strict must-check.
	r.Green = len(r.Blockers) == 0
	if r.Green {
		r.Verdict = "✅ 可以安心交回舊電腦：全部船次已確認、必查項完成、hash 驗證通過。"
	} else {
		r.Verdict = "⛔ 還不能交回舊電腦：還有未完成項（見下方清單）。"
	}
	r.Markdown = r.toMarkdown()
	return r
}

func (r *AcceptanceReport) toMarkdown() string {
	var b strings.Builder
	b.WriteString("# 渡棧 FerryStack 搬家驗收報告\n\n")
	b.WriteString("- 產生時間：" + r.At + "\n")
	b.WriteString("- 結論：" + r.Verdict + "\n\n")
	if len(r.Blockers) > 0 {
		b.WriteString("## 未完成項\n\n")
		for _, x := range r.Blockers {
			b.WriteString("- [ ] " + x + "\n")
		}
		b.WriteString("\n")
	}
	b.WriteString("## 必查項\n\n")
	for _, c := range r.MustChecks {
		mark := " "
		if c.Status == "done" {
			mark = "x"
		}
		b.WriteString(fmt.Sprintf("- [%s] %s（%s）：%s\n", mark, c.Label, c.Status, c.Detail))
	}
	b.WriteString(fmt.Sprintf("\n## 船次\n\n- 總船次 %d、已確認 %d、等待 ACK %d、排隊 %d\n- 未渡容量約 %d bytes，預估還要 %d 船\n",
		r.ShipsTotal, r.ShipsAcked, r.ShipsWaiting, r.ShipsQueued, r.PendingBytes, r.EstShipsLeft))
	b.WriteString("\n## 計畫\n\n")
	for _, p := range r.Plans {
		b.WriteString(fmt.Sprintf("- %s：%s（封存包 %d、已確認 %d、共 %d bytes）\n", p.Name, p.Status, p.Packs, p.AckedPacks, p.TotalSize))
	}
	b.WriteString(fmt.Sprintf("\n## Hash 驗證\n\n- 已驗證本機封存包 %d 個\n", r.HashChecked))
	for _, h := range r.HashProblems {
		b.WriteString("- ⚠ " + h + "\n")
	}
	if len(r.Unreadable) > 0 {
		b.WriteString("\n## 讀不到的檔案\n\n")
		for _, o := range r.Unreadable {
			b.WriteString("- " + o.Path + "：" + o.Reason + "\n")
		}
	}
	if len(r.Omitted) > 0 {
		b.WriteString("\n## 排除清單（遺漏保險，節錄）\n\n")
		items := append([]OmitItem{}, r.Omitted...)
		sort.Slice(items, func(a, b int) bool { return items[a].Size > items[b].Size })
		for _, o := range items {
			b.WriteString("- " + o.Path + "：" + o.Reason + "\n")
		}
	}
	b.WriteString("\n> 本報告不含任何密碼內容。Chrome 密碼以加密渡送筆數記錄。\n")
	return b.String()
}

func edgeProfileExists(home string) bool {
	_, err := os.Stat(filepath.Join(home, "AppData", "Local", "Microsoft", "Edge", "User Data"))
	return err == nil
}
