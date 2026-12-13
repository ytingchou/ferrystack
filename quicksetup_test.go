package main

// v0.1.2: quick-setup recommended plans, coach event triggers, F1 intents.

import (
	"path/filepath"
	"strings"
	"testing"
)

func quickSetupHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "Desktop", "報告.docx"), []byte(strings.Repeat("重要文件", 200)))
	writeFile(t, filepath.Join(home, "Documents", "筆記.md"), []byte("# 筆記"))
	writeFile(t, filepath.Join(home, "AppData", "Local", "Google", "Chrome", "User Data", "Default", "Bookmarks"), []byte("{}"))
	writeFile(t, filepath.Join(home, "AppData", "Roaming", "Microsoft", "Windows", "Recent", "AutomaticDestinations", "f01b4d95cf55d32a.automaticDestinations-ms"), []byte("pins"))
	return home
}

func TestQuickSetupCreatesRecommendedPlansOnce(t *testing.T) {
	home := quickSetupHome(t)
	st := defaultState()

	preview := quickSetupPreview(st, home)
	if preview.ToCreate != 2 || len(preview.Plans) != 2 {
		t.Fatalf("preview toCreate=%d plans=%+v", preview.ToCreate, preview.Plans)
	}
	if len(preview.Detected) != 2 { // Chrome bookmarks + Quick Access
		t.Fatalf("detected=%+v", preview.Detected)
	}
	if preview.FirstShip.Wave0Files == 0 || preview.FirstShip.TotalSize == 0 || preview.FirstShip.EstimatedShip < 1 {
		t.Fatalf("first ship estimate: %+v", preview.FirstShip)
	}
	// Preview must not mutate state.
	if len(st.Plans) != 0 {
		t.Fatalf("preview mutated state: %+v", st.Plans)
	}

	created, skipped := applyQuickSetup(st, home)
	if len(created) != 2 || len(skipped) != 0 {
		t.Fatalf("created=%d skipped=%v", len(created), skipped)
	}
	if created[0].Template != "rescue" || created[1].Template != "browser" {
		t.Fatalf("created order: %+v", created)
	}
	// Rescue plan includes detected bookmarks + Quick Access.
	joined := strings.Join(created[0].Sources, "|")
	if !strings.Contains(joined, "Bookmarks") || !strings.Contains(joined, "AutomaticDestinations") {
		t.Fatalf("rescue sources missing detected: %v", created[0].Sources)
	}
	if !st.Settings.Checklist["quickSetup"] {
		t.Fatal("quickSetup checklist not set")
	}

	// Second run: nothing new, both skipped.
	created2, skipped2 := applyQuickSetup(st, home)
	if len(created2) != 0 || len(skipped2) != 2 || len(st.Plans) != 2 {
		t.Fatalf("second apply created=%d skipped=%v plans=%d", len(created2), skipped2, len(st.Plans))
	}
	preview2 := quickSetupPreview(st, home)
	if preview2.ToCreate != 0 {
		t.Fatalf("preview after apply toCreate=%d", preview2.ToCreate)
	}
	for _, pv := range preview2.Plans {
		if !pv.Exists || pv.PlanID == "" {
			t.Fatalf("preview plan should exist: %+v", pv)
		}
	}
}

func TestQuickSetupSkipsSameNamePlan(t *testing.T) {
	home := quickSetupHome(t)
	st := defaultState()
	// User already made a plan with the same name but custom template.
	st.Plans = []Plan{{ID: "mine", Name: "救命包", Template: "custom", Sources: []string{home}}}
	created, skipped := applyQuickSetup(st, home)
	if len(created) != 1 || created[0].Template != "browser" {
		t.Fatalf("created=%+v skipped=%v", created, skipped)
	}
	if len(skipped) != 1 || skipped[0] != "rescue" {
		t.Fatalf("skipped=%v", skipped)
	}
}

func TestDetectedMissingFromPlans(t *testing.T) {
	home := quickSetupHome(t)
	st := defaultState()
	if missing := detectedMissingFromPlans(st, home); len(missing) != 2 {
		t.Fatalf("missing before plans: %+v", missing)
	}
	applyQuickSetup(st, home)
	if missing := detectedMissingFromPlans(st, home); len(missing) != 0 {
		t.Fatalf("missing after quick setup: %+v", missing)
	}
}

