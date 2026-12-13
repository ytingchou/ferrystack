package main

// 打包引擎（防毒友善單包）：成千小檔在 D 槽循序打包成單一 .ferrypack
// （zip + manifest.json），共用碟上永遠只出現少數大檔，減少防毒逐檔
// 開啟掃描。誠實註記：防毒仍會掃描封存包本身，這不是、也不應是繞過防毒。
// 已壓縮格式 store、文字 deflate；每檔與每包 SHA256；跨計畫去重；
// 增量跳過未變檔；大檔切塊跨包；AES-256-GCM 整包加密（分塊 AEAD 串流）。

import (
	"archive/zip"
	"compress/flate"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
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

type ManifestEntry struct {
	Rel        string `json:"rel"`
	Source     string `json:"source,omitempty"`
	Size       int64  `json:"size"` // 此 entry 儲存的位元組數（chunk 時為塊大小）
	FileSize   int64  `json:"fileSize"`
	ModTime    string `json:"modTime"`
	SHA256     string `json:"sha256"`     // 此 entry 內容 hash（chunk 為塊 hash）
	FileSHA256 string `json:"fileSha256"` // 整檔 hash
	Stored     string `json:"stored,omitempty"`
	DedupPack  string `json:"dedupPack,omitempty"`
	ChunkIndex int    `json:"chunkIndex,omitempty"`
	ChunkCount int    `json:"chunkCount,omitempty"`
	Skipped    bool   `json:"skipped,omitempty"` // 增量：與上次相同，未重存
}

type Manifest struct {
	PackID    string          `json:"packId"`
	RunID     string          `json:"runId"`
	PlanID    string          `json:"planId"`
	PlanName  string          `json:"planName"`
	CreatedAt string          `json:"createdAt"`
	Encrypted bool            `json:"encrypted"`
	Entries   []ManifestEntry `json:"entries"`
	Omitted   []OmitItem      `json:"omitted,omitempty"`
}

var storeExts = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true,
	".heic": true, ".mp4": true, ".mov": true, ".mkv": true, ".avi": true,
	".mp3": true, ".m4a": true, ".flac": true, ".zip": true, ".7z": true,
	".rar": true, ".gz": true, ".xz": true, ".pdf": true, ".docx": true,
	".xlsx": true, ".pptx": true, ".exe": true, ".msi": true, ".iso": true,
}

func zipMethod(path, compression string) uint16 {
	if compression == "fast" && storeExts[strings.ToLower(filepath.Ext(path))] {
		return zip.Store
	}
	if storeExts[strings.ToLower(filepath.Ext(path))] {
		return zip.Store
	}
	return zip.Deflate
}

// --- PBKDF2-HMAC-SHA256（自行實作，stdlib 無 pbkdf2 於舊版；此處不依賴外部套件）---

func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	hLen := 32
	numBlocks := (keyLen + hLen - 1) / hLen
	var dk []byte
	for block := 1; block <= numBlocks; block++ {
		mac := hmac.New(sha256.New, password)
		mac.Write(salt)
		var buf [4]byte
		binary.BigEndian.PutUint32(buf[:], uint32(block))
		mac.Write(buf[:])
		u := mac.Sum(nil)
		t := make([]byte, len(u))
		copy(t, u)
		for i := 1; i < iter; i++ {
			mac = hmac.New(sha256.New, password)
			mac.Write(u)
			u = mac.Sum(nil)
			for j := range t {
				t[j] ^= u[j]
			}
		}
		dk = append(dk, t...)
	}
	return dk[:keyLen]
}

const (
	encMagic      = "FERRYENC1\n"
	encIterations = 210000
	encChunkSize  = 1024 * 1024
)

var errWrongPassword = errors.New("密碼不正確，或封存包已損壞。請確認密碼（注意大小寫與輸入法），再試一次；密碼忘記將無法還原加密包，渡棧沒有保存你的密碼。")

