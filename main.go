//go:build windows

// ReturnStack 回棧 v0.2 — Windows 11 portable single exe.
// No installer, no account, no network: state lives next to the exe in
// ReturnStackData\state.json (atomic writes), UI is embedded HTML rendered
// by the built-in WebView2 runtime.
package main

import (
	_ "embed"
	"encoding/json"
	"os"

	"github.com/jchv/go-webview2"
)

//go:embed web/index.html
var indexHTML string

const windowTitle = "回棧 ReturnStack"

func main() {
	if checkSingleInstance() {
		return
	}
	dataDir = resolveDataDir()

	startHidden := false
	for _, a := range os.Args[1:] {
		if a == "--tray" {
			startHidden = true
		}
	}

	startTray()

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:    false,
		DataPath: dataDir + `\webview2`,
		WindowOptions: webview2.WindowOptions{
			Title:  windowTitle,
			Width:  1280,
			Height: 820,
			Center: true,
		},
	})
	if w == nil {
		// WebView2 runtime missing (very unusual on Windows 11).
		notify("回棧 ReturnStack", "找不到 WebView2 runtime，請確認 Microsoft Edge 已安裝。")
		return
	}
	defer w.Destroy()

	onQuit = func() { w.Terminate() }
	subclassMainWindow(uintptr(w.Window()))

	// --- JS bridge (all return (string, error) -> JS Promise) ---
	_ = w.Bind("rsLoad", func() (string, error) { return loadState() })
	_ = w.Bind("rsSave", func(content string) (string, error) { return saveState(content) })
	_ = w.Bind("rsExport", func(kind, content string) (string, error) { return exportFile(kind, content) })
	_ = w.Bind("rsNotify", func(title, body string) (string, error) { return notify(title, body) })
	_ = w.Bind("rsSetAutostart", func(on bool) (string, error) { return setAutostart(on) })
	_ = w.Bind("rsInfo", func() (string, error) {
		info := map[string]interface{}{
			"dataDir":   dataDir,
			"exePath":   exePath,
			"autostart": autostartEnabled(),
			"hotkeyOK":  hotkeyOK,
			"version":   "0.2.0",
		}
		b, err := json.Marshal(info)
		return string(b), err
	})
	_ = w.Bind("rsScanVSCode", func(customPath string) (string, error) { return scanVSCodeBackups(customPath) })
	_ = w.Bind("rsHide", func() (string, error) {
		procShowWindow.Call(mainHWND, swHide)
		return "ok", nil
	})

	w.SetHtml(indexHTML)

	if startHidden {
		// Started from the Startup folder: go straight to the tray.
		// (A brief flash is possible before the first paint; see README.)
		procShowWindow.Call(uintptr(w.Window()), swHide)
	}

	w.Run()
}
