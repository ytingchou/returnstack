package main

// Read-only scanner for VS Code Hot Exit backups (%APPDATA%\Code\Backups).
// Layout: Backups/<workspaceId>/<scheme>/<fileHash>, plus workspaces.json.
// Each backup file starts with a preamble line "<resourceURI> <jsonMeta>\n"
// followed by the tab content. Parsing is conservative: a first line is only
// treated as metadata when it clearly looks like a resource URI / path, so
// real content is never swallowed. Nothing here writes to VS Code's folders.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	utf16pkg "unicode/utf16"
	"unicode/utf8"
)

const vscodeMaxBytes = 2 << 20 // 2 MiB

type vscodeItem struct {
	ID            string `json:"id"`
	Hash          string `json:"hash"`
	Title         string `json:"title"`
	Scheme        string `json:"scheme"`
	OriginalPath  string `json:"originalPath"`
	Workspace     string `json:"workspace"`
	WorkspacePath string `json:"workspacePath"`
	BackupPath    string `json:"backupPath"`
	SourceLabel   string `json:"sourceLabel"`
	ModifiedAt    int64  `json:"modifiedAt"`
	Size          int64  `json:"size"`
	Chars         int    `json:"chars"`
	Preview       string `json:"preview"`
	Body          string `json:"body"`
	SkipReason    string `json:"skipReason,omitempty"`
}

type vscodeRoot struct {
	Label  string `json:"label"`
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
	Count  int    `json:"count"`
}

type vscodeScanResult struct {
	Roots     []vscodeRoot `json:"roots"`
	Items     []vscodeItem `json:"items"`
	Errors    []string     `json:"errors"`
	ScannedAt int64        `json:"scannedAt"`
}

// backupRoots resolves which Backups folders to look at: a custom path
// (portable VS Code) or the standard Code + Code - Insiders locations.
func backupRoots(customPath string) []vscodeRoot {
	if strings.TrimSpace(customPath) != "" {
		return []vscodeRoot{{Label: "自訂路徑", Path: normalizeBackupsPath(customPath)}}
	}
	appData := os.Getenv("APPDATA")
	if appData == "" {
		if cfg, err := os.UserConfigDir(); err == nil {
			appData = cfg
		}
	}
	return []vscodeRoot{
		{Label: "VS Code", Path: filepath.Join(appData, "Code", "Backups")},
		{Label: "VS Code Insiders", Path: filepath.Join(appData, "Code - Insiders", "Backups")},
	}
}

// scanVSCodeBackups is the bridge entry point. customPath may be empty
// (auto-detect Code + Code - Insiders), a Backups folder, or its parent
// (portable VS Code data folder).
func scanVSCodeBackups(customPath string) (string, error) {
	res := scanBackupRoots(backupRoots(customPath))
	b, err := json.Marshal(res)
	return string(b), err
}

func normalizeBackupsPath(p string) string {
	p = strings.Trim(strings.TrimSpace(p), "\"'")
	p = os.ExpandEnv(p)
	if strings.EqualFold(filepath.Base(p), "Backups") {
		return p
	}
	if st, err := os.Stat(filepath.Join(p, "Backups")); err == nil && st.IsDir() {
		return filepath.Join(p, "Backups")
	}
	return p
}

func scanBackupRoots(roots []vscodeRoot) vscodeScanResult {
	res := vscodeScanResult{Roots: roots, Items: []vscodeItem{}, Errors: []string{}, ScannedAt: time.Now().UnixMilli()}
	for i := range res.Roots {
		root := &res.Roots[i]
		st, err := os.Stat(root.Path)
		if err != nil || !st.IsDir() {
			root.Exists = false
			continue
		}
		root.Exists = true
		wsNames := readWorkspacesJSON(filepath.Join(root.Path, "workspaces.json"))
		items, errs := scanOneBackupsRoot(root.Label, root.Path, wsNames)
		root.Count = len(items)
		res.Items = append(res.Items, items...)
		res.Errors = append(res.Errors, errs...)
	}
	sort.SliceStable(res.Items, func(a, b int) bool {
		return res.Items[a].ModifiedAt > res.Items[b].ModifiedAt
	})
	return res
}

