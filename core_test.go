package main

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testCtl() *jobCtl {
	j := &Job{ID: "test", Status: "running"}
	return &jobCtl{job: j}
}

func setupDataDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	dataDir = dir
	dataDirNote = "test"
	return dir
}

func writeFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func smallShipState() *State {
	st := defaultState()
	st.Settings.ShipCapacityMB = 1 // 1MB cap for tests
	st.Settings.BufferMB = 0
	// usableBytes floors at 1MB; use direct manipulation via capacity
	return st
}

func TestPackAndRestoreRoundTrip(t *testing.T) {
	setupDataDir(t)
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "docs", "a.md"), []byte("# hello 渡棧\n"+strings.Repeat("內容", 500)))
	writeFile(t, filepath.Join(src, "docs", "b.txt"), []byte("plain text"))
	writeFile(t, filepath.Join(src, "pic.jpg"), randBytes(50000))

	st := defaultState()
	plan := Plan{ID: "p1", Name: "測試", Sources: []string{src}, Compression: "smart", Enabled: true}
	st.Plans = []Plan{plan}
	res, err := packPlan(st, &st.Plans[0], "", false, testCtl(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.PacksCreated != 1 || res.FilesStored != 3 {
		t.Fatalf("packs=%d stored=%d", res.PacksCreated, res.FilesStored)
	}
	// ship it
	shared := t.TempDir()
	st.Settings.SharedDir = shared
	rebuildShips(st)
	if len(st.Ships) != 1 {
		t.Fatalf("ships=%d", len(st.Ships))
	}
	if _, err := loadShip(st, st.Ships[0].ID, testCtl()); err != nil {
		t.Fatal(err)
	}
	ships, err := recvScan(shared)
	if err != nil || len(ships) != 1 || !ships[0].Verified {
		t.Fatalf("recvScan: %+v %v", ships, err)
	}
	restoreRoot := t.TempDir()
	recvState := defaultState()
	rr, err := recvRestore(recvState, ships[0].Path, "", restoreRoot, false, testCtl())
	if err != nil {
		t.Fatal(err)
	}
	if len(rr.Problems) != 0 || rr.RestoredFiles != 3 || !rr.AckWritten {
		t.Fatalf("restore: %+v", rr)
	}
	got, err := os.ReadFile(filepath.Join(restoreRoot, filepath.Base(src), "docs", "a.md"))
	if err != nil || !strings.Contains(string(got), "hello 渡棧") {
		t.Fatalf("restored content wrong: %v", err)
	}
	// ACK flow: sender checks, then cleanup allowed
	acked, err := checkAck(st)
	if err != nil || len(acked) != 1 {
		t.Fatalf("acked=%v err=%v", acked, err)
	}
	if err := cleanupShip(st, st.Ships[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(sharedShipsDir(shared), st.Ships[0].ID)); !os.IsNotExist(err) {
		t.Fatal("ship dir should be cleaned")
	}
	// source untouched
	if _, err := os.Stat(filepath.Join(src, "docs", "a.md")); err != nil {
		t.Fatal("source must never be deleted")
	}
}

func TestCleanupRefusedBeforeAck(t *testing.T) {
	setupDataDir(t)
	st := defaultState()
	st.Ships = []Ship{{ID: "ship-x", Status: "awaiting_ack"}}
	if err := cleanupShip(st, "ship-x"); err == nil {
		t.Fatal("cleanup before ACK must be refused")
	}
}

func TestShipSizeCapAndChunking(t *testing.T) {
	setupDataDir(t)
	src := t.TempDir()
	// 3 files of 600KB random (incompressible) + 1 file of 2.5MB (chunked)
	for _, name := range []string{"a.bin", "b.bin", "c.bin"} {
		writeFile(t, filepath.Join(src, name), randBytes(600*1024))
	}
	writeFile(t, filepath.Join(src, "big.bin"), randBytes(2500*1024))

	st := smallShipState() // usable = 1MB
	plan := Plan{ID: "p1", Name: "大檔", Sources: []string{src}, Compression: "smart", Enabled: true}
	st.Plans = []Plan{plan}
	res, err := packPlan(st, &st.Plans[0], "", false, testCtl(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.PacksCreated < 4 {
		t.Fatalf("expected multiple packs, got %d", res.PacksCreated)
	}
	usable := st.Settings.usableBytes()
	for _, p := range st.Packs {
		// zip overhead + manifest may exceed estimate slightly; allow 5%
		if p.Size > usable*105/100 {
			t.Fatalf("pack %s size %d exceeds usable %d", p.ID, p.Size, usable)
		}
	}
	shared := t.TempDir()
	st.Settings.SharedDir = shared
	rebuildShips(st)
	for _, s := range st.Ships {
		if s.TotalSize > usable*105/100 && len(s.PackIDs) > 1 {
			t.Fatalf("ship total %d exceeds usable %d", s.TotalSize, usable)
		}
	}
	// restore all ships, chunked big.bin must reassemble
	restoreRoot := t.TempDir()
	recvState := defaultState()
	for _, s := range append([]Ship{}, st.Ships...) {
		if _, err := loadShip(st, s.ID, testCtl()); err != nil {
			t.Fatal(err)
		}
		ships, _ := recvScan(shared)
		var target *RecvShip
		for i := range ships {
			if ships[i].ShipID == s.ID {
				target = &ships[i]
			}
		}
		if target == nil {
			t.Fatal("ship not found on shared")
		}
		rr, err := recvRestore(recvState, target.Path, "", restoreRoot, false, testCtl())
		if err != nil {
			t.Fatal(err)
		}
		if len(rr.Problems) != 0 {
			t.Fatalf("restore problems: %v", rr.Problems)
		}
	}
	orig, _ := hashFile(filepath.Join(src, "big.bin"))
	got, _ := hashFile(filepath.Join(restoreRoot, filepath.Base(src), "big.bin"))
	if orig != got {
		t.Fatal("chunked file hash mismatch after restore")
	}
}

func TestDedupAndIncremental(t *testing.T) {
	setupDataDir(t)
	src := t.TempDir()
	content := []byte(strings.Repeat("same content ", 1000))
	writeFile(t, filepath.Join(src, "one.txt"), content)
	writeFile(t, filepath.Join(src, "two.txt"), content) // duplicate content

	st := defaultState()
	st.Plans = []Plan{{ID: "p1", Name: "去重", Sources: []string{src}, Compression: "smart", Enabled: true}}
	res, err := packPlan(st, &st.Plans[0], "", false, testCtl(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.FilesStored != 1 || res.FilesDeduped != 1 {
		t.Fatalf("stored=%d deduped=%d, want 1/1", res.FilesStored, res.FilesDeduped)
	}
	// second run: everything unchanged → incremental skip, no new pack
	res2, err := packPlan(st, &st.Plans[0], "", false, testCtl(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res2.PacksCreated != 0 || res2.FilesSkipped != 2 {
		t.Fatalf("incremental: packs=%d skipped=%d, want 0/2", res2.PacksCreated, res2.FilesSkipped)
	}
	// modify one file → only it is stored again
	writeFile(t, filepath.Join(src, "one.txt"), []byte("changed"))
	res3, err := packPlan(st, &st.Plans[0], "", false, testCtl(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res3.FilesStored != 1 || res3.FilesSkipped != 1 {
		t.Fatalf("after change: stored=%d skipped=%d, want 1/1", res3.FilesStored, res3.FilesSkipped)
	}
}

func TestExcludePatternsAndJunk(t *testing.T) {
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "keep.md"), []byte("k"))
	writeFile(t, filepath.Join(src, "skip.log"), []byte("l"))
	writeFile(t, filepath.Join(src, "node_modules", "pkg", "index.js"), []byte("x"))
	writeFile(t, filepath.Join(src, ".git", "config"), []byte("x"))
	writeFile(t, filepath.Join(src, "sub", "temp.tmp"), []byte("x"))
	cands, omitted, _ := collectFiles([]string{src}, []string{"*.log", "*.tmp"}, nil)
	if len(cands) != 1 || !strings.HasSuffix(cands[0].Path, "keep.md") {
		t.Fatalf("cands=%+v", cands)
	}
	if len(omitted) < 3 {
		t.Fatalf("omitted should explain junk+patterns, got %+v", omitted)
	}
	joined := ""
	for _, o := range omitted {
		joined += o.Reason + ";"
	}
	if !strings.Contains(joined, "node_modules") {
		t.Fatalf("omitted reasons missing node_modules: %s", joined)
	}
}

func TestValueDensityOrdering(t *testing.T) {
	now := time.Now()
	cands := []FileCandidate{
		{Path: "/x/movie.mp4", Rel: "movie.mp4", Size: 2 * 1024 * 1024 * 1024, ModTime: now.AddDate(-1, 0, 0)},
		{Path: "/x/report.docx", Rel: "report.docx", Size: 20 * 1024, ModTime: now},
		{Path: "/x/credentials.txt", Rel: "credentials.txt", Size: 2 * 1024, ModTime: now},
		{Path: "/x/photo.jpg", Rel: "photo.jpg", Size: 3 * 1024 * 1024, ModTime: now},
	}
	scored := scoreCandidates(cands, 280*1024*1024, now)
	if !strings.Contains(scored[0].Path, "credentials") {
		t.Fatalf("highest density should be credentials, got %s", scored[0].Path)
	}
	if scored[len(scored)-1].Wave != 2 {
		t.Fatalf("huge old movie should be wave 2, got wave %d (%s)", scored[len(scored)-1].Wave, scored[len(scored)-1].Path)
	}
	// wave0 fills first ship: with tiny usable, only first small file fits
	small := scoreCandidates(append([]FileCandidate{}, cands...), 30*1024, now)
	if small[0].Wave != 0 {
		t.Fatal("top file must be wave 0")
	}
}

func TestEncryptionRoundTripAndWrongPassword(t *testing.T) {
	var buf bytes.Buffer
	plain := []byte(strings.Repeat("secret 密碼 ", 5000))
	if err := encryptStream(&buf, bytes.NewReader(plain), "correct horse"); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := decryptStream(&out, bytes.NewReader(buf.Bytes()), "correct horse"); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), plain) {
		t.Fatal("decrypt mismatch")
	}
	var out2 bytes.Buffer
	if err := decryptStream(&out2, bytes.NewReader(buf.Bytes()), "wrong"); err == nil {
		t.Fatal("wrong password must fail")
	}
}

func TestEncryptedPackRestore(t *testing.T) {
	setupDataDir(t)
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "credentials.txt"), []byte("user:pass"))
	st := defaultState()
	st.Plans = []Plan{{ID: "p1", Name: "憑證保險箱", Sources: []string{src}, Compression: "smart", Encrypt: true, Template: "vault", Enabled: true}}
	if _, err := packPlan(st, &st.Plans[0], "", false, testCtl(), nil); err == nil {
		t.Fatal("encrypted plan without password must fail")
	}
	if _, err := packPlan(st, &st.Plans[0], "pw123", false, testCtl(), nil); err != nil {
		t.Fatal(err)
	}
	if !isEncryptedPack(st.Packs[0].Path) {
		t.Fatal("pack should be encrypted")
	}
	shared := t.TempDir()
	st.Settings.SharedDir = shared
	rebuildShips(st)
	if _, err := loadShip(st, st.Ships[0].ID, testCtl()); err != nil {
		t.Fatal(err)
	}
	ships, _ := recvScan(shared)
	if !ships[0].Encrypted {
		t.Fatal("ship should report encrypted")
	}
	if _, _, err := recvPreview(ships[0].Path, "badpw", t.TempDir()); err == nil {
		t.Fatal("preview with wrong password must fail")
	}
	restoreRoot := t.TempDir()
	rr, err := recvRestore(defaultState(), ships[0].Path, "pw123", restoreRoot, false, testCtl())
	if err != nil || len(rr.Problems) != 0 || rr.RestoredFiles != 1 {
		t.Fatalf("restore encrypted: %+v %v", rr, err)
	}
}

func TestPathTraversalProtection(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"../evil.txt", "../../etc/passwd", "a/../../evil.txt", "..\\evil.txt"} {
		dest, err := safeJoin(root, rel)
		if err == nil && !strings.HasPrefix(dest, root) {
			t.Fatalf("traversal %q escaped to %s", rel, dest)
		}
	}
	dest, err := safeJoin(root, "docs/a.md")
	if err != nil || !strings.HasPrefix(dest, root) {
		t.Fatalf("normal path failed: %s %v", dest, err)
	}
}

func TestEvictionPreview(t *testing.T) {
	setupDataDir(t)
	st := defaultState()
	st.Plans = []Plan{{ID: "p1", Name: "上限", CapGB: 0.001, KeepVersions: 1}} // ~1MB cap
	st.Packs = []PackRecord{
		{ID: "old1", PlanID: "p1", RunID: "r1", Size: 600 * 1024, CreatedAt: "2026-01-01T00:00:00Z", Status: "packed", Path: filepath.Join(dataDir, "old1.ferrypack")},
		{ID: "old2", PlanID: "p1", RunID: "r2", Size: 600 * 1024, CreatedAt: "2026-02-01T00:00:00Z", Status: "packed", Path: filepath.Join(dataDir, "old2.ferrypack")},
		{ID: "new1", PlanID: "p1", RunID: "r3", Size: 600 * 1024, CreatedAt: "2026-03-01T00:00:00Z", Status: "loaded", Path: filepath.Join(dataDir, "new1.ferrypack")},
	}
	cands, total, capBytes := evictionPreview(st, "p1")
	if total != 1800*1024 || capBytes == 0 {
		t.Fatalf("total=%d cap=%d", total, capBytes)
	}
	ids := map[string]bool{}
	for _, c := range cands {
		ids[c.PackID] = true
	}
	if !ids["old1"] || !ids["old2"] {
		t.Fatalf("old versions should be candidates: %+v", cands)
	}
	if ids["new1"] {
		t.Fatal("loaded (awaiting ACK) pack must never be eviction candidate")
	}
}

func TestRestoreDoesNotOverwriteNewer(t *testing.T) {
	setupDataDir(t)
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "a.txt"), []byte("old version"))
	st := defaultState()
	st.Plans = []Plan{{ID: "p1", Name: "t", Sources: []string{src}, Compression: "smart", Enabled: true}}
	if _, err := packPlan(st, &st.Plans[0], "", false, testCtl(), nil); err != nil {
		t.Fatal(err)
	}
	shared := t.TempDir()
	st.Settings.SharedDir = shared
	rebuildShips(st)
	if _, err := loadShip(st, st.Ships[0].ID, testCtl()); err != nil {
		t.Fatal(err)
	}
	ships, _ := recvScan(shared)
	restoreRoot := t.TempDir()
	dest := filepath.Join(restoreRoot, filepath.Base(src), "a.txt")
	writeFile(t, dest, []byte("newer version on new pc, longer"))
	future := time.Now().Add(24 * time.Hour)
	_ = os.Chtimes(dest, future, future)
	rr, err := recvRestore(defaultState(), ships[0].Path, "", restoreRoot, false, testCtl())
	if err != nil {
		t.Fatal(err)
	}
	if rr.SkippedNewer != 1 {
		t.Fatalf("skippedNewer=%d want 1 (%+v)", rr.SkippedNewer, rr)
	}
	got, _ := os.ReadFile(dest)
	if !strings.Contains(string(got), "newer") {
		t.Fatal("newer file was overwritten")
	}
}

func TestVerifyDrill(t *testing.T) {
	setupDataDir(t)
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "a.md"), []byte(strings.Repeat("x", 10000)))
	st := defaultState()
	st.Plans = []Plan{{ID: "p1", Name: "t", Sources: []string{src}, Compression: "smart", Enabled: true}}
	if _, err := packPlan(st, &st.Plans[0], "", false, testCtl(), nil); err != nil {
		t.Fatal(err)
	}
	dr, err := verifyDrill(st, "", testCtl())
	if err != nil {
		t.Fatal(err)
	}
	if !dr.OK || dr.PacksChecked != 1 || dr.FilesChecked != 1 || dr.Sampled != 1 {
		t.Fatalf("drill: %+v", dr)
	}
}

