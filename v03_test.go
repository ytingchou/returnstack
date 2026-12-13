package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- 視窗資訊序列化與比對 ---

func TestWindowInfoRoundTrip(t *testing.T) {
	w := windowInfo{HWND: 12345, Title: "main.go - filestack - Visual Studio Code",
		Process: "Code.exe", CapturedAt: 999, Found: true}
	s, err := w.marshal()
	if err != nil {
		t.Fatal(err)
	}
	back, err := parseWindowInfo(s)
	if err != nil {
		t.Fatal(err)
	}
	if back != w {
		t.Fatalf("round trip mismatch: %+v vs %+v", back, w)
	}
	if got := windowLabel(w); got != "VSCode · filestack" {
		t.Fatalf("windowLabel = %q, want VSCode · filestack", got)
	}
	if got := windowLabel(windowInfo{Found: false}); got != "" {
		t.Fatalf("empty window label = %q", got)
	}
}

func TestScoreWindowMatch(t *testing.T) {
	want := windowInfo{Title: "週會 - Teams", Process: "ms-teams.exe", Found: true}
	if s := scoreWindowMatch(want, "週會 - Teams", "ms-teams.exe"); s < 100 {
		t.Fatalf("exact match score %d", s)
	}
	if s := scoreWindowMatch(want, "週會 - Teams", "chrome.exe"); s != 0 {
		t.Fatalf("different process must score 0, got %d", s)
	}
	if s := scoreWindowMatch(want, "別的會議", "ms-teams.exe"); s >= 60 {
		t.Fatalf("same app different doc should stay below restore threshold, got %d", s)
	}
}

// --- VSCode 守門增量偵測 ---

