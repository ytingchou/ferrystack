package main

// 情境教練：不要開程式就廣播 tips。只在使用者卡住/出錯/用笨方法時，
// 依「剛剛發生的事」浮出提示卡，寫明因為你剛剛…，附現在試試/稍後/
// 不要再提醒；熟練（用過 3 次）不再提示、每 session 最多 1 則、可全關。

import (
	"sort"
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
	// v0.1.2 event details supplied by the UI / api layer:
	PlanName        string   // plan being saved/packed, when relevant
	SourceCount     int      // sources on that plan (-1 = unknown)
	ManualPathAdds  int      // manual path entries this session
	LargeRatio      float64  // share of total size in Wave 2 (0..1), -1 unknown
	DetectedMissing []string // labels of bookmarks/Quick Access not in any plan
	// v0.2.0
	PasswordCSVCount int  // 明文密碼 CSV 偵測數（-1 unknown）
	SharedOnline     bool // 網路共用碟可用
	SharedKnown      bool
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

	// --- v0.1.2 事件情境：使用者剛做了什麼 / 卡在哪（優先於一般狀態提示）---
	switch ctx.Event {
	case "plansPageEmpty":
		if len(st.Plans) == 0 {
			tips = append(tips, CoachTip{
				ID: "no-plan-quick-setup", Title: "還沒有計畫？一鍵建立推薦備份",
				Body:        "不用從零想來源：按「⚡ 一鍵建立推薦備份」，渡棧會先預覽救命包（文件、VSCode 未存檔、書籤、Quick Access）與瀏覽器與快速存取計畫，你確認後才建立，不會偷偷打包。",
				Because:     "因為你剛打開備份計畫頁，但目前還沒有任何計畫。",
				ActionLabel: "⚡ 一鍵建立推薦備份", ActionTarget: "quickSetup",
			})
		}
	case "planSaveNoSources", "planPackNoSources":
		name := ctx.PlanName
		if name == "" {
			name = "這個計畫"
		}
		tips = append(tips, CoachTip{
			ID: "plan-no-sources", Title: "計畫還沒有來源",
			Body:        "「" + name + "」沒有任何來源，儲存/打包都會是空的。用「📁 選資料夾」「🗂 選檔案（可多選）」、直接拖放，或一鍵加入 Chrome 書籤 / Quick Access，最快。",
			Because:     "因為你剛想儲存或打包一個還沒有來源的計畫。",
			ActionLabel: "回到計畫編輯器加來源", ActionTarget: "plans",
		})
	case "shipLoadNoShared", "shipLoadFailed":
		if strings.TrimSpace(st.Settings.SharedDir) == "" {
			tips = append(tips, CoachTip{
				ID: "no-shared-dir", Title: "還沒設定共用碟，船沒地方停",
				Body:        "先選共用碟資料夾（那顆只有 300MB 的共用空間）。新舊電腦要選同一個位置，船隻停靠、ACK 回執都靠它。",
				Because:     "因為你剛想裝船，但共用碟還沒設定。",
				ActionLabel: "去設定共用碟", ActionTarget: "settings",
			})
		}
	case "scanDone":
		if len(ctx.DetectedMissing) > 0 {
			tips = append(tips, CoachTip{
				ID: "detected-not-in-plan", Title: "雷達找到書籤/快速存取，但計畫沒納入",
				Body:        "偵測到 " + strings.Join(ctx.DetectedMissing, "、") + "，但目前沒有計畫包含它們。按「⚡ 一鍵建立推薦備份」或在計畫編輯器一鍵加入，別讓書籤和釘選留在舊電腦。",
				Because:     "因為你剛跑完雷達，掃到書籤/Quick Access，但計畫還沒納入。",
				ActionLabel: "⚡ 一鍵建立推薦備份", ActionTarget: "quickSetup",
			})
		}
	case "manualPathRepeated":
		if ctx.ManualPathAdds >= 3 {
			tips = append(tips, CoachTip{
				ID: "manual-path-repeated", Title: "貼路徑貼累了？用選的或拖的",
				Body:        "你已經手動貼了好幾次路徑。其實可以按「🗂 選檔案（可多選）」一次框選多個檔案，或把檔案/資料夾直接拖進編輯器的拖放區，快很多也不怕打錯字。",
				Because:     "因為你剛連續手動輸入了多次路徑。",
				ActionLabel: "回到計畫編輯器", ActionTarget: "plans",
			})
		}
	case "wavesViewed":
		if ctx.LargeRatio >= 0.7 {
			tips = append(tips, CoachTip{
				ID: "large-files-dominate", Title: "來源幾乎都是大檔，先救命模式",
				Body:        "這個計畫的容量大多被大檔佔據，第一船很容易被影片/安裝檔塞滿。建議先按救命模式只打包 Wave 0（重要小檔），大檔排後面的船慢慢渡。",
				Because:     "因為你剛看完波次，這個計畫的大檔佔了七成以上容量。",
				ActionLabel: "去救命模式", ActionTarget: "overview",
			})
		}
	}

	// --- v0.2.0 事件情境 ---
	switch ctx.Event {
	case "passwordCsvDetected", "scanDone":
		if ctx.PasswordCSVCount > 0 && !st.PasswordFerry.ChromeDone {
			tips = append(tips, CoachTip{
				ID: "password-csv-plain", Title: "偵測到明文密碼 CSV，先加密渡送",
				Body:        "你的下載/桌面有瀏覽器密碼匯出 CSV，明文放在那裡很危險，也絕不能直接上共用碟。去「搬家完成」頁一鍵加密渡送，驗證後清除明文。提醒：Login Data 受 DPAPI 綁定，複製檔案到新電腦解不開，匯出 CSV 是正確作法。",
				Because:     "因為你剛掃描/開啟時，偵測到明文密碼匯出 CSV，而 Chrome 密碼尚未安全渡送。",
				ActionLabel: "去密碼安全渡送", ActionTarget: "moving",
			})
		}
	case "sharedOffline", "shipLoadFailed":
		if ctx.SharedKnown && !ctx.SharedOnline && st.Settings.SharedDir != "" {
			tips = append(tips, CoachTip{
				ID: "shared-offline", Title: "網路共用碟連不上，先等它恢復",
				Body:        "共用碟是網路磁碟，斷線時渡棧會暫停裝船/接收，恢復後可續傳，封存包有 hash 驗證、壞船會重送。確認網路/VPN 與磁碟機代號或 UNC 路徑，不要手動刪共用碟上的船。",
				Because:     "因為你剛操作時，網路共用碟路徑連不上。",
				ActionLabel: "看渡口狀態", ActionTarget: "overview",
			})
		}
	case "autoLoopWaiting":
		tips = append(tips, CoachTip{
			ID: "autoloop-waiting", Title: "自動迴圈等待中",
			Body:        "網路渡口自動迴圈會自己裝船、等 ACK、清理、裝下一船；新電腦還原仍要你確認。等待太久先確認新電腦已開渡棧接收、共用空間沒被佔滿。",
			Because:     "因為你剛查看自動迴圈，而它正在等待 ACK 或空間。",
			ActionLabel: "看渡船艙", ActionTarget: "overview",
		})
	case "acceptanceViewed":
		if !st.PasswordFerry.ChromeDone {
			tips = append(tips, CoachTip{
				ID: "acceptance-password", Title: "驗收前先完成 Chrome 密碼渡送",
				Body:        "搬家驗收的必查項包含 Chrome 密碼。DPAPI 讓 Login Data 複製無用，請走匯出 CSV → 加密渡送 → 新電腦匯入流程，驗收報告才會給綠燈。",
				Because:     "因為你剛看搬家驗收，而 Chrome 密碼尚未安全渡送。",
				ActionLabel: "去搬家完成頁", ActionTarget: "moving",
			})
		}
	}
	// 電池守護中（未插電或低電量）提示插電，不重複廣播靠 seen/never 機制
	if st.Settings.Role == "sender" && !st.Settings.BatteryGuardOff && ctx.BatteryKnown && (!ctx.Charging || ctx.BatteryPct < 40) && ctx.Event == "packDone" {
		tips = append(tips, CoachTip{
			ID: "battery-guard", Title: "電池守護中：大檔已暫停",
			Body:        "未接電源或電量偏低時，渡棧先送 Wave 0/1、暫停 Wave 2 大檔。插上電源即恢復正常；也可以在總覽關閉守護覆寫，但電池壞了請優先插電。",
			Because:     "因為你剛打包完成，而電池守護正在生效。",
			ActionLabel: "看電池狀態", ActionTarget: "overview",
		})
	}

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
				Because:     "因為你剛剛的電池狀態顯示低於 30% 且未充電，而且還沒有任何封存包。",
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
			Because:     "因為你剛剛的共用碟剩餘空間不足一船，而且還有船在等待 ACK。",
			ActionLabel: "檢查 ACK", ActionTarget: "overview",
		})
	}
	if oldestWait > 24*time.Hour {
		tips = append(tips, CoachTip{
			ID: "ack-waiting-long", Title: "有船等 ACK 超過一天",
			Body:        "船已裝到共用碟超過 24 小時還沒收到回執。確認新電腦已開渡棧切到「接收」、選同一個共用碟並完成還原；還原成功會自動寫 ACK。",
			Because:     "因為你剛剛查看時，有一艘船等待 ACK 已超過一天。",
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
		} else if hasQueued {
			tips = append(tips, CoachTip{
				ID: "pack-done-load-next", Title: "打包完成，船已排好",
				Body:        "渡船佇列裡已經有排好的船次。確認共用碟接上後按「裝下一船」，複製完會自動驗證 hash；到新電腦還原後記得回來檢查 ACK。",
				Because:     "因為你剛打包完成，船次已經排在渡船佇列裡。",
				ActionLabel: "去裝下一船", ActionTarget: "overview",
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
				Because:     "因為你剛剛的計畫封存包總量超過了你設定的空間上限。",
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
	{[]string{"chrome密碼", "chrome 密碼", "密碼備份", "密碼渡送", "login data", "dpapi", "匯出密碼"}, HelpResult{"Chrome 密碼安全渡送", "Login Data 受 Windows DPAPI 綁定舊電腦，複製檔案到新電腦解不開。正確流程：到「搬家完成」頁 → 開啟 chrome://password-manager/settings 匯出 CSV（Windows 驗證只能你本人操作）→ 回渡棧一鍵加密渡送（只顯示筆數，絕不明文上共用碟）→ 驗證後清除明文 → 新電腦還原後匯入並清除明文。Edge 比照。", "moving"}},
	{[]string{"自動迴圈", "自動裝船", "網路共用", "網路磁碟", "斷線", "續傳"}, HelpResult{"網路渡口自動迴圈", "共用碟是網路磁碟（公司禁止 USB 儲存）。在總覽開啟自動迴圈後，舊電腦自動裝船→等 ACK→清理→裝下一船；斷線暫停、恢復續傳；空間不足等待不刪他人檔案。新電腦偵測到新船只提示，還原永遠要你確認。預設關閉，可隨時停止。", "overview"}},
	{[]string{"電池守護", "電池", "沒插電", "電量"}, HelpResult{"電池守護", "未接電源或電量低於門檻（預設 40%）時自動守護：先打包/裝船 Wave 0/1、暫停 Wave 2 大檔，並粗估剩餘電量可完成幾船。插電恢復正常；總覽可關閉守護或調整門檻覆寫。", "overview"}},
	{[]string{"驗收", "交回舊電腦", "搬家完成", "報告"}, HelpResult{"搬家驗收報告", "「搬家完成」頁一鍵產生報告：計畫/船次狀態、必查項（Chrome 密碼、書籤、Quick Access）、hash 驗證、排除與讀不到清單、未渡船次估算。全部 ACK 且必查項完成才給綠燈「可安心交回舊電腦」，可匯出 Markdown。", "moving"}},
	{[]string{"程式清單", "已安裝程式", "extensions", "設定搬家", "字型", "印表機", "網路磁碟機"}, HelpResult{"程式與設定搬家清單", "「搬家完成」頁產生清單：已安裝程式、VSCode/Chrome/Edge extensions、Git/SSH（只列檔名）、網路磁碟機、印表機、字型、輸入法詞彙。可勾選完成、一鍵把路徑加入計畫、匯出 Markdown。Chrome 密碼 DPAPI 警告也在清單最前。", "moving"}},
	{[]string{"快速建立", "一鍵建立", "推薦備份", "新手", "第一次", "怎麼開始", "快速備份"}, HelpResult{"快速建立備份（推薦）", "按「⚡ 一鍵建立推薦備份」：先預覽救命包（桌面/文件/下載、VSCode 未存檔、書籤、Quick Access）與瀏覽器與快速存取計畫、第一船 Wave 0 內容與船次估算，確認後才建立計畫；打包與裝船仍由你按。已有同範本/同名計畫不會重複建。", "quickSetup"}},
	{[]string{"拖放沒反應", "拖不進去", "拖放", "拖曳", "drop"}, HelpResult{"拖放沒反應怎麼辦", "把檔案/資料夾拖進計畫編輯器的虛線拖放區即可加入來源。WebView2 有時拿不到完整路徑，程式會明確提示；這時改用「🗂 選檔案（可多選）」或「📁 選資料夾」，效果一樣。編輯器未開啟時拖入會先暫存，開啟編輯器自動加入。", "plans"}},
	{[]string{"選檔案", "多選", "挑檔案", "單一檔案"}, HelpResult{"選檔案（可多選）", "計畫編輯器按「🗂 選檔案（可多選）…」，在 Windows 對話框用 Ctrl/Shift 一次挑多個檔案加入來源；資料夾用「📁 選資料夾…」，也可以直接拖放。來源清單以 📁/🗂 標示資料夾與檔案。", "plans"}},
	{[]string{"第一船", "wave 0", "wave0", "必救", "先送什麼"}, HelpResult{"第一船先送什麼", "第一船是 Wave 0 必救：價值密度（重要性/大小）最高、能塞滿一船的小而重要檔案，如文件、未存檔備份、書籤、憑證。快速建立備份的預覽會估算第一船檔案數、大小與總船次；救命模式只打包 Wave 0。", "quickSetup"}},
	{[]string{"chrome書籤", "chrome 書籤", "書籤備份", "書籤"}, HelpResult{"Chrome/Edge 書籤備份", "計畫編輯器按「＋ Chrome 書籤 / ＋ Edge 書籤」一鍵加入所有 profile 的 Bookmarks（含 .bak），或用「瀏覽器與快速存取」範本/一鍵建立推薦備份。打包前建議先關閉瀏覽器，避免書籤檔被鎖定；還原到新電腦對應 profile 後重開瀏覽器生效。", "plans"}},
	{[]string{"quick access", "快速存取", "釘選", "跳躍清單"}, HelpResult{"Windows Quick Access 備份", "計畫編輯器按「＋ Quick Access 快速存取」加入釘選（AutomaticDestinations）與跳躍清單（CustomDestinations）整包備份，二進位格式不解析。還原後需關閉/重啟檔案總管才生效；釘選指向不存在的路徑會失效。", "plans"}},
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
	// Rank: keyword hits first (exact keyword beats substring), then
	// title/body hits. Keeps "Quick Access" from surfacing every article
	// that merely mentions it before the dedicated one.
	type scored struct {
		r     HelpResult
		score int
		idx   int
	}
	var hits []scored
	for i, h := range helpIntents {
		score := 0
		for _, k := range h.Keywords {
			lk := strings.ToLower(k)
			switch {
			case q == lk:
				score = max(score, 4)
			case strings.Contains(q, lk):
				score = max(score, 3)
			case strings.Contains(lk, q):
				score = max(score, 2)
			}
		}
		if score == 0 && strings.Contains(strings.ToLower(h.Result.Title+h.Result.Body), q) {
			score = 1
		}
		if score > 0 {
			hits = append(hits, scored{h.Result, score, i})
		}
	}
	sort.SliceStable(hits, func(a, b int) bool {
		if hits[a].score != hits[b].score {
			return hits[a].score > hits[b].score
		}
		return hits[a].idx < hits[b].idx
	})
	var out []HelpResult
	for _, h := range hits {
		out = append(out, h.r)
	}
	if out == nil {
		out = []HelpResult{{Title: "找不到完全對應的說明", Body: "試試關鍵字：快速建立備份、書籤、Quick Access、拖放沒反應、選檔案、第一船、共用碟滿了、ACK。或先跑散落偵測雷達看資料在哪。", Target: "radar"}}
	}
	return out
}
