//go:build windows

// 渡棧 FerryStack v0.1.1 — Windows 11 portable single-exe backup ferry.
// No installer, no account, no network. Data + packing staging default to
// D:\FerryStack (WebView2 DataPath too, avoiding C:); falls back to
// FerryStackData next to the exe with a clear UI note.
package main

import (
	_ "embed"

	"github.com/jchv/go-webview2"
)

//go:embed web/index.html
var indexHTML string

func main() {
	if checkSingleInstance() {
		return
	}
	initApp()

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:    false,
		DataPath: dataDir + `\webview2`,
		WindowOptions: webview2.WindowOptions{
			Title:  "渡棧 FerryStack",
			Width:  1440,
			Height: 920,
			Center: true,
		},
	})
	if w == nil {
		return
	}
	defer w.Destroy()

	setupDropTarget(uintptr(w.Window()))

	_ = w.Bind("ferryCall", func(method, argsJSON string) (string, error) {
		return ferryCall(method, argsJSON), nil
	})
	w.SetHtml(indexHTML)
	w.Run()
}
