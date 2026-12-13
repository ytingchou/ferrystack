package main

// 情境教練：不要開程式就廣播 tips。只在使用者卡住/出錯/用笨方法時，
// 依「剛剛發生的事」浮出提示卡，寫明因為你剛剛…，附現在試試/稍後/
// 不要再提醒；熟練（用過 3 次）不再提示、每 session 最多 1 則、可全關。

import (
	"strings"
	"time"
)

type CoachTip struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Body         string `json:"body"`
	Because      string `json:"because"`
	ActionLabel  string `json:"actionLabel"`
	ActionTarget string `json:"actionTarget"` // UI 頁面 id
}

type coachContext struct {
	Event        string
	SharedFreeMB int64 // -1 unknown
	BatteryKnown bool
	BatteryPct   int
	Charging     bool
	Now          time.Time
}

func evaluateCoach(st *State, ctx coachContext) *CoachTip {
	if !st.Settings.CoachEnabled {
		return nil
	}
	now := ctx.Now
	if now.IsZero() {
		now = time.Now()
	}
	var tips []CoachTip

	// 電池低且未充電 + 還沒打包救命包
	if st.Settings.Role == "sender" && ctx.BatteryKnown && !ctx.Charging && ctx.BatteryPct >= 0 && ctx.BatteryPct <= 30 {
		hasPacked := false
		for _, p := range st.Packs {
			if p.Status != "evicted" {
				hasPacked = true
			}
		}
		if !hasPacked {
			tips = append(tips, CoachTip{
				ID: "battery-rescue", Title: "電池快沒了，先救命包",
				Body:        "先按總覽的「救命模式」，只打包價值密度最高、能塞滿第一船的檔案（文件、未存檔備份、書籤），大檔之後再說。",
				Because:     "因為你的筆電電池低於 30% 且未充電，還沒有任何封存包。",
				ActionLabel: "去救命模式", ActionTarget: "overview",
			})
		}
	}
	// 敏感計畫未加密
	for _, p := range st.Plans {
		name := strings.ToLower(p.Name)
		if !p.Encrypt && (strings.Contains(name, "密碼") || strings.Contains(name, "憑證") || strings.Contains(name, "credential")) {
			tips = append(tips, CoachTip{
				ID: "sensitive-unencrypted", Title: "敏感計畫還沒加密",
				Body:        "「" + p.Name + "」聽起來含帳號密碼，但加密是關的。共用碟上任何人都能讀封存包，建議開啟 AES-256-GCM 加密再打包。",
				Because:     "因為你剛建立/修改了一個含憑證字樣的計畫，但沒有開加密。",
				ActionLabel: "去改計畫", ActionTarget: "plans",
			})
			break
		}
	}
	if st.LastScan != nil && st.LastScan.SensitiveCount > 0 {
		hasVault := false
		for _, p := range st.Plans {
			if p.Encrypt {
				hasVault = true
			}
		}
		if !hasVault {
			tips = append(tips, CoachTip{
				ID: "scan-sensitive", Title: "雷達掃到敏感檔",
				Body:        "掃描發現憑證/密碼類檔案。建議用「憑證保險箱」範本（強制加密）單獨打包，不要混在一般計畫裡明文上船。",
				Because:     "因為你剛跑完散落偵測雷達，掃到敏感檔案，而目前沒有任何加密計畫。",
				ActionLabel: "建憑證保險箱", ActionTarget: "plans",
			})
		}
	}
	// 共用碟將滿 / 未清 ACK
	waiting := 0
	var oldestWait time.Duration
	for _, s := range st.Ships {
		if s.Status == "awaiting_ack" {
			waiting++
			if t, err := time.Parse(time.RFC3339, s.LoadedAt); err == nil {
				if d := now.Sub(t); d > oldestWait {
					oldestWait = d
				}
			}
		}
	}
	if ctx.SharedFreeMB >= 0 && ctx.SharedFreeMB < int64(st.Settings.ShipCapacityMB) && waiting > 0 {
		tips = append(tips, CoachTip{
			ID: "shared-full-ack", Title: "共用碟快滿了，先清 ACK",
			Body:        "共用碟剩餘空間不足一船。先在新電腦還原並確認 ACK 已寫回，再回來清理已確認的船隻，騰出空間裝下一船。不要直接手動刪共用碟上的包。",
			Because:     "因為共用碟剩餘空間不足一船，而且還有船在等待 ACK。",
			ActionLabel: "檢查 ACK", ActionTarget: "overview",
		})
	}
	if oldestWait > 24*time.Hour {
		tips = append(tips, CoachTip{
			ID: "ack-waiting-long", Title: "有船等 ACK 超過一天",
			Body:        "船已裝到共用碟超過 24 小時還沒收到回執。確認新電腦已開渡棧切到「接收」、選同一個共用碟並完成還原；還原成功會自動寫 ACK。",
			Because:     "因為有一艘船等待 ACK 已超過一天。",
			ActionLabel: "看渡船佇列", ActionTarget: "overview",
		})
	}
	// 打包完但還沒裝船
	if ctx.Event == "packDone" {
		hasQueued := false
		for _, s := range st.Ships {
			if s.Status == "queued" {
				hasQueued = true
			}
		}
		packed := 0
		for _, p := range st.Packs {
			if p.Status == "packed" {
				packed++
			}
		}
		if packed > 0 && !hasQueued {
			tips = append(tips, CoachTip{
				ID: "pack-then-ship", Title: "打包好了，下一步裝船",
				Body:        "封存包已在 D 槽。按「重新排船」依計畫優先順序切成 280MB 船次，再「裝下一船」複製到共用碟（只複製少數大包，防毒掃描快很多）。",
				Because:     "因為你剛打包完成，但還沒有排船/裝船。",
				ActionLabel: "去渡船艙", ActionTarget: "overview",
			})
		}
	}
	// 小檔過多
	if st.LastScan != nil && st.LastScan.SmallFiles > 5000 {
		tips = append(tips, CoachTip{
			ID: "many-small-files", Title: "小檔非常多，別直接複製資料夾",
			Body:        "雷達掃到大量小檔案。直接用檔案總管複製會讓防毒逐檔掃描、慢到懷疑人生。用渡棧打包成單一封存包再裝船，共用碟上只出現少數大檔。",
			Because:     "因為你剛掃描完，發現小檔案數量超過 5000 個。",
			ActionLabel: "去打包", ActionTarget: "plans",
		})
	}
	// 重複大檔
	if st.LastScan != nil && st.LastScan.DupWasteBytes > 100*1024*1024 {
		tips = append(tips, CoachTip{
			ID: "dup-large", Title: "重複大檔佔了很多船位",
			Body:        "雷達發現重複內容佔用超過 100MB。渡棧打包會自動去重（相同內容只存一份），不用自己先刪檔；但來源重複檔可考慮之後整理。",
			Because:     "因為你剛掃描完，發現重複大檔浪費不少空間。",
			ActionLabel: "看雷達結果", ActionTarget: "radar",
		})
	}
	// 計畫超空間上限
	for _, p := range st.Plans {
		if p.CapGB <= 0 {
			continue
		}
		var total int64
		for _, pk := range st.Packs {
			if pk.PlanID == p.ID && pk.Status != "evicted" {
				total += pk.Size
			}
		}
		if total > int64(p.CapGB*1024*1024*1024) {
			tips = append(tips, CoachTip{
				ID: "plan-over-cap", Title: "計畫超過空間上限",
				Body:        "「" + p.Name + "」的封存包已超過你設的上限。在計畫上按「空間淘汰預覽」，先看會淘汰哪些舊版本再確認；渡棧絕不刪來源檔。",
				Because:     "因為這個計畫的封存包總量剛超過你設定的空間上限。",
				ActionLabel: "去計畫", ActionTarget: "plans",
			})
			break
		}
	}
	// 裝船後提醒 ACK 流程（只在剛裝船時）
	if ctx.Event == "shipLoaded" && waiting > 0 {
		tips = append(tips, CoachTip{
			ID: "ship-loaded-ack", Title: "船已出發，等新電腦 ACK",
			Body:        "到新電腦開渡棧切「新電腦接收」，掃描共用碟還原；還原成功會自動寫 ACK 回執。回舊電腦按「檢查 ACK」，確認後才能清理共用碟裝下一船。",
			Because:     "因為你剛裝好一船到共用碟。",
			ActionLabel: "看渡船佇列", ActionTarget: "overview",
		})
	}

	for _, t := range tips {
		if st.Settings.CoachNever[t.ID] {
			continue
		}
		if st.Settings.CoachSeen[t.ID] >= 3 {
			continue // 熟練了，不再提示
		}
		tip := t
		return &tip
	}
	return nil
}

