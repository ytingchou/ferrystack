package main

// 程式與設定搬家清單：檔案搬過去了，程式和設定沒搬，新電腦還是不能
// 開工。這裡產生可勾選、可匯出的清單。登錄讀取在 win32.go（advapi32
// syscall，無 cgo），非 Windows 回傳空清單並誠實標示；檔案型偵測
// （VSCode/瀏覽器 extensions、字型、輸入法詞彙等）平台無關可測。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type InventoryItem struct {
	ID        string `json:"id"`
	Category  string `json:"category"`
	Name      string `json:"name"`
	Detail    string `json:"detail,omitempty"`
	Path      string `json:"path,omitempty"` // 適用時可一鍵加入計畫來源
	InPlan    bool   `json:"inPlan"`
	Done      bool   `json:"done"`
	Sensitive bool   `json:"sensitive,omitempty"`
	Note      string `json:"note,omitempty"`
}

type InstalledProgram struct {
	Name      string `json:"name"`
	Version   string `json:"version,omitempty"`
	Publisher string `json:"publisher,omitempty"`
}

type registryInventory struct {
	Programs      []InstalledProgram
	NetworkDrives []string // "Z: -> \\\\server\\share"
	Printers      []string
	Note          string // 誠實標示讀不到的部分
}

func inventoryID(category, name string) string {
	h := sha256.Sum256([]byte(category + "|" + name))
	return hex.EncodeToString(h[:])[:12]
}

// parseVSCodeExtensionDir: "publisher.name-1.2.3" -> "publisher.name"
func parseVSCodeExtensionDir(dir string) string {
	// Strip trailing -<version> where version starts with a digit.
	if i := strings.LastIndex(dir, "-"); i > 0 && i+1 < len(dir) && dir[i+1] >= '0' && dir[i+1] <= '9' {
		return dir[:i]
	}
	return dir
}

// parseChromeExtensionManifest extracts a human name; __MSG_xxx__ i18n
// placeholders are not resolvable without _locales, so return "" then.
func parseChromeExtensionManifest(data []byte) string {
	var m struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(data, &m) != nil {
		return ""
	}
	if strings.HasPrefix(m.Name, "__MSG_") {
		return ""
	}
	return m.Name
}

// registryInventoryFn and systemFontsDir are vars so tests can stub out
// the real machine: on a Windows CI runner the registry is readable, so
// Note is legitimately "" (no warning) and C:\Windows\Fonts exists —
// a test asserting the non-Windows stub's note, or depending on the
// runner's installed programs/fonts, fails there while passing on Linux.
var registryInventoryFn = readRegistryInventory
var systemFontsDir = `C:\Windows\Fonts`