// encryptStream: header(magic+salt16+nonceBase8) + 分塊 [len][AES-GCM ciphertext]
func encryptStream(dst io.Writer, src io.Reader, password string) error {
	salt := make([]byte, 16)
	nonceBase := make([]byte, 8)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	if _, err := rand.Read(nonceBase); err != nil {
		return err
	}
	key := pbkdf2SHA256([]byte(password), salt, encIterations, 32)
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(dst, encMagic); err != nil {
		return err
	}
	if _, err := dst.Write(salt); err != nil {
		return err
	}
	if _, err := dst.Write(nonceBase); err != nil {
		return err
	}
	buf := make([]byte, encChunkSize)
	var counter uint32
	for {
		n, rerr := io.ReadFull(src, buf)
		if n > 0 {
			nonce := make([]byte, 12)
			copy(nonce, nonceBase)
			binary.BigEndian.PutUint32(nonce[8:], counter)
			counter++
			ct := gcm.Seal(nil, nonce, buf[:n], nil)
			var lenBuf [4]byte
			binary.BigEndian.PutUint32(lenBuf[:], uint32(len(ct)))
			if _, err := dst.Write(lenBuf[:]); err != nil {
				return err
			}
			if _, err := dst.Write(ct); err != nil {
				return err
			}
		}
		if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}

func decryptStream(dst io.Writer, src io.Reader, password string) error {
	header := make([]byte, len(encMagic)+16+8)
	if _, err := io.ReadFull(src, header); err != nil {
		return errWrongPassword
	}
	if string(header[:len(encMagic)]) != encMagic {
		return errors.New("這不是渡棧加密封存包（檔頭不符）。請確認選的是 .ferrypack 檔案。")
	}
	salt := header[len(encMagic) : len(encMagic)+16]
	nonceBase := header[len(encMagic)+16:]
	key := pbkdf2SHA256([]byte(password), salt, encIterations, 32)
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	var counter uint32
	for {
		var lenBuf [4]byte
		_, rerr := io.ReadFull(src, lenBuf[:])
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return errWrongPassword
		}
		ctLen := binary.BigEndian.Uint32(lenBuf[:])
		if ctLen > encChunkSize+1024 {
			return errWrongPassword
		}
		ct := make([]byte, ctLen)
		if _, err := io.ReadFull(src, ct); err != nil {
			return errWrongPassword
		}
		nonce := make([]byte, 12)
		copy(nonce, nonceBase)
		binary.BigEndian.PutUint32(nonce[8:], counter)
		counter++
		pt, err := gcm.Open(nil, nonce, ct, nil)
		if err != nil {
			return errWrongPassword
		}
		if _, err := dst.Write(pt); err != nil {
			return err
		}
	}
}

func isEncryptedPack(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, len(encMagic))
	n, _ := io.ReadFull(f, buf)
	return n == len(encMagic) && string(buf) == encMagic
}