// backupFileRef is one backup file found by directory listing only
// (metadata, no content read) — the guard scan uses these so its periodic
// checks stay cheap.
type backupFileRef struct {
	Label         string
	WorkspaceID   string
	WorkspacePath string
	Scheme        string
	Path          string
	Size          int64
	ModifiedAt    int64
}

// listBackupFiles enumerates backup files under one root without reading
// their contents.
func listBackupFiles(label, root string, wsNames map[string]string) ([]backupFileRef, []string) {
	var refs []backupFileRef
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, []string{fmt.Sprintf("%s：讀不到 %s（%v）", label, root, err)}
	}
	// Normal layout: root/<workspaceId>/<scheme>/<file>.
	// Also tolerate root itself being a workspace folder (root/<scheme>/<file>).
	type wsDir struct{ id, path string }
	var workspaces []wsDir
	if hasSchemeDirs(root) {
		workspaces = append(workspaces, wsDir{id: filepath.Base(root), path: root})
	} else {
		for _, e := range entries {
			if e.IsDir() {
				workspaces = append(workspaces, wsDir{id: e.Name(), path: filepath.Join(root, e.Name())})
			}
		}
	}
	for _, ws := range workspaces {
		schemes, err := os.ReadDir(ws.path)
		if err != nil {
			continue
		}
		for _, se := range schemes {
			if !se.IsDir() {
				continue
			}
			scheme := se.Name()
			files, err := os.ReadDir(filepath.Join(ws.path, scheme))
			if err != nil {
				continue
			}
			for _, fe := range files {
				if fe.IsDir() {
					continue
				}
				full := filepath.Join(ws.path, scheme, fe.Name())
				ref := backupFileRef{
					Label: label, WorkspaceID: ws.id, WorkspacePath: wsNames[ws.id],
					Scheme: scheme, Path: full,
				}
				if info, err := fe.Info(); err == nil {
					ref.Size = info.Size()
					ref.ModifiedAt = info.ModTime().UnixMilli()
				}
				refs = append(refs, ref)
			}
		}
	}
	return refs, nil
}

func scanOneBackupsRoot(label, root string, wsNames map[string]string) ([]vscodeItem, []string) {
	refs, errs := listBackupFiles(label, root, wsNames)
	var items []vscodeItem
	for _, ref := range refs {
		item, err := parseBackupFile(ref.Label, ref.WorkspaceID, ref.WorkspacePath, ref.Scheme, ref.Path)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s：%v", ref.Path, err))
			continue
		}
		items = append(items, item)
	}
	return items, errs
}

func hasSchemeDirs(dir string) bool {
	for _, s := range []string{"untitled", "file"} {
		if st, err := os.Stat(filepath.Join(dir, s)); err == nil && st.IsDir() {
			return true
		}
	}
	return false
}

func parseBackupFile(label, workspaceID, workspacePath, scheme, path string) (vscodeItem, error) {
	info, err := os.Stat(path)
	if err != nil {
		return vscodeItem{}, err
	}
	item := vscodeItem{
		Scheme:        scheme,
		WorkspacePath: workspacePath,
		Workspace:     workspaceDisplayName(workspacePath),
		BackupPath:    path,
		SourceLabel:   label,
		ModifiedAt:    info.ModTime().UnixMilli(),
		Size:          info.Size(),
	}
	if info.Size() > vscodeMaxBytes {
		item.Title = filepath.Base(path)
		item.SkipReason = fmt.Sprintf("檔案過大（%.1f MB，超過 2 MB 上限），已跳過", float64(info.Size())/(1<<20))
		item.Hash = dedupHash(workspaceID, scheme, path, "")
		item.ID = item.Hash[:16]
		return item, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return vscodeItem{}, err
	}
	text, ok := decodeText(raw)
	if !ok {
		item.Title = filepath.Base(path)
		item.SkipReason = "看起來是二進位內容，已跳過"
		item.Hash = dedupHash(workspaceID, scheme, path, "")
		item.ID = item.Hash[:16]
		return item, nil
	}
	original, body := splitPreamble(text, scheme)
	item.OriginalPath = original
	item.Body = body
	item.Chars = utf8.RuneCountInString(body)
	item.Preview = previewOf(body, 4, 300)
	item.Title = titleFor(scheme, original, body)
	if strings.TrimSpace(body) == "" {
		item.SkipReason = "空內容，已跳過"
	}
	item.Hash = dedupHash(workspaceID, scheme, firstNonEmpty(original, path), body)
	item.ID = item.Hash[:16]
	return item, nil
}