func buildInventory(st *State, home string) ([]InventoryItem, string) {
	var items []InventoryItem
	reg := registryInventoryFn()
	add := func(cat, name, detail, path, note string, sensitive bool) {
		it := InventoryItem{
			ID: inventoryID(cat, name), Category: cat, Name: name,
			Detail: detail, Path: path, Note: note, Sensitive: sensitive,
		}
		if path != "" {
			it.InPlan = planSourcesContain(st, []string{path})
		}
		it.Done = st.Settings.InventoryDone[it.ID]
		items = append(items, it)
	}

	// Chrome 密碼 DPAPI 警告永遠在清單最前
	pf := st.PasswordFerry
	pwDetail := "尚未完成加密渡送"
	if pf.ChromeDone {
		pwDetail = fmt.Sprintf("已加密渡送 %d 筆", pf.ChromeCount)
	}
	add("必查", "Chrome 密碼（DPAPI 警告）",
		pwDetail+"。Login Data 受 Windows DPAPI 綁定，複製檔案到新電腦解不開，必須走匯出 CSV → 加密渡送 → 新電腦匯入流程。",
		"", "到「搬家完成」頁操作；絕不明文上共用碟", true)

	// 已安裝程式（登錄）
	for _, p := range reg.Programs {
		detail := strings.TrimSpace(p.Version + " " + p.Publisher)
		add("已安裝程式", p.Name, detail, "", "新電腦重新安裝；設定檔另見下方各項", false)
	}
	// VSCode
	extDir := filepath.Join(home, ".vscode", "extensions")
	if entries, err := os.ReadDir(extDir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				add("VSCode Extensions", parseVSCodeExtensionDir(e.Name()), e.Name(), "", "新電腦用 code --install-extension 安裝", false)
			}
		}
	}
	for _, f := range []struct{ label, rel string }{
		{"VSCode settings.json", filepath.Join("AppData", "Roaming", "Code", "User", "settings.json")},
		{"VSCode keybindings.json", filepath.Join("AppData", "Roaming", "Code", "User", "keybindings.json")},
		{"VSCode snippets", filepath.Join("AppData", "Roaming", "Code", "User", "snippets")},
	} {
		p := filepath.Join(home, f.rel)
		if _, err := os.Stat(p); err == nil {
			add("VSCode 設定", f.label, p, p, "", false)
		}
	}
	// Chrome/Edge extensions
	for _, b := range browsers {
		userData := filepath.Join(append([]string{home}, b.UserData...)...)
		profiles, _ := os.ReadDir(userData)
		for _, prof := range profiles {
			if !prof.IsDir() || (prof.Name() != "Default" && !strings.HasPrefix(prof.Name(), "Profile ")) {
				continue
			}
			extRoot := filepath.Join(userData, prof.Name(), "Extensions")
			exts, err := os.ReadDir(extRoot)
			if err != nil {
				continue
			}
			for _, ext := range exts {
				if !ext.IsDir() {
					continue
				}
				name := ""
				vers, _ := os.ReadDir(filepath.Join(extRoot, ext.Name()))
				for _, v := range vers {
					data, err := os.ReadFile(filepath.Join(extRoot, ext.Name(), v.Name(), "manifest.json"))
					if err == nil {
						name = parseChromeExtensionManifest(data)
						if name != "" {
							break
						}
					}
				}
				label := ext.Name()
				if name != "" {
					label = name + "（" + ext.Name() + "）"
				}
				add(b.Name+" Extensions", label, prof.Name(), "", "新電腦從 Chrome 線上應用程式商店重裝；擴充功能資料不一定能搬", false)
			}
		}
	}
	// Git / SSH
	if p := filepath.Join(home, ".gitconfig"); fileExists(p) {
		add("開發設定", "Git 設定 .gitconfig", p, p, "", false)
	}
	sshDir := filepath.Join(home, ".ssh")
	if entries, err := os.ReadDir(sshDir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			sensitive := !strings.HasSuffix(e.Name(), ".pub") && e.Name() != "known_hosts"
			add("開發設定", "SSH："+e.Name(), "只列檔名，不讀內容", filepath.Join(sshDir, e.Name()),
				"私鑰/設定視為敏感，建議只進憑證保險箱加密計畫", sensitive)
		}
	}
	// 網路磁碟機 / 印表機（登錄）
	for _, nd := range reg.NetworkDrives {
		add("網路磁碟機", nd, "", "", "新電腦重新對應；注意共用碟配額與權限", false)
	}
	for _, pr := range reg.Printers {
		add("印表機", pr, "", "", "新電腦重新安裝驅動/新增印表機", false)
	}
	// 字型
	fontDirs := []string{
		filepath.Join(home, "AppData", "Local", "Microsoft", "Windows", "Fonts"),
		systemFontsDir,
	}
	seenFont := map[string]bool{}
	for i, fd := range fontDirs {
		entries, err := os.ReadDir(fd)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || seenFont[strings.ToLower(e.Name())] {
				continue
			}
			seenFont[strings.ToLower(e.Name())] = true
			// 只列使用者字型目錄的可加入路徑；系統字型只列名。
			// 用索引判斷而非路徑含 "AppData"：TempDir 等路徑也可能含之。
			path := ""
			if i == 0 {
				path = filepath.Join(fd, e.Name())
			}
			add("字型", e.Name(), fd, path, "", false)
		}
	}
	// 輸入法自訂詞彙（微軟注音/新注音/倉頡等常見位置，偵測到才列）
	imeCandidates := []string{
		filepath.Join(home, "AppData", "Roaming", "Microsoft", "Ime", "15.0", "IMETC", "UserDict.dat"),
		filepath.Join(home, "AppData", "Local", "Microsoft", "Windows", "INetCache", "UserDict.dat"),
		filepath.Join(home, "AppData", "Roaming", "Microsoft", "InputMethod", "Chs", "UserDict.dat"),
	}
	for _, p := range imeCandidates {
		if fileExists(p) {
			add("輸入法", "輸入法自訂詞彙 "+filepath.Base(filepath.Dir(p)), p, p, "還原後可能需重啟輸入法/重新登入", false)
		}
	}
	// Outlook 簽名
	sigDir := filepath.Join(home, "AppData", "Roaming", "Microsoft", "Signatures")
	if entries, err := os.ReadDir(sigDir); err == nil && len(entries) > 0 {
		add("Office", "Outlook 簽名", sigDir, sigDir, "", false)
	}

	sort.SliceStable(items, func(a, b int) bool {
		if items[a].Category != items[b].Category {
			return items[a].Category < items[b].Category
		}
		return items[a].Name < items[b].Name
	})
	if items == nil {
		items = []InventoryItem{}
	}
	return items, reg.Note
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func inventoryMarkdown(items []InventoryItem, note string) string {
	var b strings.Builder
	b.WriteString("# 渡棧 FerryStack 程式與設定搬家清單\n\n")
	if note != "" {
		b.WriteString("> " + note + "\n\n")
	}
	cat := ""
	for _, it := range items {
		if it.Category != cat {
			cat = it.Category
			b.WriteString("\n## " + cat + "\n\n")
		}
		mark := " "
		if it.Done {
			mark = "x"
		}
		line := fmt.Sprintf("- [%s] %s", mark, it.Name)
		if it.Detail != "" {
			line += " — " + it.Detail
		}
		if it.Path != "" {
			if it.InPlan {
				line += "（已納入計畫來源）"
			} else {
				line += "（未納入計畫來源）"
			}
		}
		if it.Note != "" {
			line += "。" + it.Note
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("\n> 本清單不含任何密碼內容。SSH 私鑰只列檔名。\n")
	return b.String()
}
