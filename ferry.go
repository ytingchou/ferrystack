package main

// 渡船艙：封存包切成不超過共用碟可用容量的船次，依計畫優先順序排隊，
// 一鍵裝船+驗證 hash；新電腦接收還原後寫 ACK 回執；舊電腦讀到 ACK
// 才標記送達，並在使用者確認後清理共用碟該船。絕不未經 ACK 刪共用碟，
// 絕不刪來源檔。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func sharedShipsDir(shared string) string {
	return filepath.Join(shared, "FerryStackShips")
}

// rebuildShips groups packed (not yet loaded) packs into ships by
// plan priority → wave → created, greedy-filled to usable capacity.
func rebuildShips(st *State) {
	usable := st.Settings.usableBytes()
	priority := map[string]int{}
	for _, p := range st.Plans {
		priority[p.ID] = p.Priority
	}
	var pending []*PackRecord
	for i := range st.Packs {
		if st.Packs[i].Status == "packed" {
			pending = append(pending, &st.Packs[i])
		}
	}
	sort.SliceStable(pending, func(a, b int) bool {
		pa, pb := priority[pending[a].PlanID], priority[pending[b].PlanID]
		if pa != pb {
			return pa < pb
		}
		if pending[a].Wave != pending[b].Wave {
			return pending[a].Wave < pending[b].Wave
		}
		return pending[a].CreatedAt < pending[b].CreatedAt
	})
	// 保留已裝船/已確認的船，佇列中的重排
	var kept []Ship
	for _, s := range st.Ships {
		if s.Status != "queued" {
			kept = append(kept, s)
		}
	}
	st.Ships = kept
	var cur *Ship
	for _, p := range pending {
		if cur == nil || (cur.TotalSize+p.Size > usable && len(cur.PackIDs) > 0) {
			st.Ships = append(st.Ships, Ship{ID: newID("ship"), Status: "queued", PackIDs: []string{}})
			cur = &st.Ships[len(st.Ships)-1]
		}
		cur.PackIDs = append(cur.PackIDs, p.ID)
		cur.TotalSize += p.Size
		p.ShipID = cur.ID
	}
}

type shipManifest struct {
	ShipID    string         `json:"shipId"`
	CreatedAt string         `json:"createdAt"`
	Packs     []shipPackInfo `json:"packs"`
}