// openPack returns a zip reader over the (possibly decrypted) pack.
// Caller must call cleanup.
func openPack(path, password string) (*zip.ReadCloser, *Manifest, func(), error) {
	zipPath := path
	cleanup := func() {}
	if isEncryptedPack(path) {
		if password == "" {
			return nil, nil, cleanup, errors.New("這個封存包有加密，請輸入打包時設定的密碼。密碼不會被保存。")
		}
		if err := os.MkdirAll(tmpDir(), 0o755); err != nil {
			return nil, nil, cleanup, err
		}
		tmp, err := os.CreateTemp(tmpDir(), "decrypt-*.zip")
		if err != nil {
			return nil, nil, cleanup, err
		}
		src, err := os.Open(path)
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
			return nil, nil, cleanup, err
		}
		derr := decryptStream(tmp, src, password)
		src.Close()
		tmp.Close()
		if derr != nil {
			os.Remove(tmp.Name())
			return nil, nil, cleanup, derr
		}
		zipPath = tmp.Name()
		cleanup = func() { os.Remove(zipPath) }
	}
	rc, err := zip.OpenReader(zipPath)
	if err != nil {
		cleanup()
		return nil, nil, func() {}, fmt.Errorf("封存包讀不到或已損壞：%v。請重新裝船複製一次，並確認共用碟空間足夠。", err)
	}
	var manifest *Manifest
	for _, f := range rc.File {
		if f.Name == "manifest.json" {
			r, err := f.Open()
			if err != nil {
				rc.Close()
				cleanup()
				return nil, nil, func() {}, err
			}
			b, _ := io.ReadAll(r)
			r.Close()
			manifest = &Manifest{}
			if err := json.Unmarshal(b, manifest); err != nil {
				rc.Close()
				cleanup()
				return nil, nil, func() {}, fmt.Errorf("manifest 損壞：%v", err)
			}
		}
	}
	if manifest == nil {
		rc.Close()
		cleanup()
		return nil, nil, func() {}, errors.New("封存包裡沒有 manifest.json，可能不是渡棧封存包或複製不完整。請重新裝船。")
	}
	origCleanup := cleanup
	return rc, manifest, func() { rc.Close(); origCleanup() }, nil
}

// --- packing ---

type packResult struct {
	PlanID       string     `json:"planId"`
	PlanName     string     `json:"planName"`
	PacksCreated int        `json:"packsCreated"`
	FilesStored  int        `json:"filesStored"`
	FilesSkipped int        `json:"filesSkipped"` // 增量未變
	FilesDeduped int        `json:"filesDeduped"`
	TotalRaw     int64      `json:"totalRaw"`
	TotalPacked  int64      `json:"totalPacked"`
	Omitted      []OmitItem `json:"omitted"`
	Unreadable   []OmitItem `json:"unreadable"`
	RescueOnly   bool       `json:"rescueOnly"`
}

type workItem struct {
	cand       FileCandidate
	offset     int64
	length     int64
	chunkIndex int
	chunkCount int
}

// packPlan packs one plan into one or more .ferrypack files under packsDir(),
// each no larger than usable bytes (so each pack fits one ship).
// onPackSaved is called after each pack is registered+persisted (續跑保證).
func packPlan(st *State, plan *Plan, password string, rescueOnly bool, ctl *jobCtl, onPackSaved func()) (*packResult, error) {
	maxWave := 2
	if rescueOnly {
		maxWave = 0
	}
	return packPlanWave(st, plan, password, rescueOnly, maxWave, ctl, onPackSaved)
}