func TestCoachAndHelp(t *testing.T) {
	st := defaultState()
	st.Plans = []Plan{{ID: "p1", Name: "我的密碼清單", Encrypt: false}}
	tip := evaluateCoach(st, coachContext{Event: "planSaved", SharedFreeMB: -1})
	if tip == nil || tip.ID != "sensitive-unencrypted" {
		t.Fatalf("tip=%+v", tip)
	}
	st.Settings.CoachNever["sensitive-unencrypted"] = true
	if tip := evaluateCoach(st, coachContext{Event: "planSaved", SharedFreeMB: -1}); tip != nil {
		t.Fatalf("never tip should be suppressed, got %+v", tip)
	}
	st.Settings.CoachEnabled = false
	st.Settings.CoachNever = map[string]bool{}
	if tip := evaluateCoach(st, coachContext{Event: "planSaved", SharedFreeMB: -1}); tip != nil {
		t.Fatal("coach disabled must return nil")
	}
	results := helpSearch("共用碟滿了")
	if len(results) == 0 || !strings.Contains(results[0].Title, "共用碟") {
		t.Fatalf("help: %+v", results)
	}
	if len(helpSearch("怎麼還原")) == 0 {
		t.Fatal("help restore empty")
	}
}

func TestStateAtomicSaveLoadAndBak(t *testing.T) {
	setupDataDir(t)
	st := defaultState()
	st.Settings.SharedDir = "/shared"
	if err := saveStateFile(st); err != nil {
		t.Fatal(err)
	}
	st.Settings.SharedDir = "/shared2"
	if err := saveStateFile(st); err != nil {
		t.Fatal(err)
	}
	loaded := loadStateFile()
	if loaded.Settings.SharedDir != "/shared2" {
		t.Fatalf("loaded %q", loaded.Settings.SharedDir)
	}
	// corrupt main, fall back to .bak
	_ = os.WriteFile(statePath(), []byte("not json"), 0o644)
	loaded = loadStateFile()
	if loaded.Settings.SharedDir != "/shared" {
		t.Fatalf("bak fallback got %q", loaded.Settings.SharedDir)
	}
}