func dedupHash(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:])
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// decodeText handles UTF-8 (with/without BOM) and UTF-16LE/BE (with BOM, or
// BOM-less LE detected by NUL pattern). Returns ok=false for binary data.
func decodeText(raw []byte) (string, bool) {
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		return decodeUTF16(raw[2:], true), true
	}
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		return decodeUTF16(raw[2:], false), true
	}
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		raw = raw[3:]
	}
	if looksUTF16LE(raw) {
		return decodeUTF16(raw, true), true
	}
	// Binary check: NUL bytes or lots of invalid UTF-8.
	nul := 0
	for _, b := range raw {
		if b == 0 {
			nul++
		}
	}
	if nul > 0 {
		return "", false
	}
	if !utf8.Valid(raw) {
		// Tolerate a few bad bytes (replace them), reject mostly-binary.
		bad := 0
		for i := 0; i < len(raw); {
			r, size := utf8.DecodeRune(raw[i:])
			if r == utf8.RuneError && size == 1 {
				bad++
			}
			i += size
		}
		if len(raw) > 0 && bad*10 > len(raw) {
			return "", false
		}
		return strings.ToValidUTF8(string(raw), "�"), true
	}
	return string(raw), true
}

func looksUTF16LE(raw []byte) bool {
	if len(raw) < 4 || len(raw)%2 != 0 {
		return false
	}
	odd, total := 0, 0
	for i := 1; i < len(raw) && total < 200; i += 2 {
		total++
		if raw[i] == 0 {
			odd++
		}
	}
	return total > 0 && odd*100/total > 60
}

func decodeUTF16(raw []byte, littleEndian bool) string {
	u16 := make([]uint16, 0, len(raw)/2)
	for i := 0; i+1 < len(raw); i += 2 {
		if littleEndian {
			u16 = append(u16, uint16(raw[i])|uint16(raw[i+1])<<8)
		} else {
			u16 = append(u16, uint16(raw[i])<<8|uint16(raw[i+1]))
		}
	}
	return string(utf16pkg.Decode(u16))
}

