package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fakeSecret = "FAKE-SECRET-DO-NOT-LEAK-12345"

func writeFakePasswordCSV(t *testing.T, dir, name string) string {
	t.Helper()
	_ = os.MkdirAll(dir, 0o755)
	p := filepath.Join(dir, name)
	content := "name,url,username,password,note\n" +
		"Example,https://example.invalid,alice@example.invalid," + fakeSecret + ",x\n" +
		"Bank,https://bank.example.invalid,bob," + fakeSecret + "-2,y\n"
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPasswordCSVDetectCountNoLeak(t *testing.T) {
	home := t.TempDir()
	writeFakePasswordCSV(t, filepath.Join(home, "Downloads"), "Chrome 密碼.csv")
	writeFakePasswordCSV(t, filepath.Join(home, "Desktop"), "Microsoft Edge 密碼.csv")
	// decoy: password-ish name, wrong header
	_ = os.WriteFile(filepath.Join(home, "Downloads", "passwords.csv"),
		[]byte("a,b,c\n1,2,3\n"), 0o644)
	// decoy: right header, unrelated name
	writeFakePasswordCSV(t, filepath.Join(home, "Documents"), "contacts.csv")

	csvs := detectPasswordCSVs(home)
	if len(csvs) != 2 {
		t.Fatalf("expected 2 password CSVs, got %d: %+v", len(csvs), csvs)
	}
	browsers := map[string]int{}
	for _, c := range csvs {
		browsers[c.Browser] = c.Count
		if c.Count != 2 {
			t.Fatalf("%s count=%d want 2", c.Browser, c.Count)
		}
	}
	if browsers["Chrome"] != 2 || browsers["Edge"] != 2 {
		t.Fatalf("browsers=%v", browsers)
	}
	blob, _ := json.Marshal(csvs)
	for _, leak := range []string{fakeSecret, "alice@example.invalid", "example.invalid"} {
		if strings.Contains(string(blob), leak) {
			t.Fatalf("password CSV detection leaked %q", leak)
		}
	}
}

func TestPasswordCSVExcludedFromPlainPlans(t *testing.T) {
	home := t.TempDir()
	dl := filepath.Join(home, "Downloads")
	csv := writeFakePasswordCSV(t, dl, "Chrome Passwords.csv")
	_ = os.WriteFile(filepath.Join(dl, "normal.txt"), []byte("hello"), 0o644)

	cands, omitted, _ := collectFiles([]string{dl}, nil, nil)
	// Compare normalized: Windows paths are case-insensitive and WalkDir
	// may return a differently-cased drive/temp prefix than the fixture.
	for _, c := range cands {
		if normalizePathKey(c.Path) == normalizePathKey(csv) {
			t.Fatal("plaintext password CSV entered a plain plan")
		}
	}
	found := false
	for _, o := range omitted {
		if normalizePathKey(o.Path) == normalizePathKey(csv) && strings.Contains(o.Reason, "明文密碼") {
			found = true
		}
	}
	if !found {
		t.Fatal("password CSV should be omitted with clear reason")
	}
	// Encrypted vault plan may collect it.
	cands2, _, _ := collectFilesOpts([]string{csv}, nil, nil, true)
	if len(cands2) != 1 {
		t.Fatalf("vault collect got %d files", len(cands2))
	}
}

func TestPasswordVaultPlanAndWipe(t *testing.T) {
	home := t.TempDir()
	csv := writeFakePasswordCSV(t, filepath.Join(home, "Downloads"), "Chrome 密碼.csv")
	st := defaultState()
	// Pre-existing broad vault must not be reused for password ferry.
	st.Plans = append(st.Plans, Plan{ID: "broad", Name: "憑證保險箱", Template: "vault",
		Encrypt: true, Sources: []string{filepath.Join(home, "Desktop")}})
	plan := ensurePasswordVaultPlan(st, csv, "Chrome")
	if plan.ID == "broad" {
		t.Fatal("reused broad vault plan")
	}
	if !plan.Encrypt || len(plan.Sources) != 1 || plan.Sources[0] != csv {
		t.Fatalf("vault plan wrong: %+v", plan)
	}
	again := ensurePasswordVaultPlan(st, csv, "Chrome")
	if again.ID != plan.ID || len(again.Sources) != 1 {
		t.Fatal("vault plan not idempotent")
	}
	if err := secureWipeFile(csv); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(csv); !os.IsNotExist(err) {
		t.Fatal("wiped CSV still exists")
	}
}

func shipState(statuses ...string) *State {
	st := defaultState()
	st.Settings.SharedDir = "/shared"
	for i, s := range statuses {
		st.Ships = append(st.Ships, Ship{ID: "ship-" + string(rune('a'+i)), Status: s, TotalSize: 100 << 20})
	}
	return st
}

func TestAutoLoopStateMachine(t *testing.T) {
	online := SharedStatus{Configured: true, Online: true, FreeMB: 280}
	st := shipState("queued")
	if a, _ := nextAutoAction(st, online); a != autoOff {
		t.Fatalf("default must be off, got %s", a)
	}
	st.Settings.AutoLoop = true
	if a, _ := nextAutoAction(st, SharedStatus{Configured: true}); a != autoOffline {
		t.Fatalf("offline expected, got %s", a)
	}
	if a, id := nextAutoAction(st, online); a != autoLoadNext || id != "ship-a" {
		t.Fatalf("loadNext expected, got %s %s", a, id)
	}
	// space insufficient -> wait, never force
	if a, _ := nextAutoAction(st, SharedStatus{Configured: true, Online: true, FreeMB: 50}); a != autoWaitSpace {
		t.Fatalf("waitSpace expected, got %s", a)
	}
	// one awaiting ack blocks loading more (300MB quota)
	st2 := shipState("awaiting_ack", "queued")
	st2.Settings.AutoLoop = true
	if a, _ := nextAutoAction(st2, online); a != autoWaitAck {
		t.Fatalf("waitAck expected, got %s", a)
	}
	// acked cleaned first
	st3 := shipState("acked", "queued")
	st3.Settings.AutoLoop = true
	if a, id := nextAutoAction(st3, online); a != autoCleanup || id != "ship-a" {
		t.Fatalf("cleanup expected, got %s %s", a, id)
	}
	// receiver never auto-restores
	st4 := shipState("queued")
	st4.Settings.AutoLoop = true
	st4.Settings.Role = "receiver"
	if a, _ := nextAutoAction(st4, online); a != autoRecvWaiting {
		t.Fatalf("receiver waiting expected, got %s", a)
	}
	// done
	st5 := shipState("cleaned")
	st5.Settings.AutoLoop = true
	if a, _ := nextAutoAction(st5, online); a != autoDone {
		t.Fatalf("done expected, got %s", a)
	}
	// backoff grows and caps
	if autoBackoff(20*time.Second, 1) != 40*time.Second {
		t.Fatal("backoff x2")
	}
	if autoBackoff(20*time.Second, 99) != 5*time.Minute {
		t.Fatal("backoff cap")
	}
}

func TestBatteryGuardDecisions(t *testing.T) {
	st := defaultState()
	// plugged + healthy: inactive
	g := batteryGuardDecision(st, 80, true, true, 10, 280<<20)
	if g.Active || g.MaxWave != 2 {
		t.Fatalf("healthy plugged should be inactive: %+v", g)
	}
	// unplugged even at 80%: guard (default rule)
	g = batteryGuardDecision(st, 80, false, true, 10, 280<<20)
	if !g.Active || g.MaxWave != 1 {
		t.Fatalf("unplugged should guard: %+v", g)
	}
	// plugged but below threshold: guard
	g = batteryGuardDecision(st, 30, true, true, 10, 280<<20)
	if !g.Active {
		t.Fatalf("below threshold should guard: %+v", g)
	}
	if g.EstShips < 0 {
		t.Fatalf("estimate expected with speed: %+v", g)
	}
	// manual override off
	st.Settings.BatteryGuardOff = true
	g = batteryGuardDecision(st, 10, false, true, 10, 280<<20)
	if g.Active || g.Enabled {
		t.Fatalf("override off must disable: %+v", g)
	}
	// unknown battery: no auto intervention
	st2 := defaultState()
	g = batteryGuardDecision(st2, 0, false, false, 0, 0)
	if g.Active || g.EstShips != -1 {
		t.Fatalf("unknown battery: %+v", g)
	}
}

func TestAcceptanceReportVerdict(t *testing.T) {
	home := t.TempDir()
	st := defaultState()
	// nothing done: not green, blockers mention password
	rep := buildAcceptanceReport(st, home, nil)
	if rep.Green {
		t.Fatal("empty state must not be green")
	}
	joined := strings.Join(rep.Blockers, "\n")
	if !strings.Contains(joined, "Chrome 密碼") {
		t.Fatalf("blockers should mention Chrome password: %s", joined)
	}
	if strings.Contains(rep.Markdown, fakeSecret) {
		t.Fatal("report leaked secret")
	}

	// fully done: one plan packed+acked, passwords done, no bookmarks/QA
	st2 := defaultState()
	st2.PasswordFerry.ChromeDone = true
	st2.PasswordFerry.ChromeCount = 3
	st2.PasswordFerry.EdgeDone = true
	plan := Plan{ID: "p1", Name: "工作文件", Enabled: true, Sources: []string{filepath.Join(home, "Documents")}}
	st2.Plans = []Plan{plan}
	packPath := filepath.Join(t.TempDir(), "p1.ferrypack")
	_ = os.WriteFile(packPath, []byte("pack-bytes"), 0o644)
	sum, _ := hashFile(packPath)
	st2.Packs = []PackRecord{{ID: "pk1", PlanID: "p1", Path: packPath, Size: 10, SHA256: sum, Status: "acked", Wave: 0}}
	st2.Ships = []Ship{{ID: "s1", Status: "cleaned", PackIDs: []string{"pk1"}, TotalSize: 10}}
	rep2 := buildAcceptanceReport(st2, home, nil)
	if !rep2.Green {
		t.Fatalf("all done should be green, blockers=%v", rep2.Blockers)
	}
	if rep2.HashChecked != 1 {
		t.Fatalf("hashChecked=%d", rep2.HashChecked)
	}

	// queued ship blocks green
	st2.Ships = append(st2.Ships, Ship{ID: "s2", Status: "queued", TotalSize: 10})
	rep3 := buildAcceptanceReport(st2, home, nil)
	if rep3.Green {
		t.Fatal("queued ship must block green")
	}
}

func TestInventoryGeneration(t *testing.T) {
	// Stub out the real machine: on Windows the registry is readable, so
	// Note is legitimately "" (no warning) and C:\Windows\Fonts exists.
	// Asserting the non-Windows stub's note here passed on Linux and
	// failed on the Windows CI runner. Deterministic fakes instead.
	origReg, origFonts := registryInventoryFn, systemFontsDir
	registryInventoryFn = func() registryInventory {
		return registryInventory{
			Programs:      []InstalledProgram{{Name: "Fake Program", Version: "1.0", Publisher: "Fake Co"}},
			NetworkDrives: []string{`Z: -> \\server\share`},
			Printers:      []string{"Fake Printer"},
			Note:          "測試用登錄備註",
		}
	}
	systemFontsDir = filepath.Join(t.TempDir(), "no-such-fonts")
	defer func() { registryInventoryFn, systemFontsDir = origReg, origFonts }()

	home := t.TempDir()
	_ = os.MkdirAll(filepath.Join(home, ".vscode", "extensions", "ms-python.python-2026.1.0"), 0o755)
	_ = os.MkdirAll(filepath.Join(home, ".vscode", "extensions", "golang.go-0.44.0"), 0o755)
	codeUser := filepath.Join(home, "AppData", "Roaming", "Code", "User")
	_ = os.MkdirAll(codeUser, 0o755)
	_ = os.WriteFile(filepath.Join(codeUser, "settings.json"), []byte("{}"), 0o644)
	extDir := filepath.Join(home, "AppData", "Local", "Google", "Chrome", "User Data", "Default", "Extensions", "abcdefghijklmnopabcdefghijklmnop", "1.0_0")
	_ = os.MkdirAll(extDir, 0o755)
	_ = os.WriteFile(filepath.Join(extDir, "manifest.json"), []byte(`{"name":"My Extension","version":"1.0"}`), 0o644)
	_ = os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(home, ".ssh"), 0o700)
	_ = os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519"), []byte("not-read"), 0o600)
	_ = os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519.pub"), []byte("pub"), 0o644)

	st := defaultState()
	st.Settings.InventoryDone = map[string]bool{}
	st.Plans = []Plan{{ID: "p1", Name: "設定", Enabled: true, Sources: []string{filepath.Join(codeUser, "settings.json")}}}
	items, note := buildInventory(st, home)
	if note != "測試用登錄備註" {
		t.Fatalf("registry note must propagate, got %q", note)
	}
	byName := map[string]InventoryItem{}
	for _, it := range items {
		byName[it.Name] = it
	}
	for _, want := range []string{"Chrome 密碼（DPAPI 警告）", "Fake Program", `Z: -> \\server\share`, "Fake Printer", "ms-python.python", "golang.go", "VSCode settings.json", "My Extension（abcdefghijklmnopabcdefghijklmnop）", "Git 設定 .gitconfig", "SSH：id_ed25519"} {
		if _, ok := byName[want]; !ok {
			t.Fatalf("inventory missing %q; have %v", want, keysOf(byName))
		}
	}
	if !byName["VSCode settings.json"].InPlan {
		t.Fatal("settings.json should be marked in-plan")
	}
	if !byName["SSH：id_ed25519"].Sensitive {
		t.Fatal("ssh private key must be sensitive")
	}
	blob, _ := json.Marshal(items)
	if strings.Contains(string(blob), "not-read") {
		t.Fatal("ssh content leaked into inventory")
	}
	md := inventoryMarkdown(items, note)
	if !strings.Contains(md, "Chrome 密碼") || strings.Contains(md, fakeSecret) {
		t.Fatal("inventory markdown wrong")
	}
	if parseVSCodeExtensionDir("ms-python.python-2026.1.0") != "ms-python.python" {
		t.Fatal("vscode ext parse")
	}
	if parseChromeExtensionManifest([]byte(`{"name":"__MSG_appName__"}`)) != "" {
		t.Fatal("i18n placeholder must fall back")
	}
}

func keysOf(m map[string]InventoryItem) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