func TestTemplateVaultForcesEncryption(t *testing.T) {
	p := templatePlan("vault", "/home/user")
	if !p.Encrypt {
		t.Fatal("vault template must force encryption")
	}
	st := defaultState()
	p.Encrypt = false
	st.Plans = []Plan{p}
	st.normalize()
	if !st.Plans[0].Encrypt {
		t.Fatal("normalize must re-force vault encryption")
	}
}

func TestScanRadar(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "Desktop", "credentials.txt"), []byte("secret"))
	writeFile(t, filepath.Join(home, "Desktop", "a.md"), []byte("hi"))
	writeFile(t, filepath.Join(home, "Documents", "big.bin"), randBytes(2*1024*1024))
	writeFile(t, filepath.Join(home, "Downloads", "big-copy.bin"), nil)
	// duplicate of big.bin
	b, _ := os.ReadFile(filepath.Join(home, "Documents", "big.bin"))
	writeFile(t, filepath.Join(home, "Downloads", "big-copy.bin"), b)
	res, err := scanRadar(home, testCtl())
	if err != nil {
		t.Fatal(err)
	}
	if res.TotalFiles < 4 {
		t.Fatalf("totalFiles=%d", res.TotalFiles)
	}
	if len(res.Sensitive) == 0 {
		t.Fatal("sensitive credentials.txt not detected")
	}
	if len(res.Duplicates) == 0 {
		t.Fatal("duplicate big file not detected")
	}
}