func TestCoachEventTriggers(t *testing.T) {
	base := func() *State {
		st := defaultState()
		st.Settings.SharedDir = "/shared"
		return st
	}
	cases := []struct {
		name  string
		setup func(*State)
		ctx   coachContext
		want  string
	}{
		{"no plan on plans page", func(st *State) {}, coachContext{Event: "plansPageEmpty", SharedFreeMB: -1}, "no-plan-quick-setup"},
		{"save without sources", func(st *State) { st.Plans = []Plan{{ID: "p", Name: "空計畫"}} },
			coachContext{Event: "planSaveNoSources", PlanName: "空計畫", SharedFreeMB: -1}, "plan-no-sources"},
		{"pack without sources", func(st *State) { st.Plans = []Plan{{ID: "p", Name: "空計畫"}} },
			coachContext{Event: "planPackNoSources", PlanName: "空計畫", SharedFreeMB: -1}, "plan-no-sources"},
		{"ship without shared dir", func(st *State) { st.Settings.SharedDir = "" },
			coachContext{Event: "shipLoadNoShared", SharedFreeMB: -1}, "no-shared-dir"},
		{"scan found bookmarks not in plan", func(st *State) {},
			coachContext{Event: "scanDone", DetectedMissing: []string{"Chrome 書籤（Default）"}, SharedFreeMB: -1}, "detected-not-in-plan"},
		{"manual path repeated", func(st *State) { st.Plans = []Plan{{ID: "p", Name: "x", Sources: []string{"/a"}}} },
			coachContext{Event: "manualPathRepeated", ManualPathAdds: 3, SharedFreeMB: -1}, "manual-path-repeated"},
		{"large files dominate", func(st *State) { st.Plans = []Plan{{ID: "p", Name: "x", Sources: []string{"/a"}}} },
			coachContext{Event: "wavesViewed", LargeRatio: 0.85, SharedFreeMB: -1}, "large-files-dominate"},
		{"pack done queued", func(st *State) {
			st.Packs = []PackRecord{{ID: "pk", Status: "packed"}}
			st.Ships = []Ship{{ID: "s1", Status: "queued"}}
		}, coachContext{Event: "packDone", SharedFreeMB: -1}, "pack-done-load-next"},
		{"ship loaded ack", func(st *State) {
			st.Ships = []Ship{{ID: "s1", Status: "awaiting_ack", LoadedAt: "2026-12-13T00:00:00Z"}}
		}, coachContext{Event: "shipLoaded", SharedFreeMB: -1}, "ship-loaded-ack"},
	}
	for _, tc := range cases {
		st := base()
		tc.setup(st)
		tip := evaluateCoach(st, tc.ctx)
		if tip == nil || tip.ID != tc.want {
			t.Fatalf("%s: tip=%+v want %s", tc.name, tip, tc.want)
		}
		if !strings.HasPrefix(tip.Because, "因為你剛") {
			t.Fatalf("%s: because should start with 因為你剛, got %q", tc.name, tip.Because)
		}
		if tip.ActionLabel == "" || tip.ActionTarget == "" {
			t.Fatalf("%s: tip missing action: %+v", tc.name, tip)
		}
	}
	// Anti-annoyance still applies to new tips: never + mastery + disabled.
	st := base()
	st.Settings.CoachNever["no-plan-quick-setup"] = true
	if tip := evaluateCoach(st, coachContext{Event: "plansPageEmpty", SharedFreeMB: -1}); tip != nil {
		t.Fatalf("never should suppress, got %+v", tip)
	}
	st.Settings.CoachNever = map[string]bool{}
	st.Settings.CoachSeen["no-plan-quick-setup"] = 3
	if tip := evaluateCoach(st, coachContext{Event: "plansPageEmpty", SharedFreeMB: -1}); tip != nil {
		t.Fatalf("mastery should suppress, got %+v", tip)
	}
	st.Settings.CoachSeen = map[string]int{}
	st.Settings.CoachEnabled = false
	if tip := evaluateCoach(st, coachContext{Event: "plansPageEmpty", SharedFreeMB: -1}); tip != nil {
		t.Fatalf("disabled should suppress, got %+v", tip)
	}
	// No broadcast: unknown/idle event with a healthy state yields no tip.
	st = base()
	st.Plans = []Plan{{ID: "p", Name: "救命包", Template: "rescue", Sources: []string{"/a"}}}
	if tip := evaluateCoach(st, coachContext{Event: "appOpened", SharedFreeMB: -1}); tip != nil {
		t.Fatalf("idle event should not broadcast, got %+v", tip)
	}
}

func TestHelpIntentsV012(t *testing.T) {
	cases := map[string]string{
		"快速建立備份":       "快速建立備份",
		"一鍵建立推薦備份":     "快速建立備份",
		"書籤備份":         "書籤",
		"Quick Access": "Quick Access",
		"拖放沒反應":        "拖放",
		"選檔案多選":        "選檔案",
		"第一船送什麼":       "第一船",
		"ACK 回執":       "ACK",
	}
	for q, want := range cases {
		results := helpSearch(q)
		if len(results) == 0 || !strings.Contains(results[0].Title, want) {
			t.Fatalf("help %q: %+v want title containing %q", q, results, want)
		}
		if results[0].Target == "" {
			t.Fatalf("help %q missing target", q)
		}
	}
	if got := helpSearch("快速建立備份")[0].Target; got != "quickSetup" {
		t.Fatalf("quick setup help target=%q", got)
	}
}
