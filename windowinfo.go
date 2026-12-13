package main

// Foreground-window info stored on a context when it is pushed onto the
// stack (v0.3 前景視窗還原). Only the window title and process name are kept,
// in the local state file only — never sent anywhere. This file is
// platform-independent so serialization and match scoring are unit-testable;
// the actual Win32 calls live in window_windows.go.

import (
	"encoding/json"
	"strings"
)

type windowInfo struct {
	HWND       uintptr `json:"hwnd"`
	Title      string  `json:"title"`
	Process    string  `json:"process"` // e.g. Code.exe
	CapturedAt int64   `json:"capturedAt"`
	Found      bool    `json:"found"`
}

type windowRestoreResult struct {
	OK           bool   `json:"ok"`
	Reason       string `json:"reason,omitempty"` // honest failure explanation
	MatchedTitle string `json:"matchedTitle,omitempty"`
	Process      string `json:"process,omitempty"`
}

func (w windowInfo) marshal() (string, error) {
	b, err := json.Marshal(w)
	return string(b), err
}

func (r windowRestoreResult) marshal() (string, error) {
	b, err := json.Marshal(r)
	return string(b), err
}

func parseWindowInfo(s string) (windowInfo, error) {
	var w windowInfo
	err := json.Unmarshal([]byte(s), &w)
	return w, err
}

// friendlyProcessName maps common exe names to what the user calls the app.
func friendlyProcessName(process string) string {
	switch strings.ToLower(process) {
	case "code.exe":
		return "VSCode"
	case "code - insiders.exe":
		return "VSCode Insiders"
	case "ms-teams.exe", "teams.exe":
		return "Teams"
	case "outlook.exe":
		return "Outlook"
	case "chrome.exe":
		return "Chrome"
	case "msedge.exe":
		return "Edge"
	case "explorer.exe":
		return "檔案總管"
	case "windowsterminal.exe":
		return "Windows Terminal"
	case "powerpnt.exe":
		return "PowerPoint"
	case "excel.exe":
		return "Excel"
	case "winword.exe":
		return "Word"
	}
	return strings.TrimSuffix(process, ".exe")
}

// windowLabel is the short "來自 VSCode · 專案名" text shown on stack cards.
func windowLabel(w windowInfo) string {
	if !w.Found {
		return ""
	}
	app := friendlyProcessName(w.Process)
	title := strings.TrimSpace(w.Title)
	// VS Code titles look like "file.ts - 專案名 - Visual Studio Code";
	// the middle segment is the workspace/folder the user recognises.
	if app == "VSCode" || app == "VSCode Insiders" {
		parts := strings.Split(title, " - ")
		if len(parts) >= 3 {
			title = parts[len(parts)-2]
		} else if len(parts) == 2 {
			title = parts[0]
		}
	}
	if title == "" {
		return app
	}
	r := []rune(title)
	if len(r) > 28 {
		title = string(r[:28]) + "…"
	}
	if app == "" {
		return title
	}
	return app + " · " + title
}

// scoreWindowMatch rates a candidate window against the recorded one when
// the original hwnd is gone (window closed/reopened). Higher is better;
// 0 means "not the same app at all".
func scoreWindowMatch(want windowInfo, candTitle, candProcess string) int {
	if want.Process != "" && !strings.EqualFold(want.Process, candProcess) {
		return 0
	}
	score := 10 // same process
	wt := strings.TrimSpace(want.Title)
	ct := strings.TrimSpace(candTitle)
	switch {
	case wt != "" && wt == ct:
		score += 100
	case wt != "" && ct != "" && (strings.Contains(ct, wt) || strings.Contains(wt, ct)):
		score += 50
	case wt != "" && ct != "":
		// Same app, different document: still a plausible landing spot,
		// but only used when nothing better exists.
		score += 5
	}
	return score
}