// Regression: Windows clock granularity made UnixNano-only IDs collide when
// several ships/packs were created back-to-back (v0.1.0 workflow failure in
// TestShipSizeCapAndChunking: second ship shared the first ship's ID).
func TestNewIDUniqueRapid(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 10000; i++ {
		id := newID("ship")
		if seen[id] {
			t.Fatalf("duplicate ID %s at %d", id, i)
		}
		seen[id] = true
	}
}

// ---------- v0.1.1: multi-select parsing + bookmark/Quick Access detection ----------

func TestParseOpenFileNameBuffer(t *testing.T) {
	mk := func(parts ...string) []uint16 {
		var buf []uint16
		for _, part := range parts {
			for _, r := range part {
				buf = append(buf, uint16(r))
			}
			buf = append(buf, 0)
		}
		return append(buf, 0)
	}
	// single selection: full path
	got := parseOpenFileNameBuffer(mk(`D:\文件\報告.docx`))
	if len(got) != 1 || got[0] != `D:\文件\報告.docx` {
		t.Fatalf("single: %v", got)
	}
	// multi selection: directory + bare names (Chinese names included)
	got = parseOpenFileNameBuffer(mk(`D:\專案 資料`, "甲.txt", "乙 報告.pdf", "c.bin"))
	want := []string{`D:\專案 資料\甲.txt`, `D:\專案 資料\乙 報告.pdf`, `D:\專案 資料\c.bin`}
	if len(got) != len(want) {
		t.Fatalf("multi: %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("multi[%d]=%q want %q", i, got[i], want[i])
		}
	}
	// directory at drive root keeps single separator
	got = parseOpenFileNameBuffer(mk(`D:\`, "a.txt", "b.txt"))
	if len(got) != 2 || got[0] != `D:\a.txt` || got[1] != `D:\b.txt` {
		t.Fatalf("root multi: %v", got)
	}
	// empty / cancelled buffer
	if got := parseOpenFileNameBuffer(make([]uint16, 64)); got != nil {
		t.Fatalf("empty: %v", got)
	}
}

func TestBrowserBookmarkDetection(t *testing.T) {
	home := t.TempDir()
	// No Chrome/Edge installed at all.
	if got := browserBookmarkPaths(home, ""); len(got) != 0 {
		t.Fatalf("no browser: %v", got)
	}
	// Chrome Default + Profile 1 (+ .bak), Edge Default, plus a non-profile dir.
	writeFile(t, filepath.Join(home, "AppData", "Local", "Google", "Chrome", "User Data", "Default", "Bookmarks"), []byte("{}"))
	writeFile(t, filepath.Join(home, "AppData", "Local", "Google", "Chrome", "User Data", "Profile 1", "Bookmarks"), []byte("{}"))
	writeFile(t, filepath.Join(home, "AppData", "Local", "Google", "Chrome", "User Data", "Profile 1", "Bookmarks.bak"), []byte("{}"))
	writeFile(t, filepath.Join(home, "AppData", "Local", "Google", "Chrome", "User Data", "Crashpad", "Bookmarks"), []byte("{}"))
	writeFile(t, filepath.Join(home, "AppData", "Local", "Microsoft", "Edge", "User Data", "Default", "Bookmarks"), []byte("{}"))

	chrome := browserBookmarkPaths(home, "Chrome")
	if len(chrome) != 3 {
		t.Fatalf("chrome profiles: %+v", chrome)
	}
	edge := browserBookmarkPaths(home, "Edge")
	if len(edge) != 1 {
		t.Fatalf("edge profiles: %+v", edge)
	}
	if all := browserBookmarkPaths(home, ""); len(all) != 4 {
		t.Fatalf("all bookmarks: %+v", all)
	}
	for _, d := range chrome {
		if d.Size == 0 || d.Modified == "" {
			t.Fatalf("bookmark stat missing: %+v", d)
		}
	}
}

func TestQuickAccessDetection(t *testing.T) {
	home := t.TempDir()
	if got := quickAccessPaths(home); len(got) != 0 {
		t.Fatalf("no quick access: %v", got)
	}
	recent := filepath.Join(home, "AppData", "Roaming", "Microsoft", "Windows", "Recent")
	writeFile(t, filepath.Join(recent, "AutomaticDestinations", "f01b4d95cf55d32a.automaticDestinations-ms"), []byte("pins"))
	writeFile(t, filepath.Join(recent, "CustomDestinations", "abc.customDestinations-ms"), []byte("jump"))
	writeFile(t, filepath.Join(recent, "old.lnk"), []byte("lnk"))

	got := quickAccessPaths(home)
	if len(got) != 2 {
		t.Fatalf("quick access dirs: %+v", got)
	}
	for _, d := range got {
		if d.Size == 0 || d.Kind != "quickaccess" {
			t.Fatalf("quick access stat: %+v", d)
		}
	}
	// Template creation dynamically includes detected bookmarks + QA,
	// and never invents paths that do not exist.
	p := templatePlan("browser", home)
	if len(p.Sources) != 2 { // only Quick Access exists in this home
		t.Fatalf("browser template sources: %v", p.Sources)
	}
	empty := templatePlan("browser", t.TempDir())
	if len(empty.Sources) != 0 {
		t.Fatalf("browser template on empty home: %v", empty.Sources)
	}
}
