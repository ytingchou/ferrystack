package main

// 網路渡口自動迴圈 + 電池守護。
//
// 共用碟是網路磁碟（公司禁止 USB 儲存裝置），所以船不用人搬：
// 舊電腦自動裝下一船 → 輪詢等 ACK → 讀到 ACK 自動清理並裝下一船；
// 新電腦偵測到新船只提示接收，還原永遠要使用者確認，絕不自動覆寫。
// 自動迴圈預設關閉，使用者明確開啟才啟用，可隨時停止。

import (
	"os"
	"strings"
	"time"
)

// --- shared (network) drive probe ---

type SharedStatus struct {
	Configured   bool    `json:"configured"`
	Online       bool    `json:"online"`
	Path         string  `json:"path"`
	FreeMB       int64   `json:"freeMB"` // -1 unknown
	SpeedMBps    float64 `json:"speedMBps"`
	PendingBytes int64   `json:"pendingBytes"`
	PendingShips int     `json:"pendingShips"`
	ETASec       float64 `json:"etaSec"` // -1 unknown
	Message      string  `json:"message"`
}

func probeShared(st *State) SharedStatus {
	shared := strings.TrimSpace(st.Settings.SharedDir)
	ss := SharedStatus{Path: shared, FreeMB: -1, ETASec: -1}
	if shared == "" {
		ss.Message = "還沒設定共用碟（網路磁碟）位置"
		return ss
	}
	ss.Configured = true
	if info, err := os.Stat(shared); err != nil || !info.IsDir() {
		ss.Message = "網路共用碟目前連不上（路徑不存在或斷線）。渡棧會等它恢復，不會硬塞或刪任何檔案。"
		return ss
	}
	ss.Online = true
	ss.FreeMB = freeSpaceMB(shared)
	var speedSum float64
	var speedN int
	for _, s := range st.Ships {
		if s.Status == "queued" {
			ss.PendingShips++
			ss.PendingBytes += s.TotalSize
		}
		if s.SpeedMBps > 0 {
			speedSum += s.SpeedMBps
			speedN++
		}
	}
	if speedN > 0 {
		ss.SpeedMBps = speedSum / float64(speedN)
		if ss.PendingBytes > 0 {
			ss.ETASec = float64(ss.PendingBytes) / 1048576 / ss.SpeedMBps
		} else {
			ss.ETASec = 0
		}
	}
	if ss.FreeMB >= 0 && ss.PendingShips > 0 {
		// Warn when the share cannot fit the next queued ship.
		for _, s := range st.Ships {
			if s.Status == "queued" {
				if ss.FreeMB*1048576 < s.TotalSize {
					ss.Message = "共用空間目前不足裝下一船（可能被其他檔案佔用）。自動迴圈會等待，不會刪別人的檔案。"
				}
				break
			}
		}
	}
	if ss.Message == "" {
		ss.Message = "網路共用碟連線正常"
	}
	return ss
}

// --- auto loop state machine (pure, testable) ---

type autoAction string

const (
	autoOff         autoAction = "off"
	autoOffline     autoAction = "offline"
	autoLoadNext    autoAction = "loadNext"
	autoWaitAck     autoAction = "waitAck"
	autoCleanup     autoAction = "cleanup"
	autoWaitSpace   autoAction = "waitSpace"
	autoDone        autoAction = "done"
	autoRecvNotice  autoAction = "recvNotice"
	autoRecvWaiting autoAction = "recvWaiting"
)

// nextAutoAction decides the sender-side step. Receiver side never
// auto-restores; it only notices new ships.
func nextAutoAction(st *State, ss SharedStatus) (autoAction, string) {
	if !st.Settings.AutoLoop {
		return autoOff, ""
	}
	if !ss.Configured || !ss.Online {
		return autoOffline, ""
	}
	if st.Settings.Role == "receiver" {
		return autoRecvWaiting, ""
	}
	// ACKed ships first: free the share before loading more.
	for _, s := range st.Ships {
		if s.Status == "acked" {
			return autoCleanup, s.ID
		}
	}
	waiting := false
	for _, s := range st.Ships {
		if s.Status == "awaiting_ack" {
			waiting = true
		}
	}
	for _, s := range st.Ships {
		if s.Status == "queued" {
			if waiting {
				// One ship on the share at a time (300MB quota).
				return autoWaitAck, ""
			}
			if ss.FreeMB >= 0 && ss.FreeMB*1048576 < s.TotalSize {
				return autoWaitSpace, s.ID
			}
			return autoLoadNext, s.ID
		}
	}
	if waiting {
		return autoWaitAck, ""
	}
	return autoDone, ""
}

// autoBackoff: poll interval grows on repeated errors, capped, resets on
// success. Keeps us from hammering the network share.
func autoBackoff(base time.Duration, consecutiveErrors int) time.Duration {
	if consecutiveErrors <= 0 {
		return base
	}
	d := base
	for i := 0; i < consecutiveErrors && d < 5*time.Minute; i++ {
		d *= 2
	}
	if d > 5*time.Minute {
		d = 5 * time.Minute
	}
	return d
}

// --- battery guard ---

type BatteryGuard struct {
	Known     bool    `json:"known"`
	Percent   int     `json:"percent"`
	Charging  bool    `json:"charging"`
	Enabled   bool    `json:"enabled"`
	Active    bool    `json:"active"`
	Threshold int     `json:"threshold"`
	Reason    string  `json:"reason"`
	EstShips  float64 `json:"estShips"` // rough estimate, -1 unknown
	EstNote   string  `json:"estNote"`
	MaxWave   int     `json:"maxWave"` // highest wave allowed while guarding
}

func batteryGuardDecision(st *State, pct int, charging, known bool, speedMBps float64, shipBytes int64) BatteryGuard {
	th := st.Settings.BatteryThreshold
	if th <= 0 || th > 100 {
		th = 40
	}
	g := BatteryGuard{
		Known: known, Percent: pct, Charging: charging,
		Enabled: !st.Settings.BatteryGuardOff, Threshold: th,
		EstShips: -1, MaxWave: 2,
		EstNote: "粗估：假設每 1% 電量約可用 2 分鐘、依實測船速換算，實際依電池健康與負載而異。",
	}
	if !g.Enabled {
		g.Reason = "電池守護已關閉（使用者覆寫）"
		return g
	}
	if !known {
		g.Reason = "讀不到電池資訊（桌機或電池已失效）：請全程接電源，守護不自動介入"
		return g
	}
	// Default policy: unplugged OR below threshold enters guard mode.
	if !charging || pct < th {
		g.Active = true
		g.MaxWave = 1 // Wave 0/1 proceed, Wave 2 big files pause
		if !charging && pct < th {
			g.Reason = "未接電源且電量低於門檻，守護中：先送 Wave 0/1，暫停 Wave 2 大檔"
		} else if !charging {
			g.Reason = "未接電源，守護中：先送 Wave 0/1，暫停 Wave 2 大檔；插電即恢復"
		} else {
			g.Reason = "電量低於門檻，守護中：先送 Wave 0/1，暫停 Wave 2 大檔"
		}
	} else {
		g.Reason = "接著電源且電量充足，正常渡送"
	}
	if speedMBps > 0 && shipBytes > 0 && pct >= 0 {
		usableMin := float64(pct) * 2 // rough minutes of runtime
		shipMin := float64(shipBytes) / 1048576 / speedMBps / 60
		if shipMin > 0 {
			g.EstShips = usableMin / shipMin
		}
	}
	return g
}