type shipPackInfo struct {
	ID        string `json:"id"`
	File      string `json:"file"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	PlanName  string `json:"planName"`
	Encrypted bool   `json:"encrypted"`
}

type loadResult struct {
	ShipID     string  `json:"shipId"`
	Packs      int     `json:"packs"`
	TotalSize  int64   `json:"totalSize"`
	SpeedMBps  float64 `json:"speedMBps"`
	Verified   bool    `json:"verified"`
	SharedPath string  `json:"sharedPath"`
	NextShipID string  `json:"nextShipId,omitempty"`
}

// loadShip copies one ship's packs to the shared folder and verifies hashes.
// 共用碟上只出現少數大封存包，不是千個小檔（防毒友善）。
func loadShip(st *State, shipID string, ctl *jobCtl) (*loadResult, error) {
	shared := strings.TrimSpace(st.Settings.SharedDir)
	if shared == "" {
		return nil, errors.New("還沒設定共用碟資料夾。請先在設定（或新手引導）選共用碟位置，例如共用碟的根目錄。")
	}
	ship := st.shipByID(shipID)
	if ship == nil {
		return nil, errors.New("找不到這艘船，請先按「重新排船」。")
	}
	if ship.Status != "queued" {
		return nil, fmt.Errorf("這艘船狀態是 %s，不能重複裝船。若要重送，請先確認 ACK 狀態。", ship.Status)
	}
	destDir := filepath.Join(sharedShipsDir(shared), ship.ID)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return nil, fmt.Errorf("共用碟寫不進去：%v。請確認共用碟已連上、容量足夠（需要約 %d MB）。", err, ship.TotalSize/1024/1024+1)
	}
	start := time.Now()
	sm := shipManifest{ShipID: ship.ID, CreatedAt: time.Now().Format(time.RFC3339)}
	var copied int64
	for i, packID := range ship.PackIDs {
		if err := ctl.check(); err != nil {
			return nil, err
		}
		p := st.packByID(packID)
		if p == nil {
			return nil, fmt.Errorf("封存包 %s 不見了，請重新打包該計畫。", packID)
		}
		ctl.progress(float64(i)/float64(len(ship.PackIDs)), "裝船：複製 "+filepath.Base(p.Path)+" 到共用碟…")
		dest := filepath.Join(destDir, filepath.Base(p.Path))
		if err := copyFileVerified(p.Path, dest, p.SHA256); err != nil {
			return nil, fmt.Errorf("裝船複製或驗證失敗（%s）：%v。共用碟可能滿了或連線中斷；清出空間後重新裝船，已複製的包會被覆寫驗證。", filepath.Base(p.Path), err)
		}
		copied += p.Size
		sm.Packs = append(sm.Packs, shipPackInfo{
			ID: p.ID, File: filepath.Base(p.Path), Size: p.Size,
			SHA256: p.SHA256, PlanName: p.PlanName, Encrypted: p.Encrypted,
		})
		p.Status = "loaded"
	}
	b, _ := json.MarshalIndent(sm, "", "  ")
	if err := os.WriteFile(filepath.Join(destDir, "ship.json"), b, 0o644); err != nil {
		return nil, err
	}
	elapsed := time.Since(start).Seconds()
	speed := 0.0
	if elapsed > 0.01 {
		speed = float64(copied) / 1024 / 1024 / elapsed
	}
	ship.Status = "awaiting_ack"
	ship.LoadedAt = time.Now().Format(time.RFC3339)
	ship.SpeedMBps = speed
	st.Settings.Checklist["loaded"] = true
	st.addHistory("ship", fmt.Sprintf("船 %s 已裝到共用碟（%d 包、%.1f MB），等待新電腦接收 ACK", ship.ID, len(ship.PackIDs), float64(copied)/1024/1024))
	res := &loadResult{ShipID: ship.ID, Packs: len(ship.PackIDs), TotalSize: copied, SpeedMBps: speed, Verified: true, SharedPath: destDir}
	for _, s := range st.Ships {
		if s.Status == "queued" {
			res.NextShipID = s.ID
			break
		}
	}
	return res, nil
}

func copyFileVerified(src, dest, wantHash string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dest + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	out.Close()
	got, err := hashFile(tmp)
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if wantHash != "" && got != wantHash {
		os.Remove(tmp)
		return fmt.Errorf("hash 不符（預期 %s…，實際 %s…），複製可能損壞", wantHash[:12], got[:12])
	}
	return os.Rename(tmp, dest)
}

// checkAck reads ACK files written by the receiver. Only then ships are
// marked acked; cleanup is a separate user-confirmed step.
func checkAck(st *State) ([]string, error) {
	shared := strings.TrimSpace(st.Settings.SharedDir)
	if shared == "" {
		return nil, errors.New("還沒設定共用碟資料夾，無法檢查 ACK 回執。")
	}
	dir := sharedShipsDir(shared)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{}, nil // 共用碟上還沒有渡船資料夾 = 尚無回執
	}
	var acked []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "ack-") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var ack ackFile
		if json.Unmarshal(b, &ack) != nil || ack.Status != "ok" {
			continue
		}
		ship := st.shipByID(ack.ShipID)
		if ship != nil && ship.Status == "awaiting_ack" {
			ship.Status = "acked"
			ship.AckAt = ack.At
			for _, pid := range ship.PackIDs {
				if p := st.packByID(pid); p != nil {
					p.Status = "acked"
				}
			}
			st.Settings.Checklist["acked"] = true
			st.addHistory("ack", "收到 ACK：船 "+ship.ID+" 已在新電腦還原成功（"+ack.At+"）")
			acked = append(acked, ship.ID)
		}
	}
	return acked, nil
}

// cleanupShip removes a ship from the shared folder. Only allowed after ACK,
// and only when the user explicitly confirms (UI). Never touches sources.
func cleanupShip(st *State, shipID string) error {
	ship := st.shipByID(shipID)
	if ship == nil {
		return errors.New("找不到這艘船。")
	}
	if ship.Status != "acked" {
		return errors.New("這艘船還沒收到新電腦的 ACK 回執，不能清理共用碟。請先在新電腦完成還原，再回來按「檢查 ACK」。這是保護機制，避免資料還沒到就被刪掉。")
	}
	shared := strings.TrimSpace(st.Settings.SharedDir)
	if shared == "" {
		return errors.New("還沒設定共用碟資料夾。")
	}
	dir := filepath.Join(sharedShipsDir(shared), ship.ID)
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("清理共用碟失敗：%v", err)
	}
	_ = os.Remove(filepath.Join(sharedShipsDir(shared), "ack-"+ship.ID+".json"))
	ship.Status = "cleaned"
	for _, pid := range ship.PackIDs {
		if p := st.packByID(pid); p != nil {
			p.Status = "cleaned"
		}
	}
	st.addHistory("cleanup", "已清理共用碟上的船 "+ship.ID+"，可以裝下一船了")
	return nil
}

type ackFile struct {
	ShipID        string `json:"shipId"`
	At            string `json:"at"`
	Status        string `json:"status"`
	RestoredFiles int    `json:"restoredFiles"`
	TotalSize     int64  `json:"totalSize"`
}

// --- receiver ---

type RecvShip struct {
	ShipID      string `json:"shipId"`
	Path        string `json:"path"`
	PackCount   int    `json:"packCount"`
	TotalSize   int64  `json:"totalSize"`
	CreatedAt   string `json:"createdAt"`
	Encrypted   bool   `json:"encrypted"`
	Verified    bool   `json:"verified"`
	VerifyError string `json:"verifyError,omitempty"`
}

func recvScan(shared string) ([]RecvShip, error) {
	shared = strings.TrimSpace(shared)
	if shared == "" {
		return nil, errors.New("請先選共用碟資料夾（舊電腦裝船的那個位置）。")
	}
	dir := sharedShipsDir(shared)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("共用碟上找不到 FerryStackShips 資料夾：%v。請確認共用碟選對了、舊電腦已經裝船。", err)
	}
	var ships []RecvShip
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		sm, err := readShipManifest(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		rs := RecvShip{ShipID: sm.ShipID, Path: filepath.Join(dir, e.Name()), PackCount: len(sm.Packs), CreatedAt: sm.CreatedAt, Verified: true}
		for _, p := range sm.Packs {
			rs.TotalSize += p.Size
			if p.Encrypted {
				rs.Encrypted = true
			}
			got, err := hashFile(filepath.Join(rs.Path, p.File))
			if err != nil {
				rs.Verified = false
				rs.VerifyError = "封存包 " + p.File + " 讀不到，複製可能未完成。請回舊電腦重新裝船。"
			} else if got != p.SHA256 {
				rs.Verified = false
				rs.VerifyError = "封存包 " + p.File + " hash 不符，複製可能損壞。請回舊電腦重新裝船，不要還原這一船。"
			}
		}
		ships = append(ships, rs)
	}
	if ships == nil {
		ships = []RecvShip{}
	}
	sort.Slice(ships, func(a, b int) bool { return ships[a].CreatedAt < ships[b].CreatedAt })
	return ships, nil
}

func readShipManifest(shipPath string) (*shipManifest, error) {
	b, err := os.ReadFile(filepath.Join(shipPath, "ship.json"))
	if err != nil {
		return nil, err
	}
	var sm shipManifest
	if err := json.Unmarshal(b, &sm); err != nil {
		return nil, err
	}
	return &sm, nil
}

// safeJoin prevents path traversal from a crafted manifest.
func safeJoin(root, rel string) (string, error) {
	rel = strings.ReplaceAll(rel, "\\", "/")
	clean := filepath.Clean("/" + rel) // force relative
	dest := filepath.Join(root, clean)
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	absDest, err := filepath.Abs(dest)
	if err != nil {
		return "", err
	}
	if absDest != absRoot && !strings.HasPrefix(absDest, absRoot+string(filepath.Separator)) {
		return "", fmt.Errorf("還原路徑 %q 超出還原根目錄，已拒絕（path traversal 防護）", rel)
	}
	return absDest, nil
}

type PreviewFile struct {
	Rel    string `json:"rel"`
	Size   int64  `json:"size"`
	Status string `json:"status"` // new|same|conflict-newer|conflict-older
	PackID string `json:"packId"`
}

func recvPreview(shipPath, password, restoreRoot string) ([]PreviewFile, []string, error) {
	sm, err := readShipManifest(shipPath)
	if err != nil {
		return nil, nil, fmt.Errorf("讀不到 ship.json：%v。請確認選的是共用碟上的船隻資料夾。", err)
	}
	var files []PreviewFile
	var warnings []string
	seen := map[string]bool{}
	for _, p := range sm.Packs {
		_, manifest, cleanup, err := openPack(filepath.Join(shipPath, p.File), password)
		if err != nil {
			return nil, nil, err
		}
		for _, e := range manifest.Entries {
			if e.ChunkCount > 1 && e.ChunkIndex > 0 {
				continue
			}
			if seen[e.Rel] {
				continue
			}
			seen[e.Rel] = true
			pf := PreviewFile{Rel: e.Rel, Size: e.FileSize, Status: "new", PackID: p.ID}
			if restoreRoot != "" {
				dest, err := safeJoin(restoreRoot, e.Rel)
				if err != nil {
					warnings = append(warnings, err.Error())
					continue
				}
				if info, err := os.Stat(dest); err == nil {
					mt, _ := time.Parse(time.RFC3339Nano, e.ModTime)
					switch {
					case info.Size() == e.FileSize && !info.ModTime().After(mt.Add(time.Second)):
						pf.Status = "same"
					case info.ModTime().After(mt):
						pf.Status = "conflict-newer"
					default:
						pf.Status = "conflict-older"
					}
				}
			}
			files = append(files, pf)
		}
		cleanup()
	}
	for _, f := range files {
		if f.Status == "conflict-newer" {
			warnings = append(warnings, "有檔案在新電腦上比備份還新，預設不會覆寫（還原地圖標記 conflict-newer）。確認要覆寫才勾選。")
			break
		}
	}
	if files == nil {
		files = []PreviewFile{}
	}
	return files, warnings, nil
}

type restoreResult struct {
	ShipID        string   `json:"shipId"`
	RestoredFiles int      `json:"restoredFiles"`
	SkippedNewer  int      `json:"skippedNewer"`
	TotalSize     int64    `json:"totalSize"`
	Problems      []string `json:"problems"`
	Pending       []string `json:"pending,omitempty"` // chunk 跨船，等待其他船次到齊（已封存，仍可 ACK）
	AckWritten    bool     `json:"ackWritten"`
	RestoreRoot   string   `json:"restoreRoot"`
}

// recvRestore extracts a ship to restoreRoot, verifies hashes, archives
// packs locally (for dedup/incremental references), then writes ACK.
// ACK is only written when there are no problems.
func recvRestore(st *State, shipPath, password, restoreRoot string, overwriteNewer bool, ctl *jobCtl) (*restoreResult, error) {
	if strings.TrimSpace(restoreRoot) == "" {
		return nil, errors.New("請先選還原根目錄（新電腦上要放資料的位置，建議 D 槽資料夾）。")
	}
	sm, err := readShipManifest(shipPath)
	if err != nil {
		return nil, fmt.Errorf("讀不到 ship.json：%v", err)
	}
	if err := os.MkdirAll(restoreRoot, 0o755); err != nil {
		return nil, err
	}
	res := &restoreResult{ShipID: sm.ShipID, Problems: []string{}, RestoreRoot: restoreRoot}

	// 先把本船封存包存入本機 archive（去重/增量/chunk 跨船重組都需要）
	_ = os.MkdirAll(archiveDir(), 0o755)
	for _, p := range sm.Packs {
		dest := filepath.Join(archiveDir(), p.File)
		if _, err := os.Stat(dest); err != nil {
			_ = copyFileVerified(filepath.Join(shipPath, p.File), dest, p.SHA256)
		}
	}

	// 先收集所有 entry（chunk 需跨包重組）
	type packEntries struct {
		info     shipPackInfo
		manifest *Manifest
	}
	var packs []packEntries
	for _, p := range sm.Packs {
		_, manifest, cleanup, err := openPack(filepath.Join(shipPath, p.File), password)
		if err != nil {
			return nil, err
		}
		packs = append(packs, packEntries{p, manifest})
		cleanup()
	}
	// 依 rel 分組
	byRel := map[string][]ManifestEntry{}
	var relOrder []string
	for _, pk := range packs {
		for _, e := range pk.manifest.Entries {
			if _, ok := byRel[e.Rel]; !ok {
				relOrder = append(relOrder, e.Rel)
			}
			byRel[e.Rel] = append(byRel[e.Rel], e)
		}
	}
	// chunk 跨船：從 archive 補齊本船檔案的其他塊
	if entries, err := os.ReadDir(archiveDir()); err == nil {
		for _, de := range entries {
			if !strings.HasSuffix(de.Name(), ".ferrypack") {
				continue
			}
			_, manifest, cleanup, err := openPack(filepath.Join(archiveDir(), de.Name()), password)
			if err != nil {
				continue
			}
			for _, e := range manifest.Entries {
				if _, inShip := byRel[e.Rel]; !inShip {
					continue
				}
				dup := false
				for _, ex := range byRel[e.Rel] {
					if ex.ChunkIndex == e.ChunkIndex && ex.SHA256 == e.SHA256 {
						dup = true
					}
				}
				if !dup {
					byRel[e.Rel] = append(byRel[e.Rel], e)
				}
			}
			cleanup()
		}
	}
	sort.Strings(relOrder)

	for i, rel := range relOrder {
		if err := ctl.check(); err != nil {
			return res, err
		}
		ctl.progress(float64(i)/float64(len(relOrder)), "還原 "+rel+"…")
		entries := byRel[rel]
		first := entries[0]
		dest, err := safeJoin(restoreRoot, rel)
		if err != nil {
			res.Problems = append(res.Problems, err.Error())
			continue
		}
		if info, err := os.Stat(dest); err == nil && !overwriteNewer {
			mt, _ := time.Parse(time.RFC3339Nano, first.ModTime)
			if info.ModTime().After(mt) && info.Size() != first.FileSize {
				res.SkippedNewer++
				continue // 不覆寫較新檔
			}
			if info.Size() == first.FileSize {
				if h, herr := hashFile(dest); herr == nil && h == first.FileSHA256 {
					res.RestoredFiles++
					continue
				}
			}
		}
		if first.ChunkCount > 1 {
			present := map[int]bool{}
			for _, e := range entries {
				present[e.ChunkIndex] = true
			}
			if len(present) < first.ChunkCount {
				res.Pending = append(res.Pending, rel+"：大檔分塊跨船，已封存本船的塊，等待其他船次到齊後自動重組")
				continue
			}
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			res.Problems = append(res.Problems, rel+"：建立資料夾失敗 "+err.Error())
			continue
		}
		if err := restoreOneFile(st, shipPath, sm, password, entries, dest); err != nil {
			res.Problems = append(res.Problems, rel+"："+err.Error())
			continue
		}
		if h, herr := hashFile(dest); herr != nil || h != first.FileSHA256 {
			res.Problems = append(res.Problems, rel+"：還原後 hash 不符，檔案可能損壞，請重新還原這一船")
			continue
		}
		if mt, err := time.Parse(time.RFC3339Nano, first.ModTime); err == nil {
			_ = os.Chtimes(dest, mt, mt)
		}
		res.RestoredFiles++
		res.TotalSize += first.FileSize
	}

	if len(res.Problems) == 0 {
		shared := filepath.Dir(filepath.Dir(shipPath)) // FerryStackShips 的上層 = 共用碟根
		ack := ackFile{ShipID: sm.ShipID, At: time.Now().Format(time.RFC3339), Status: "ok", RestoredFiles: res.RestoredFiles, TotalSize: res.TotalSize}
		b, _ := json.MarshalIndent(ack, "", "  ")
		ackPath := filepath.Join(sharedShipsDir(shared), "ack-"+sm.ShipID+".json")
		if err := os.WriteFile(ackPath, b, 0o644); err != nil {
			res.Problems = append(res.Problems, "還原成功但 ACK 回執寫不進共用碟："+err.Error()+"。請確認共用碟可寫，否則舊電腦不會清理這一船。")
		} else {
			res.AckWritten = true
		}
	}
	st.addHistory("restore", fmt.Sprintf("船 %s 還原 %d 檔到 %s，問題 %d，ACK=%v", sm.ShipID, res.RestoredFiles, restoreRoot, len(res.Problems), res.AckWritten))
	return res, nil
}

func restoreOneFile(st *State, shipPath string, sm *shipManifest, password string, entries []ManifestEntry, dest string) error {
	sort.Slice(entries, func(a, b int) bool { return entries[a].ChunkIndex < entries[b].ChunkIndex })
	out, err := os.Create(dest + ".ferrytmp")
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := writeEntryContent(st, shipPath, sm, password, e, out); err != nil {
			out.Close()
			os.Remove(dest + ".ferrytmp")
			return err
		}
	}
	if err := out.Sync(); err != nil {
		out.Close()
		os.Remove(dest + ".ferrytmp")
		return err
	}
	out.Close()
	return os.Rename(dest+".ferrytmp", dest)
}

// writeEntryContent resolves stored/dedup/skipped content for one entry.
func writeEntryContent(st *State, shipPath string, sm *shipManifest, password string, e ManifestEntry, out io.Writer) error {
	// 在本船封存包裡找 stored entry
	if e.Stored != "" && e.DedupPack == "" && !e.Skipped {
		for _, p := range sm.Packs {
			if ok, err := extractStored(filepath.Join(shipPath, p.File), password, e.Stored, out); ok {
				return err
			}
		}
		// chunk 可能在先前船次封存的 archive 包裡
		if entries, err := os.ReadDir(archiveDir()); err == nil {
			for _, de := range entries {
				if strings.HasSuffix(de.Name(), ".ferrypack") {
					if ok, err := extractStored(filepath.Join(archiveDir(), de.Name()), password, e.Stored, out); ok {
						return err
					}
				}
			}
		}
	}
	// 去重/增量：到本機 archive 或本船其他包找相同 hash 的內容
	if found, err := findContentByHash(shipPath, sm, password, e.SHA256, out); found {
		return err
	}
	return errors.New("找不到內容（去重/增量參照的舊封存包不在這台電腦）。請確認先前的船已還原並保留在封存區，或回舊電腦重新打包該計畫（關閉增量參照）")
}

func extractStored(packPath, password, stored string, out io.Writer) (bool, error) {
	rc, _, cleanup, err := openPack(packPath, password)
	if err != nil {
		return false, nil
	}
	defer cleanup()
	for _, f := range rc.File {
		if f.Name == stored {
			r, err := f.Open()
			if err != nil {
				return true, err
			}
			defer r.Close()
			_, err = io.Copy(out, r)
			return true, err
		}
	}
	return false, nil
}

func findContentByHash(shipPath string, sm *shipManifest, password, wantHash string, out io.Writer) (bool, error) {
	var candidates []string
	for _, p := range sm.Packs {
		candidates = append(candidates, filepath.Join(shipPath, p.File))
	}
	if entries, err := os.ReadDir(archiveDir()); err == nil {
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".ferrypack") {
				candidates = append(candidates, filepath.Join(archiveDir(), e.Name()))
			}
		}
	}
	for _, cand := range candidates {
		rc, manifest, cleanup, err := openPack(cand, password)
		if err != nil {
			continue
		}
		for _, e := range manifest.Entries {
			if e.SHA256 == wantHash && e.Stored != "" && e.DedupPack == "" && !e.Skipped {
				for _, f := range rc.File {
					if f.Name == e.Stored {
						r, err := f.Open()
						if err != nil {
							cleanup()
							return true, err
						}
						_, err = io.Copy(out, r)
						r.Close()
						cleanup()
						return true, err
					}
				}
			}
		}
		cleanup()
	}
	return false, nil
}

// --- 驗證演習 ---

type drillResult struct {
	PacksChecked int      `json:"packsChecked"`
	FilesChecked int      `json:"filesChecked"`
	Sampled      int      `json:"sampled"`
	OK           bool     `json:"ok"`
	Problems     []string `json:"problems"`
}

func verifyDrill(st *State, password string, ctl *jobCtl) (*drillResult, error) {
	res := &drillResult{OK: true, Problems: []string{}}
	var packPaths []string
	seen := map[string]bool{}
	for _, p := range st.Packs {
		if p.Status != "evicted" && !seen[p.Path] {
			if _, err := os.Stat(p.Path); err == nil {
				packPaths = append(packPaths, p.Path)
				seen[p.Path] = true
			}
		}
	}
	if entries, err := os.ReadDir(archiveDir()); err == nil {
		for _, e := range entries {
			p := filepath.Join(archiveDir(), e.Name())
			if strings.HasSuffix(e.Name(), ".ferrypack") && !seen[p] {
				packPaths = append(packPaths, p)
				seen[p] = true
			}
		}
	}
	if len(packPaths) == 0 {
		return nil, errors.New("還沒有任何封存包可以驗證。請先打包一個計畫，或在新電腦還原一船後再演習。")
	}
	_ = os.MkdirAll(tmpDir(), 0o755)
	for i, path := range packPaths {
		if err := ctl.check(); err != nil {
			return res, err
		}
		ctl.progress(float64(i)/float64(len(packPaths)), "驗證 "+filepath.Base(path)+"…")
		rc, manifest, cleanup, err := openPack(path, password)
		if err != nil {
			res.OK = false
			res.Problems = append(res.Problems, filepath.Base(path)+"："+err.Error())
			continue
		}
		res.PacksChecked++
		byStored := map[string]ManifestEntry{}
		for _, e := range manifest.Entries {
			if e.Stored != "" && e.DedupPack == "" && !e.Skipped {
				byStored[e.Stored] = e
			}
		}
		sampledHere := 0
		for _, f := range rc.File {
			e, ok := byStored[f.Name]
			if !ok {
				continue
			}
			r, err := f.Open()
			if err != nil {
				res.OK = false
				res.Problems = append(res.Problems, manifest.PlanName+" / "+e.Rel+"：讀不到")
				continue
			}
			h := sha256Of(r)
			r.Close()
			res.FilesChecked++
			if h != e.SHA256 {
				res.OK = false
				res.Problems = append(res.Problems, manifest.PlanName+" / "+e.Rel+"：hash 不符，封存包可能損壞，請重新打包")
				continue
			}
			// 抽樣還原到暫存比對（每包最多 3 檔）
			if sampledHere < 3 && e.ChunkCount <= 1 {
				tmp := filepath.Join(tmpDir(), "drill-sample.tmp")
				tf, _ := os.Create(tmp)
				ok2, err2 := extractStored(path, password, e.Stored, tf)
				if tf != nil {
					tf.Close()
				}
				if ok2 && err2 == nil {
					if hh, herr := hashFile(tmp); herr == nil && hh == e.FileSHA256 {
						res.Sampled++
						sampledHere++
					} else {
						res.OK = false
						res.Problems = append(res.Problems, e.Rel+"：抽樣還原比對失敗")
					}
				}
				os.Remove(tmp)
			}
		}
		cleanup()
	}
	st.addHistory("drill", fmt.Sprintf("驗證演習：%d 包、%d 檔、抽樣 %d，OK=%v", res.PacksChecked, res.FilesChecked, res.Sampled, res.OK))
	return res, nil
}

func sha256Of(r io.Reader) string {
	h := sha256.New()
	_, _ = io.Copy(h, r)
	return hex.EncodeToString(h.Sum(nil))
}

// --- 空間上限淘汰 ---

type evictionCandidate struct {
	PackID    string `json:"packId"`
	Size      int64  `json:"size"`
	CreatedAt string `json:"createdAt"`
	Reason    string `json:"reason"`
}

// evictionPreview: 超過空間上限或保留版本數時，列出建議淘汰的舊封存包。
// 絕不刪來源檔；已裝船等待 ACK 的包不列入。
func evictionPreview(st *State, planID string) ([]evictionCandidate, int64, int64) {
	plan := st.planByID(planID)
	var total int64
	var packs []*PackRecord
	for i := range st.Packs {
		p := &st.Packs[i]
		if p.PlanID == planID && p.Status != "evicted" {
			total += p.Size
			packs = append(packs, p)
		}
	}
	capBytes := int64(0)
	keep := 0
	if plan != nil {
		capBytes = int64(plan.CapGB * 1024 * 1024 * 1024)
		keep = plan.KeepVersions
	}
	sort.Slice(packs, func(a, b int) bool { return packs[a].CreatedAt < packs[b].CreatedAt })
	var candidates []evictionCandidate
	remaining := total
	// 版本數：以 RunID 計
	runs := []string{}
	seenRun := map[string]bool{}
	for _, p := range packs {
		if !seenRun[p.RunID] {
			seenRun[p.RunID] = true
			runs = append(runs, p.RunID)
		}
	}
	evictRuns := map[string]bool{}
	if keep > 0 && len(runs) > keep {
		for _, r := range runs[:len(runs)-keep] {
			evictRuns[r] = true
		}
	}
	for _, p := range packs {
		if p.Status == "loaded" {
			continue // 等待 ACK，不淘汰
		}
		overCap := capBytes > 0 && remaining > capBytes
		if evictRuns[p.RunID] || overCap {
			reason := "超過保留版本數"
			if overCap && !evictRuns[p.RunID] {
				reason = "超過計畫空間上限"
			}
			candidates = append(candidates, evictionCandidate{PackID: p.ID, Size: p.Size, CreatedAt: p.CreatedAt, Reason: reason + "（只刪 D 槽封存包，絕不刪來源檔；若其他包去重參照此包，需保留接收端封存）"})
			remaining -= p.Size
		}
	}
	if candidates == nil {
		candidates = []evictionCandidate{}
	}
	return candidates, total, capBytes
}

func evictionApply(st *State, packIDs []string) int {
	n := 0
	for _, id := range packIDs {
		p := st.packByID(id)
		if p == nil || p.Status == "loaded" {
			continue
		}
		_ = os.Remove(p.Path)
		p.Status = "evicted"
		n++
	}
	if n > 0 {
		st.addHistory("evict", fmt.Sprintf("淘汰 %d 個舊封存包（來源檔未動）", n))
	}
	return n
}