// --- F1 我卡住了 ---

type HelpResult struct {
	Title  string `json:"title"`
	Body   string `json:"body"`
	Target string `json:"target"`
}

var helpIntents = []struct {
	Keywords []string
	Result   HelpResult
}{
	{[]string{"共用碟滿", "空間不夠", "滿了", "裝不下"}, HelpResult{"共用碟滿了怎麼辦", "先確認新電腦已還原並寫 ACK，回舊電腦按「檢查 ACK」→「清理已確認船隻」騰出空間。不要手動刪共用碟上的封存包，ACK 前刪掉資料就沒了。船容量/緩衝可在設定調整。", "overview"}},
	{[]string{"密碼放哪", "密碼忘記", "加密密碼", "密碼"}, HelpResult{"加密密碼放哪裡", "密碼只在打包/還原當下輸入，渡棧不保存、不進匯出檔。請把密碼記在密碼管理器或紙上；忘記密碼將無法還原加密包（憑證保險箱強制加密）。", "plans"}},
	{[]string{"怎麼還原", "還原", "接收", "新電腦"}, HelpResult{"在新電腦還原", "新電腦開渡棧切「新電腦接收」→ 選共用碟 → 掃描船隻 → 選還原根目錄 → 看還原地圖預覽（較新檔預設不覆寫）→ 開始還原。成功後自動寫 ACK 回共用碟。", "receive"}},
	{[]string{"ack", "回執", "清理", "下一船"}, HelpResult{"ACK 握手是什麼", "新電腦還原成功後在共用碟寫 ACK 回執；舊電腦按「檢查 ACK」讀到才標記送達，你確認後清理該船、裝下一船。未收到 ACK 前渡棧拒絕清理，保護資料。", "overview"}},
	{[]string{"太慢", "防毒", "複製很慢", "小檔"}, HelpResult{"複製為什麼慢", "防毒會逐檔掃描，千個小檔就慢。渡棧先在 D 槽打包成單一 .ferrypack，共用碟上只複製少數大包。防毒仍會掃封存包本身，這不是繞過防毒。", "plans"}},
	{[]string{"救命", "電池", "快沒電", "先救"}, HelpResult{"救命模式", "總覽按「救命模式」只打包價值密度最高、能塞滿第一船的檔案：文件、VSCode 未存檔、書籤、憑證。大檔與媒體之後再慢慢渡。", "overview"}},
	{[]string{"散落", "在哪", "找不到檔案", "雷達"}, HelpResult{"散落偵測雷達", "雷達掃桌面/文件/下載/圖片/影片、VSCode 未存檔、Chrome/Edge 所有 profile 書籤、Quick Access 釘選、D 槽專案區，列大小、大檔、重複、敏感與遺漏保險（什麼沒備份、為什麼）。", "radar"}},
	{[]string{"鎖定", "讀不到", "被占用", "unreadable"}, HelpResult{"檔案被鎖定讀不到", "檔案可能被程式開啟鎖定（如 Office、瀏覽器）。關閉該程式後重新打包；渡棧會把讀不到的檔案列在遺漏保險/未讀清單，不會默默跳過。", "radar"}},
	{[]string{"計畫", "頻率", "優先", "上限"}, HelpResult{"備份計畫怎麼設", "每個計畫可設多來源（選資料夾、選檔案多選、拖放、一鍵加入 Chrome/Edge 書籤與 Quick Access、手動路徑）、排除樣式、頻率（到期在開啟程式時提醒）、空間上限、保留版本、壓縮與加密；優先順序決定渡船先後，可上下移。Quick Access 還原後需重啟檔案總管。", "plans"}},
	{[]string{"書籤", "chrome", "edge", "快速存取", "quick access", "釘選"}, HelpResult{"書籤與 Quick Access 備份", "計畫編輯器按「＋ Chrome 書籤 / ＋ Edge 書籤 / ＋ Quick Access」一鍵加入偵測到的路徑（所有 profile，含 Bookmarks.bak），或用「瀏覽器與快速存取」範本。Quick Access 是二進位資料整包還原，還原後需重啟檔案總管；釘選指向不存在的路徑會失效。", "plans"}},
	{[]string{"驗證", "演習", "壞掉", "hash"}, HelpResult{"驗證演習", "一鍵檢查所有封存包可讀、每檔 hash 正確，並抽樣還原到暫存比對。搬移前後都建議跑一次，確認備份真的能還原。", "drill"}},
	{[]string{"匯出", "匯入", "換電腦設定"}, HelpResult{"匯出/匯入設定", "設定頁可匯出計畫與設定 JSON（不含密碼）與備份清單 manifest（備了什麼、每檔 hash、船次對照），新電腦可匯入。", "settings"}},
	{[]string{"d槽", "c槽", "暫存", "空間"}, HelpResult{"為什麼用 D 槽", "打包暫存、封存包與 WebView2 資料預設放 D:\\FerryStack，避免佔 C 槽；沒有 D 槽時退回 exe 旁 FerryStackData 並在畫面明示。", "settings"}},
}

func helpSearch(query string) []HelpResult {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		var all []HelpResult
		for _, h := range helpIntents {
			all = append(all, h.Result)
		}
		return all
	}
	var out []HelpResult
	for _, h := range helpIntents {
		for _, k := range h.Keywords {
			if strings.Contains(q, strings.ToLower(k)) || strings.Contains(strings.ToLower(k), q) {
				out = append(out, h.Result)
				break
			}
		}
		if strings.Contains(strings.ToLower(h.Result.Title+h.Result.Body), q) {
			found := false
			for _, o := range out {
				if o.Title == h.Result.Title {
					found = true
				}
			}
			if !found {
				out = append(out, h.Result)
			}
		}
	}
	if out == nil {
		out = []HelpResult{{Title: "找不到完全對應的說明", Body: "試試關鍵字：共用碟滿了、密碼放哪、怎麼還原、ACK、太慢、救命模式。或先跑散落偵測雷達看資料在哪。", Target: "radar"}}
	}
	return out
}