var (
	// file:///c%3A/Users/... or untitled:Untitled-1, optionally + " {json}"
	preambleURIRe = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9+.-]*):(\S+)(?:\s+(\{.*\}))?\s*$`)
	winPathRe     = regexp.MustCompile(`^[a-zA-Z]:[\\/].+`)
	untitledRe    = regexp.MustCompile(`(?i)^untitled(-\d+)?(\..+)?$`)
)

// splitPreamble separates the metadata first line from the content.
// Conservative: only strips the first line when it clearly is metadata.
func splitPreamble(text, scheme string) (original, body string) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	nl := strings.Index(text, "\n")
	if nl < 0 {
		// Single line: only metadata if it parses as a URI preamble,
		// otherwise it is the whole (one-line) tab content.
		if orig, ok := parsePreambleLine(strings.TrimSpace(text)); ok {
			return orig, ""
		}
		return "", text
	}
	first := strings.TrimSpace(text[:nl])
	rest := text[nl+1:]
	if orig, ok := parsePreambleLine(first); ok {
		return orig, rest
	}
	// Older/plain formats: first line is a bare Windows path or untitled name.
	if scheme == "file" && winPathRe.MatchString(first) {
		return first, rest
	}
	if scheme == "untitled" && untitledRe.MatchString(first) {
		return first, rest
	}
	return "", text
}

func parsePreambleLine(line string) (string, bool) {
	m := preambleURIRe.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	scheme := strings.ToLower(m[1])
	switch scheme {
	case "untitled", "file", "vscode-userdata", "vscode-remote", "inmemory":
	default:
		return "", false
	}
	// If a meta part exists it must be valid JSON, otherwise this is
	// probably real content that happens to start with a URI.
	if m[3] != "" && !json.Valid([]byte(m[3])) {
		return "", false
	}
	raw := m[1] + ":" + m[2]
	if scheme == "file" {
		if u, err := url.Parse(raw); err == nil && u.Path != "" {
			p, err := url.PathUnescape(u.Path)
			if err == nil {
				// /c:/Users/... -> c:\Users\...
				p = strings.TrimPrefix(p, "/")
				return filepath.FromSlash(p), true
			}
		}
	}
	if scheme == "untitled" {
		name := strings.TrimPrefix(m[2], "/")
		if un, err := url.PathUnescape(name); err == nil {
			name = un
		}
		return name, true
	}
	return raw, true
}

func titleFor(scheme, original, body string) string {
	if original != "" && scheme == "file" {
		return filepath.Base(original)
	}
	if original != "" && !untitledRe.MatchString(original) {
		return original
	}
	for _, line := range strings.Split(body, "\n") {
		t := strings.TrimSpace(strings.TrimLeft(line, "# "))
		if t != "" {
			r := []rune(t)
			if len(r) > 42 {
				r = r[:42]
			}
			return string(r)
		}
	}
	if original != "" {
		return original
	}
	return "（未命名分頁）"
}

func previewOf(body string, maxLines, maxChars int) string {
	lines := strings.Split(body, "\n")
	if len(lines) > maxLines {
		lines = lines[:maxLines]
	}
	p := strings.Join(lines, "\n")
	r := []rune(p)
	if len(r) > maxChars {
		p = string(r[:maxChars]) + "…"
	}
	return p
}

func workspaceDisplayName(p string) string {
	if p == "" {
		return ""
	}
	p = strings.TrimRight(p, `/\`)
	base := filepath.Base(filepath.FromSlash(p))
	base = strings.TrimSuffix(base, ".code-workspace")
	return base
}

// readWorkspacesJSON maps workspaceId -> folder/workspace path, tolerating
// several shapes VS Code has used: arrays/objects with id + folderUri /
// workspace / folder fields, or a plain id->path object.
func readWorkspacesJSON(path string) map[string]string {
	out := map[string]string{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	var v interface{}
	if json.Unmarshal(raw, &v) != nil {
		return out
	}
	var walk func(node interface{})
	walk = func(node interface{}) {
		switch n := node.(type) {
		case map[string]interface{}:
			id, _ := n["id"].(string)
			if id != "" {
				for _, key := range []string{"folderUri", "folder", "workspace", "workspaceUri", "path", "uri"} {
					if s, ok := n[key].(string); ok && s != "" {
						out[id] = uriToPath(s)
						break
					}
				}
			}
			for k, val := range n {
				if s, ok := val.(string); ok && (strings.Contains(s, "://") || winPathRe.MatchString(s)) {
					if _, exists := out[k]; !exists {
						out[k] = uriToPath(s)
					}
				}
				walk(val)
			}
		case []interface{}:
			for _, e := range n {
				walk(e)
			}
		}
	}
	walk(v)
	return out
}

func uriToPath(s string) string {
	if strings.HasPrefix(s, "file://") {
		if u, err := url.Parse(s); err == nil {
			if p, err := url.PathUnescape(u.Path); err == nil {
				return filepath.FromSlash(strings.TrimPrefix(p, "/"))
			}
		}
	}
	return s
}
