package main

// VSCode 分頁守門 (v0.3): periodically count unsaved VS Code tabs that have
// not been imported yet, so the UI can show a quiet badge instead of the
// user remembering to check. The scan is metadata-first: a file whose
// size+mtime match the cache reuses its previously computed dedup hash and
// its content is not read again. Read-only, like the importer; when no
// Backups folder exists it simply reports zero (no error noise).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type guardResult struct {
	NewCount    int   `json:"newCount"`   // importable tabs not yet imported
	TotalCount  int   `json:"totalCount"` // all backup files seen
	RootsExist  bool  `json:"rootsExist"` // any Backups folder present
	CheckedAt   int64 `json:"checkedAt"`
	FilesRead   int   `json:"filesRead"`   // contents actually read this scan
	FilesCached int   `json:"filesCached"` // hashes reused from cache
}

type guardCacheEntry struct {
	size       int64
	modifiedAt int64
	hash       string
	skip       bool
}

var (
	guardMu    sync.Mutex
	guardCache = map[string]guardCacheEntry{}
)

// guardScan counts new (not-yet-imported) tabs across the given roots.
// imported is the set of dedup hashes already in state.importedVSCode.
func guardScan(roots []vscodeRoot, imported map[string]bool) guardResult {
	guardMu.Lock()
	defer guardMu.Unlock()
	res := guardResult{CheckedAt: time.Now().UnixMilli()}
	seen := map[string]bool{}
	for _, root := range roots {
		st, err := os.Stat(root.Path)
		if err != nil || !st.IsDir() {
			continue
		}
		res.RootsExist = true
		wsNames := readWorkspacesJSON(filepath.Join(root.Path, "workspaces.json"))
		refs, _ := listBackupFiles(root.Label, root.Path, wsNames)
		for _, ref := range refs {
			res.TotalCount++
			seen[ref.Path] = true
			hash, skip, read := guardHash(ref)
			if read {
				res.FilesRead++
			} else {
				res.FilesCached++
			}
			if skip || hash == "" {
				continue
			}
			if !imported[hash] {
				res.NewCount++
			}
		}
	}
	// Drop cache entries for files that disappeared (tab saved/closed).
	for path := range guardCache {
		if !seen[path] {
			delete(guardCache, path)
		}
	}
	return res
}

// guardHash returns the dedup hash for one backup file, reading its content
// only when size or mtime changed since the last scan.
func guardHash(ref backupFileRef) (hash string, skip bool, read bool) {
	if ent, ok := guardCache[ref.Path]; ok &&
		ent.size == ref.Size && ent.modifiedAt == ref.ModifiedAt {
		return ent.hash, ent.skip, false
	}
	item, err := parseBackupFile(ref.Label, ref.WorkspaceID, ref.WorkspacePath, ref.Scheme, ref.Path)
	if err != nil {
		return "", true, true
	}
	guardCache[ref.Path] = guardCacheEntry{
		size: ref.Size, modifiedAt: ref.ModifiedAt,
		hash: item.Hash, skip: item.SkipReason != "",
	}
	return item.Hash, item.SkipReason != "", true
}

// scanVSCodeGuard is the rsVSCodeGuard bridge. importedJSON is a JSON array
// of already-imported dedup hashes; customPath mirrors the import dialog.
func scanVSCodeGuard(importedJSON, customPath string) (string, error) {
	imported := map[string]bool{}
	var hashes []string
	if err := json.Unmarshal([]byte(importedJSON), &hashes); err == nil {
		for _, h := range hashes {
			imported[h] = true
		}
	}
	res := guardScan(backupRoots(customPath), imported)
	b, err := json.Marshal(res)
	return string(b), err
}