func writeBackup(t *testing.T, root, ws, scheme, name, content string) string {
	t.Helper()
	dir := filepath.Join(root, ws, scheme)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGuardScanIncremental(t *testing.T) {
	guardCache = map[string]guardCacheEntry{}
	root := t.TempDir()
	p1 := writeBackup(t, root, "ws1", "untitled", "aaa", "untitled:Untitled-1\n第一份 prompt 內容")
	writeBackup(t, root, "ws1", "untitled", "bbb", "untitled:Untitled-2\n第二份會議記錄")
	writeBackup(t, root, "ws1", "untitled", "ccc", "untitled:Untitled-3\n   \n") // 空內容跳過
	roots := []vscodeRoot{{Label: "VS Code", Path: root}}

	res := guardScan(roots, map[string]bool{})
	if !res.RootsExist || res.TotalCount != 3 || res.NewCount != 2 {
		t.Fatalf("first scan: %+v", res)
	}
	if res.FilesRead != 3 || res.FilesCached != 0 {
		t.Fatalf("first scan should read all: %+v", res)
	}

	// 第二次掃描：全部走快取，不讀內容
	res = guardScan(roots, map[string]bool{})
	if res.FilesRead != 0 || res.FilesCached != 3 || res.NewCount != 2 {
		t.Fatalf("cached scan: %+v", res)
	}

	// 匯入其中一份後，新分頁數減一
	item, err := parseBackupFile("VS Code", "ws1", "", "untitled", p1)
	if err != nil {
		t.Fatal(err)
	}
	res = guardScan(roots, map[string]bool{item.Hash: true})
	if res.NewCount != 1 {
		t.Fatalf("after import newCount=%d want 1", res.NewCount)
	}

	// 內容改了（mtime 變）→ 只重讀那一份，且雜湊不同 → 又算新分頁
	if err := os.WriteFile(p1, []byte("untitled:Untitled-1\n改過的 prompt 內容!!"), 0o644); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(p1, later, later); err != nil {
		t.Fatal(err)
	}
	res = guardScan(roots, map[string]bool{item.Hash: true})
	if res.FilesRead != 1 || res.NewCount != 2 {
		t.Fatalf("changed file scan: %+v", res)
	}

	// 分頁關閉（檔案消失）→ 快取清除、總數下降
	if err := os.Remove(p1); err != nil {
		t.Fatal(err)
	}
	res = guardScan(roots, map[string]bool{})
	if res.TotalCount != 2 || res.NewCount != 1 {
		t.Fatalf("after removal: %+v", res)
	}
	if _, ok := guardCache[p1]; ok {
		t.Fatal("cache entry for removed file should be dropped")
	}
}

func TestGuardScanNoRoots(t *testing.T) {
	res := guardScan([]vscodeRoot{{Label: "VS Code", Path: filepath.Join(t.TempDir(), "nope")}}, nil)
	if res.RootsExist || res.NewCount != 0 {
		t.Fatalf("missing root should be quiet zero: %+v", res)
	}
}

// --- 收尾 / 簡報 / 週報 ---

func testState(now time.Time) *reportState {
	ms := func(t time.Time) int64 { return t.UnixMilli() }
	return &reportState{
		Stack:     []string{"a"},
		CurrentID: "b",
		Contexts: []reportCtx{
			{ID: "a", Title: "專案A prompt", Project: "專案A", Status: "active",
				Body:      "# prompt\n- [ ] 把回覆貼回來 @明天 09:00\n- [ ] 交報告 @昨天 !!",
				UpdatedAt: ms(now), LeftAt: ms(now.Add(-time.Hour)),
				Window: &windowInfo{Title: "main.go - projA - Visual Studio Code", Process: "Code.exe", Found: true}},
			{ID: "b", Title: "插單", Status: "active", Body: "- [ ] 確認數字 @今天 17:00 !!",
				UpdatedAt: ms(now)},
			{ID: "c", Title: "等 IT", Status: "active",
				Body:      "- [ ] 等 IT 回覆權限 @等回覆 @週五",
				UpdatedAt: ms(now.AddDate(0, 0, -3))},
			{ID: "d", Title: "收件匣想法", Status: "inbox", Body: "隨手記", UpdatedAt: ms(now)},
			{ID: "e", Title: "已完成的事", Project: "專案B", Status: "done",
				Body: "- [x] 做完了 @今天", UpdatedAt: ms(now), CompletedAt: ms(now)},
			{ID: "f", Title: "支線查證", ParentID: "a", Status: "done",
				Body: "查了半天\n結論：是 session 過期", UpdatedAt: ms(now), CompletedAt: ms(now)},
		},
		Daily: reportDaily{Top3Date: dateKey(now), Top3: []string{"先交報告", "回 user", "開週會"}},
	}
}

func TestWrapUp(t *testing.T) {
	now := time.Date(2026, 12, 14, 18, 0, 0, 0, time.Local) // Monday
	rep := buildWrapUp(testState(now), now)
	if len(rep.Stack) != 1 || rep.Stack[0].WindowLabel != "VSCode · projA" {
		t.Fatalf("stack: %+v", rep.Stack)
	}
	if rep.InboxCount != 1 {
		t.Fatalf("inbox=%d", rep.InboxCount)
	}
	// @昨天 不是合法 token，不應產生逾期；明天到期一件
	if len(rep.DueTomorrow) != 1 {
		t.Fatalf("dueTomorrow: %+v", rep.DueTomorrow)
	}
	if len(rep.Waiting) != 1 || rep.Waiting[0].WaitDays != 3 {
		t.Fatalf("waiting: %+v", rep.Waiting)
	}
	if rep.TomorrowKey != "2026-12-15" {
		t.Fatalf("tomorrowKey=%s", rep.TomorrowKey)
	}
	if len(rep.SuggestedTop3) == 0 || len(rep.SuggestedTop3) > 3 {
		t.Fatalf("top3: %v", rep.SuggestedTop3)
	}
}

func TestWrapUpOverdueBossFirst(t *testing.T) {
	now := time.Date(2026, 12, 14, 18, 0, 0, 0, time.Local)
	st := testState(now)
	st.Contexts[0].Body = "- [ ] 逾期普通 @2026-12-10 09:00\n- [ ] 逾期重要 @2026-12-11 09:00 !!"
	rep := buildWrapUp(st, now)
	if len(rep.Overdue) != 2 || !rep.Overdue[0].Boss {
		t.Fatalf("overdue order: %+v", rep.Overdue)
	}
	if rep.SuggestedTop3[0] != "逾期重要" {
		t.Fatalf("top3 first=%q", rep.SuggestedTop3[0])
	}
}

func TestBriefing(t *testing.T) {
	now := time.Date(2026, 12, 14, 8, 30, 0, 0, time.Local)
	rep := buildBriefing(testState(now), now)
	if len(rep.Top3) != 3 {
		t.Fatalf("top3: %v", rep.Top3)
	}
	if len(rep.TodayBoss) != 1 || rep.TodayBoss[0].Text != "確認數字" {
		t.Fatalf("todayBoss: %+v", rep.TodayBoss)
	}
	if rep.StackTop == nil || rep.StackTop.Title != "專案A prompt" {
		t.Fatalf("stackTop: %+v", rep.StackTop)
	}
}

func TestWeeklyMarkdown(t *testing.T) {
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.Local) // Wednesday
	md := buildWeeklyMarkdown(testState(now), now)
	for _, want := range []string{
		"# 週報草稿（2026-12-14 – 2026-12-20）",
		"## 本週完成", "[專案B] 已完成的事", "做完了",
		"支線結論", "結論：是 session 過期",
		"## 進行中", "## 下週計畫", "## 等待事項", "等 IT 回覆權限（等了約 3 天）",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("weekly markdown missing %q\n---\n%s", want, md)
		}
	}
}

func TestParseDueTokenGo(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.Local) // Monday
	cases := map[string]string{
		"今天":         "2026-12-14 18:00",
		"明天":         "2026-12-15 09:00",
		"週五":         "2026-12-18 09:00",
		"下週一":        "2026-12-21 09:00",
		"12/18":      "2026-12-18 09:00",
		"2027-01-05": "2027-01-05 09:00",
	}
	for tok, want := range cases {
		got := time.UnixMilli(parseDueTokenGo(tok, "", now)).Format("2006-01-02 15:04")
		if got != want {
			t.Fatalf("%s -> %s want %s", tok, got, want)
		}
	}
	got := time.UnixMilli(parseDueTokenGo("明天", "17:30", now)).Format("15:04")
	if got != "17:30" {
		t.Fatalf("explicit time -> %s", got)
	}
}