// packPlanWave additionally caps the wave (battery guard pauses Wave 2).
func packPlanWave(st *State, plan *Plan, password string, rescueOnly bool, maxWave int, ctl *jobCtl, onPackSaved func()) (*packResult, error) {
	if plan.Encrypt && password == "" {
		return nil, errors.New("這個計畫有開加密（憑證保險箱強制加密），打包前請設定密碼。密碼不會被保存，忘記將無法還原。")
	}
	usable := st.Settings.usableBytes()
	ctl.progress(0.02, "收集檔案（散落偵測）…")
	cands, omitted, unreadable := collectFilesOpts(plan.Sources, plan.Excludes, ctl, plan.Encrypt)
	if len(cands) == 0 {
		return nil, errors.New("計畫來源裡找不到可備份的檔案。請檢查來源資料夾是否存在，或排除樣式是否排除了全部檔案（看遺漏保險清單）。")
	}
	cands = scoreCandidates(cands, usable, time.Now())
	if maxWave < 2 {
		var kept []FileCandidate
		for _, c := range cands {
			if c.Wave <= maxWave {
				kept = append(kept, c)
			}
		}
		cands = kept
	}

	// 增量：與上次 manifest 比 size+mtime
	prev := map[string]ManifestEntry{}
	for _, e := range st.LastManifest[plan.ID] {
		if e.ChunkCount <= 1 {
			prev[e.Rel] = e
		}
	}

	reserve := usable / 8
	if reserve > 1024*1024 {
		reserve = 1024 * 1024
	}
	chunkSize := usable - reserve
	if chunkSize < 64*1024 {
		chunkSize = 64 * 1024
	}
	var items []workItem
	var skippedEntries []ManifestEntry
	res := &packResult{PlanID: plan.ID, PlanName: plan.Name, Omitted: omitted, Unreadable: unreadable, RescueOnly: rescueOnly}
	for _, c := range cands {
		if p, ok := prev[c.Rel]; ok && p.FileSize == c.Size && p.ModTime == c.ModTime.Format(time.RFC3339Nano) && !rescueOnly {
			skippedEntries = append(skippedEntries, ManifestEntry{
				Rel: c.Rel, Source: c.Path, Size: 0, FileSize: c.Size,
				ModTime: p.ModTime, SHA256: p.FileSHA256, FileSHA256: p.FileSHA256, Skipped: true,
			})
			res.FilesSkipped++
			continue
		}
		if c.Size > chunkSize {
			count := int((c.Size + chunkSize - 1) / chunkSize)
			for i := 0; i < count; i++ {
				off := int64(i) * chunkSize
				length := chunkSize
				if off+length > c.Size {
					length = c.Size - off
				}
				items = append(items, workItem{cand: c, offset: off, length: length, chunkIndex: i, chunkCount: count})
			}
		} else {
			items = append(items, workItem{cand: c, length: c.Size, chunkCount: 1})
		}
	}

	runID := newID("run")
	writeJournal(journal{Kind: "pack", PlanID: plan.ID, Started: time.Now().Format(time.RFC3339), Note: plan.Name})
	defer clearJournal()
	if err := os.MkdirAll(packsDir(), 0o755); err != nil {
		return nil, err
	}

	var allEntries []ManifestEntry
	allEntries = append(allEntries, skippedEntries...)
	totalItems := len(items)
	doneItems := 0

	// 依序打包，預算以原始大小+每檔 overhead 估（deflate 只會更小，store 等於原始）
	idx := 0
	packSeq := 0
	for idx < len(items) {
		if err := ctl.check(); err != nil {
			return res, err
		}
		packSeq++
		packID := fmt.Sprintf("pack-%d-%d", time.Now().Unix(), packSeq)
		var packItems []workItem
		var budget int64
		for idx < len(items) {
			cost := items[idx].length + 2048
			if len(packItems) > 0 && budget+cost > usable {
				break
			}
			packItems = append(packItems, items[idx])
			budget += cost
			idx++
		}
		// skipped entries attach to first pack manifest
		var attachSkipped []ManifestEntry
		if packSeq == 1 {
			attachSkipped = skippedEntries
		}
		rec, entries, err := writeOnePack(st, plan, packID, runID, packItems, attachSkipped, omitted, password, ctl, func(n int) {
			doneItems += n
			if totalItems > 0 {
				ctl.progress(0.05+0.9*float64(doneItems)/float64(totalItems), fmt.Sprintf("打包中 %d/%d 個檔案…", doneItems, totalItems))
			}
		}, res)
		if err != nil {
			return res, err
		}
		if rec != nil {
			st.Packs = append(st.Packs, *rec)
			res.PacksCreated++
			res.TotalPacked += rec.Size
			allEntries = append(allEntries, entries...)
			if onPackSaved != nil {
				onPackSaved()
			}
		} else {
			allEntries = append(allEntries, entries...)
		}
	}
	if len(items) == 0 && len(skippedEntries) > 0 {
		// 全部未變：不產生新包，明確回報
		plan.LastStatus = "全部檔案未變（增量跳過），沒有產生新封存包"
	}
	// 更新 LastManifest（merge，救命模式不覆蓋未打包部分）
	merged := map[string]ManifestEntry{}
	for _, e := range st.LastManifest[plan.ID] {
		merged[e.Rel] = e
	}
	for _, e := range allEntries {
		if e.ChunkCount <= 1 {
			merged[e.Rel] = e
		}
	}
	var mergedList []ManifestEntry
	for _, e := range merged {
		mergedList = append(mergedList, e)
	}
	sort.Slice(mergedList, func(a, b int) bool { return mergedList[a].Rel < mergedList[b].Rel })
	st.LastManifest[plan.ID] = mergedList
	plan.LastRunAt = time.Now().Format(time.RFC3339)
	if plan.LastStatus == "" || res.PacksCreated > 0 {
		plan.LastStatus = fmt.Sprintf("打包完成：%d 包、儲存 %d 檔、增量跳過 %d、去重 %d", res.PacksCreated, res.FilesStored, res.FilesSkipped, res.FilesDeduped)
	}
	plan.NextDue = nextDue(plan.Frequency, time.Now())
	st.addHistory("pack", plan.Name+"："+plan.LastStatus)
	return res, nil
}

