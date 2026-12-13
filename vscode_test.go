package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	utf16pkg "unicode/utf16"
)

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func utf16LE(s string, bom bool) []byte {
	var out []byte
	if bom {
		out = append(out, 0xFF, 0xFE)
	}
	for _, u := range utf16pkg.Encode([]rune(s)) {
		out = append(out, byte(u), byte(u>>8))
	}
	return out
}

func TestSplitPreambleUntitled(t *testing.T) {
	orig, body := splitPreamble("untitled:Untitled-1 {\"typeId\":\"\"}\n幫我寫 prompt\n第二行", "untitled")
	if orig != "Untitled-1" {
		t.Fatalf("orig=%q", orig)
	}
	if body != "幫我寫 prompt\n第二行" {
		t.Fatalf("body=%q", body)
	}
}

func TestSplitPreambleFileURI(t *testing.T) {
	orig, body := splitPreamble("file:///c%3A/Users/yuting/proj/notes.md {\"mtime\":123}\n# 會議記錄\n內容", "file")
	if !strings.HasSuffix(filepath.ToSlash(orig), "Users/yuting/proj/notes.md") {
		t.Fatalf("orig=%q", orig)
	}
	if !strings.HasPrefix(body, "# 會議記錄") {
		t.Fatalf("body=%q", body)
	}
}

func TestSplitPreambleNoMetadataKeepsFirstLine(t *testing.T) {
	text := "這是第一行真正的內容\n第二行"
	orig, body := splitPreamble(text, "untitled")
	if orig != "" || body != text {
		t.Fatalf("orig=%q body=%q", orig, body)
	}
	// A URI-looking first line with invalid JSON meta is content, not metadata.
	text2 := "https://example.com {not json}\n內文"
	orig, body = splitPreamble(text2, "untitled")
	if orig != "" || body != text2 {
		t.Fatalf("orig=%q body=%q", orig, body)
	}
}

func TestDecodeUTF16LE(t *testing.T) {
	s, ok := decodeText(utf16LE("untitled:Untitled-2 {}\n你好世界", true))
	if !ok || !strings.Contains(s, "你好世界") {
		t.Fatalf("ok=%v s=%q", ok, s)
	}
	s, ok = decodeText(utf16LE("hello world this is utf16 without bom", false))
	if !ok || !strings.Contains(s, "hello world") {
		t.Fatalf("bomless ok=%v s=%q", ok, s)
	}
	if _, ok = decodeText([]byte{0x00, 0x01, 0x02, 0x00, 0x03}); ok {
		t.Fatal("binary should be rejected")
	}
}

func TestScanFakeBackups(t *testing.T) {
	root := t.TempDir()
	wsID := "abc123workspace"
	writeFile(t, filepath.Join(root, "workspaces.json"),
		[]byte(`{"workspaces":[{"id":"`+wsID+`","folderUri":"file:///c%3A/Users/yuting/專案A"}]}`))
	writeFile(t, filepath.Join(root, wsID, "untitled", "hash1"),
		[]byte("untitled:Untitled-1 {\"typeId\":\"\"}\n# Prompt 草稿\n請幫我 {{變數}}"))
	writeFile(t, filepath.Join(root, wsID, "file", "hash2"),
		[]byte("file:///c%3A/Users/yuting/專案A/notes.md {\"mtime\":1}\n會議記錄內容"))
	writeFile(t, filepath.Join(root, wsID, "untitled", "hash3"),
		utf16LE("untitled:Untitled-3 {}\nUTF16 內容", true))
	writeFile(t, filepath.Join(root, wsID, "untitled", "hashEmpty"),
		[]byte("untitled:Untitled-4 {}\n"))
	writeFile(t, filepath.Join(root, wsID, "untitled", "hashBig"),
		[]byte("untitled:Untitled-5 {}\n"+strings.Repeat("x", vscodeMaxBytes+10)))

	res := scanBackupRoots([]vscodeRoot{{Label: "VS Code", Path: root}})
	if !res.Roots[0].Exists || res.Roots[0].Count != 5 {
		t.Fatalf("root=%+v items=%d", res.Roots[0], len(res.Items))
	}
	byTitle := map[string]vscodeItem{}
	for _, it := range res.Items {
		byTitle[it.Title] = it
		if it.Workspace != "專案A" {
			t.Fatalf("workspace=%q for %q", it.Workspace, it.Title)
		}
		if it.Hash == "" || it.ID == "" {
			t.Fatalf("missing hash for %q", it.Title)
		}
	}
	prompt, ok := byTitle["Prompt 草稿"]
	if !ok || !strings.Contains(prompt.Body, "{{變數}}") || prompt.Scheme != "untitled" {
		t.Fatalf("prompt=%+v", prompt)
	}
	notes, ok := byTitle["notes.md"]
	if !ok || notes.Scheme != "file" || !strings.Contains(notes.OriginalPath, "notes.md") {
		t.Fatalf("notes=%+v", notes)
	}
	var empty, big *vscodeItem
	for i := range res.Items {
		if strings.Contains(res.Items[i].SkipReason, "空內容") {
			empty = &res.Items[i]
		}
		if strings.Contains(res.Items[i].SkipReason, "過大") {
			big = &res.Items[i]
		}
	}
	if empty == nil || big == nil {
		t.Fatalf("empty=%v big=%v items=%+v", empty, big, res.Items)
	}
	// Dedup hash: stable for same source+content, changes with content.
	h1 := dedupHash(wsID, "untitled", "Untitled-1", "abc")
	h2 := dedupHash(wsID, "untitled", "Untitled-1", "abc")
	h3 := dedupHash(wsID, "untitled", "Untitled-1", "abcd")
	if h1 != h2 || h1 == h3 {
		t.Fatal("dedup hash unstable or insensitive")
	}
}

func TestScanMissingRoot(t *testing.T) {
	res := scanBackupRoots([]vscodeRoot{{Label: "VS Code", Path: filepath.Join(t.TempDir(), "nope")}})
	if res.Roots[0].Exists || len(res.Items) != 0 {
		t.Fatalf("res=%+v", res)
	}
}
