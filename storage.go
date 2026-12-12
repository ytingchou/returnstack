package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// dataDir is resolved once at startup: <exe dir>\ReturnStackData when that
// folder is writable, otherwise %USERPROFILE%\Documents\ReturnStackData.
var dataDir string
var exePath string

func resolveDataDir() string {
	exe, err := os.Executable()
	if err == nil {
		exePath = exe
		candidate := filepath.Join(filepath.Dir(exe), "ReturnStackData")
		if probeWritable(candidate) {
			return candidate
		}
	}
	home, _ := os.UserHomeDir()
	fallback := filepath.Join(home, "Documents", "ReturnStackData")
	_ = os.MkdirAll(fallback, 0o755)
	return fallback
}

func probeWritable(dir string) bool {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false
	}
	probe := filepath.Join(dir, ".write-probe")
	f, err := os.OpenFile(probe, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return false
	}
	_, werr := f.WriteString("ok")
	cerr := f.Close()
	_ = os.Remove(probe)
	return werr == nil && cerr == nil
}

func statePath() string { return filepath.Join(dataDir, "state.json") }

// loadState returns the saved JSON state, falling back to the .bak copy when
// the main file is missing or unreadable. Empty string means first run.
func loadState() (string, error) {
	for _, p := range []string{statePath(), statePath() + ".bak"} {
		b, err := os.ReadFile(p)
		if err == nil && len(b) > 0 {
			return string(b), nil
		}
	}
	return "", nil
}

// saveState writes atomically: tmp file in the same directory, fsync, keep
// the previous file as .bak, then rename over state.json. A forced Windows
// reboot mid-write therefore leaves either the old or the new complete file.
func saveState(content string) (string, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return "", err
	}
	tmp := statePath() + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if _, err := os.Stat(statePath()); err == nil {
		_ = copyFile(statePath(), statePath()+".bak")
	}
	if err := os.Rename(tmp, statePath()); err != nil {
		return "", err
	}
	return time.Now().Format("15:04:05"), nil
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o644)
}

// exportFile writes an export (json or md) into ReturnStackData\exports and
// returns the full path so the UI can show the user where it went.
func exportFile(kind, content string) (string, error) {
	dir := filepath.Join(dataDir, "exports")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	ext := "json"
	if kind == "md" {
		ext = "md"
	}
	name := fmt.Sprintf("ReturnStack-%s.%s", time.Now().Format("20060102-150405"), ext)
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return "", err
	}
	return path, nil
}