func writeOnePack(st *State, plan *Plan, packID, runID string, items []workItem, skipped []ManifestEntry, omitted []OmitItem, password string, ctl *jobCtl, onItem func(int), res *packResult) (*PackRecord, []ManifestEntry, error) {
	tmpPath := filepath.Join(packsDir(), packID+".ferrypack.tmp")
	finalPath := filepath.Join(packsDir(), packID+".ferrypack")
	f, err := os.Create(tmpPath)
	if err != nil {
		return nil, nil, err
	}
	zw := zip.NewWriter(f)
	level := flate.DefaultCompression
	if plan.Compression == "fast" {
		level = flate.BestSpeed
	} else if plan.Compression == "max" {
		level = flate.BestCompression
	}
	zw.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(w, level)
	})

	manifest := Manifest{
		PackID: packID, RunID: runID, PlanID: plan.ID, PlanName: plan.Name,
		CreatedAt: time.Now().Format(time.RFC3339), Encrypted: plan.Encrypt,
		Entries: append([]ManifestEntry{}, skipped...),
	}
	if len(omitted) > 100 {
		manifest.Omitted = omitted[:100]
	} else {
		manifest.Omitted = omitted
	}
	var entries []ManifestEntry
	var totalRaw int64
	wave := 0
	storedCount := 0

	for i, item := range items {
		if err := ctl.check(); err != nil {
			zw.Close()
			f.Close()
			os.Remove(tmpPath)
			return nil, entries, err
		}
		c := item.cand
		if c.Wave > wave {
			wave = c.Wave
		}
		// 先 hash（去重判斷 + manifest），再循序寫入
		contentHash, fileHash, herr := hashRange(c.Path, item.offset, item.length, item.chunkCount <= 1)
		if herr != nil {
			res.Unreadable = append(res.Unreadable, OmitItem{Path: c.Path, Reason: "讀不到（可能被程式鎖定，關閉該程式後重新打包）：" + herr.Error()})
			onItem(1)
			continue
		}
		entry := ManifestEntry{
			Rel: c.Rel, Source: c.Path, Size: item.length, FileSize: c.Size,
			ModTime: c.ModTime.Format(time.RFC3339Nano), SHA256: contentHash,
			FileSHA256: fileHash, ChunkIndex: item.chunkIndex, ChunkCount: item.chunkCount,
		}
		if ref, ok := st.Dedup[contentHash]; ok {
			entry.DedupPack = ref.PackID
			entry.Stored = ref.Stored
			res.FilesDeduped++
			manifest.Entries = append(manifest.Entries, entry)
			entries = append(entries, entry)
			onItem(1)
			continue
		}
		storedName := fmt.Sprintf("files/%s-%06d", packID, i) // 跨包唯一，避免 chunk 重組抓錯包
		hdr := &zip.FileHeader{Name: storedName, Method: zipMethod(c.Path, plan.Compression), Modified: c.ModTime}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			zw.Close()
			f.Close()
			os.Remove(tmpPath)
			return nil, entries, err
		}
		if err := copyRange(w, c.Path, item.offset, item.length); err != nil {
			res.Unreadable = append(res.Unreadable, OmitItem{Path: c.Path, Reason: "打包時讀取失敗（可能被鎖定，關閉程式後重試）：" + err.Error()})
			onItem(1)
			continue
		}
		entry.Stored = storedName
		st.Dedup[contentHash] = DedupRef{PackID: packID, Stored: storedName}
		manifest.Entries = append(manifest.Entries, entry)
		entries = append(entries, entry)
		totalRaw += item.length
		storedCount++
		res.FilesStored++
		res.TotalRaw += item.length
		onItem(1)
	}

	mb, _ := json.MarshalIndent(manifest, "", "  ")
	mw, err := zw.CreateHeader(&zip.FileHeader{Name: "manifest.json", Method: zip.Deflate})
	if err != nil {
		zw.Close()
		f.Close()
		os.Remove(tmpPath)
		return nil, entries, err
	}
	if _, err := mw.Write(mb); err != nil {
		zw.Close()
		f.Close()
		os.Remove(tmpPath)
		return nil, entries, err
	}
	if err := zw.Close(); err != nil {
		f.Close()
		os.Remove(tmpPath)
		return nil, entries, err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmpPath)
		return nil, entries, err
	}
	f.Close()

	if storedCount == 0 {
		// 全部去重/讀不到：不留空包，manifest 資訊已在 entries 回傳
		os.Remove(tmpPath)
		return nil, entries, nil
	}

	if plan.Encrypt {
		encTmp := tmpPath + ".enc"
		src, err := os.Open(tmpPath)
		if err != nil {
			return nil, entries, err
		}
		dst, err := os.Create(encTmp)
		if err != nil {
			src.Close()
			return nil, entries, err
		}
		err = encryptStream(dst, src, password)
		src.Close()
		if cerr := dst.Sync(); err == nil {
			err = cerr
		}
		dst.Close()
		os.Remove(tmpPath)
		if err != nil {
			os.Remove(encTmp)
			return nil, entries, err
		}
		tmpPath = encTmp
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return nil, entries, err
	}
	info, _ := os.Stat(finalPath)
	packHash, _ := hashFile(finalPath)
	rec := &PackRecord{
		ID: packID, RunID: runID, PlanID: plan.ID, PlanName: plan.Name,
		Path: finalPath, Size: info.Size(), SHA256: packHash,
		CreatedAt: manifest.CreatedAt, FileCount: storedCount, TotalRaw: totalRaw,
		Encrypted: plan.Encrypt, Wave: wave, Status: "packed",
	}
	return rec, entries, nil
}

func hashRange(path string, offset, length int64, wholeFile bool) (contentHash, fileHash string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	if wholeFile {
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return "", "", err
		}
		s := hex.EncodeToString(h.Sum(nil))
		return s, s, nil
	}
	// chunk: hash chunk; whole-file hash computed once per file by caller path
	// (recomputed per chunk for simplicity — large files are few)
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return "", "", err
	}
	h := sha256.New()
	if _, err := io.CopyN(h, f, length); err != nil && err != io.EOF {
		return "", "", err
	}
	contentHash = hex.EncodeToString(h.Sum(nil))
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", "", err
	}
	fh := sha256.New()
	if _, err := io.Copy(fh, f); err != nil {
		return "", "", err
	}
	return contentHash, hex.EncodeToString(fh.Sum(nil)), nil
}

func copyRange(dst io.Writer, path string, offset, length int64) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return err
		}
	}
	_, err = io.CopyN(dst, f, length)
	if err == io.EOF {
		return nil
	}
	return err
}
