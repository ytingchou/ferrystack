package main

// Detection of browser bookmarks (all Chrome/Edge profiles) and Windows
// Quick Access data. Platform-independent: given a home directory, returns
// only paths that actually exist, so templates never hard-code dead paths.

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type DetectedSource struct {
	Label    string `json:"label"`
	Path     string `json:"path"`
	Kind     string `json:"kind"` // bookmark | quickaccess
	Size     int64  `json:"size"`
	Modified string `json:"modified,omitempty"`
}

var browsers = []struct {
	Name     string
	UserData []string // relative to home
}{
	{"Chrome", []string{"AppData", "Local", "Google", "Chrome", "User Data"}},
	{"Edge", []string{"AppData", "Local", "Microsoft", "Edge", "User Data"}},
}

// browserBookmarkPaths finds Bookmarks (and Bookmarks.bak) in every profile
// (Default, Profile 1, Profile 2, ...) of Chrome and Edge. browserName
// filters to one browser when non-empty ("Chrome" / "Edge").
func browserBookmarkPaths(home, browserName string) []DetectedSource {
	var out []DetectedSource
	for _, b := range browsers {
		if browserName != "" && !strings.EqualFold(b.Name, browserName) {
			continue
		}
		userData := filepath.Join(append([]string{home}, b.UserData...)...)
		entries, err := os.ReadDir(userData)
		if err != nil {
			continue // browser not installed / no profile data
		}
		var profiles []string
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			if e.Name() == "Default" || strings.HasPrefix(e.Name(), "Profile ") {
				profiles = append(profiles, e.Name())
			}
		}
		sort.Strings(profiles)
		for _, profile := range profiles {
			for _, file := range []string{"Bookmarks", "Bookmarks.bak"} {
				p := filepath.Join(userData, profile, file)
				info, err := os.Stat(p)
				if err != nil || info.IsDir() {
					continue
				}
				label := b.Name + " 書籤（" + profile + "）"
				if file == "Bookmarks.bak" {
					label = b.Name + " 書籤備份（" + profile + "）"
				}
				out = append(out, DetectedSource{
					Label: label, Path: p, Kind: "bookmark",
					Size: info.Size(), Modified: info.ModTime().Format(time.RFC3339),
				})
			}
		}
	}
	return out
}

// Quick Access pinned items live in AutomaticDestinations (the
// f01b4d95cf55d32a.automaticDestinations-ms file), jump lists in
// CustomDestinations. Both are opaque binary formats: we back up and
// restore the folders whole, without parsing them. Recent\*.lnk shortcuts
// are deliberately not included by default: they are numerous, mostly
// stale, and the pins (the valuable part) are already in
// AutomaticDestinations. Users can add the Recent folder manually.
func quickAccessPaths(home string) []DetectedSource {
	recent := filepath.Join(home, "AppData", "Roaming", "Microsoft", "Windows", "Recent")
	var out []DetectedSource
	for _, d := range []struct{ dir, label string }{
		{"AutomaticDestinations", "快速存取釘選（AutomaticDestinations）"},
		{"CustomDestinations", "快速存取跳躍清單（CustomDestinations）"},
	} {
		p := filepath.Join(recent, d.dir)
		info, err := os.Stat(p)
		if err != nil || !info.IsDir() {
			continue
		}
		var size int64
		var last time.Time
		_ = filepath.WalkDir(p, func(_ string, e os.DirEntry, err error) error {
			if err == nil && !e.IsDir() {
				if fi, err := e.Info(); err == nil {
					size += fi.Size()
					if fi.ModTime().After(last) {
						last = fi.ModTime()
					}
				}
			}
			return nil
		})
		ds := DetectedSource{Label: d.label, Path: p, Kind: "quickaccess", Size: size}
		if !last.IsZero() {
			ds.Modified = last.Format(time.RFC3339)
		}
		out = append(out, ds)
	}
	return out
}

// detectedPaths is the api-facing helper: kind = chrome|edge|quickaccess|all.
func detectedPaths(home, kind string) []DetectedSource {
	switch strings.ToLower(kind) {
	case "chrome":
		return browserBookmarkPaths(home, "Chrome")
	case "edge":
		return browserBookmarkPaths(home, "Edge")
	case "quickaccess":
		return quickAccessPaths(home)
	default:
		out := browserBookmarkPaths(home, "")
		return append(out, quickAccessPaths(home)...)
	}
}

func detectedSourcePaths(home, kind string) []string {
	var paths []string
	for _, d := range detectedPaths(home, kind) {
		paths = append(paths, d.Path)
	}
	return paths
}
