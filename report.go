package main

// 下班收尾 / 開工簡報 / 週報草稿 (v0.3). Pure local rules over the state
// JSON the frontend already keeps — no AI, no network. Implemented in Go
// (bridge rsReport) so the date grouping and markdown generation are unit
// tested; the frontend only renders what comes back.

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// --- state shapes (subset of what the frontend persists) ---

type reportCtx struct {
	ID            string      `json:"id"`
	Title         string      `json:"title"`
	Type          string      `json:"type"`
	Project       string      `json:"project"`
	Body          string      `json:"body"`
	Status        string      `json:"status"`
	ParentID      string      `json:"parentId"`
	CreatedAt     int64       `json:"createdAt"`
	UpdatedAt     int64       `json:"updatedAt"`
	CompletedAt   int64       `json:"completedAt"`
	LeftAt        int64       `json:"leftAt"`
	InterruptedBy string      `json:"interruptedBy"`
	ParkedUntil   int64       `json:"parkedUntil"`
	Window        *windowInfo `json:"window"`
}

type reportDaily struct {
	Top3Date         string   `json:"top3Date"` // yyyy-mm-dd the top3 is for
	Top3             []string `json:"top3"`
	WrapUpAt         int64    `json:"wrapUpAt"`
	BriefingShownDay string   `json:"briefingShownDay"`
}

type reportState struct {
	Contexts  []reportCtx `json:"contexts"`
	Stack     []string    `json:"stack"`
	CurrentID string      `json:"currentId"`
	Daily     reportDaily `json:"daily"`
}

func (c *reportCtx) displayTitle() string {
	if strings.TrimSpace(c.Title) != "" {
		return c.Title
	}
	for _, line := range strings.Split(c.Body, "\n") {
		t := strings.TrimSpace(strings.TrimLeft(line, "# "))
		if t != "" {
			return truncateRunes(t, 42)
		}
	}
	return "（空白）"
}

var projectTagRe = regexp.MustCompile(`#([\w\x{4e00}-\x{9fff}-]+)`)

func (c *reportCtx) project() string {
	if c.Project != "" {
		return c.Project
	}
	if m := projectTagRe.FindStringSubmatch(c.Body); m != nil {
		return m[1]
	}
	return ""
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// nextStepOfBody mirrors the frontend: first open todo, else last question,
// else last non-empty line.
func nextStepOfBody(body string) string {
	lines := strings.Split(body, "\n")
	for _, l := range lines {
		if todoOpenRe.MatchString(l) {
			t := parseTodoLine(l, time.Now())
			if t != nil {
				return t.Text
			}
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if strings.HasSuffix(t, "？") || strings.HasSuffix(t, "?") {
			return t
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			return truncateRunes(t, 60)
		}
	}
	return ""
}

// --- todo parsing (mirrors the frontend syntax) ---

var (
	todoOpenRe = regexp.MustCompile(`^\s*-\s*\[ \]\s*(.*)$`)
	todoDoneRe = regexp.MustCompile(`^\s*-\s*\[(x|X)\]\s*(.*)$`)
	dueTokenRe = regexp.MustCompile(`@(今天|明天|後天|下週[日一二三四五六]|週[日一二三四五六]|\d{4}-\d{1,2}-\d{1,2}|\d{1,2}/\d{1,2})(?:\s+(\d{1,2}:\d{2}))?`)
)

type reportTodo struct {
	Text     string `json:"text"`
	CtxID    string `json:"ctxId"`
	CtxTitle string `json:"ctxTitle"`
	Project  string `json:"project"`
	Due      int64  `json:"due"` // unix ms, 0 = none
	Boss     bool   `json:"boss"`
	Waiting  bool   `json:"waiting"`
	Done     bool   `json:"done"`
	WaitDays int    `json:"waitDays"` // approx, from context last update
}

var weekdayCN = map[rune]time.Weekday{
	'日': time.Sunday, '一': time.Monday, '二': time.Tuesday, '三': time.Wednesday,
	'四': time.Thursday, '五': time.Friday, '六': time.Saturday,
}

// parseDueTokenGo resolves @今天/@明天/@週五/@下週一/@12/18/@2026-12-18
// against now, matching the frontend defaults (今天 18:00, others 09:00).
func parseDueTokenGo(tok, timeStr string, now time.Time) int64 {
	base := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	var day time.Time
	defH := 9
	switch {
	case tok == "今天":
		day, defH = base, 18
	case tok == "明天":
		day = base.AddDate(0, 0, 1)
	case tok == "後天":
		day = base.AddDate(0, 0, 2)
	case strings.HasPrefix(tok, "下週"):
		wd := weekdayCN[[]rune(tok)[2]]
		toNextMon := (8 - int(base.Weekday())) % 7
		if toNextMon == 0 {
			toNextMon = 7
		}
		offset := (int(wd) - 1 + 7) % 7
		day = base.AddDate(0, 0, toNextMon+offset)
	case strings.HasPrefix(tok, "週"):
		wd := weekdayCN[[]rune(tok)[1]]
		diff := (int(wd) - int(base.Weekday()) + 7) % 7
		day = base.AddDate(0, 0, diff)
	case regexp.MustCompile(`^\d{4}-\d{1,2}-\d{1,2}$`).MatchString(tok):
		p := strings.Split(tok, "-")
		y, _ := strconv.Atoi(p[0])
		m, _ := strconv.Atoi(p[1])
		d, _ := strconv.Atoi(p[2])
		day = time.Date(y, time.Month(m), d, 0, 0, 0, 0, now.Location())
	case regexp.MustCompile(`^\d{1,2}/\d{1,2}$`).MatchString(tok):
		p := strings.Split(tok, "/")
		m, _ := strconv.Atoi(p[0])
		d, _ := strconv.Atoi(p[1])
		day = time.Date(base.Year(), time.Month(m), d, 0, 0, 0, 0, now.Location())
		if day.Before(base.AddDate(0, 0, -1)) {
			day = day.AddDate(1, 0, 0)
		}
	default:
		return 0
	}
	h, mi := defH, 0
	if timeStr != "" {
		p := strings.Split(timeStr, ":")
		h, _ = strconv.Atoi(p[0])
		if len(p) > 1 {
			mi, _ = strconv.Atoi(p[1])
		}
	}
	return time.Date(day.Year(), day.Month(), day.Day(), h, mi, 0, 0, now.Location()).UnixMilli()
}

func parseTodoLine(line string, now time.Time) *reportTodo {
	m := todoOpenRe.FindStringSubmatch(line)
	done := false
	if m == nil {
		m = todoDoneRe.FindStringSubmatch(line)
		if m == nil {
			return nil
		}
		done = true
		m = []string{m[0], m[2]}
	}
	text := m[1]
	t := &reportTodo{Done: done, Boss: strings.Contains(text, "!!"),
		Waiting: strings.Contains(text, "@等回覆")}
	if dm := dueTokenRe.FindStringSubmatch(text); dm != nil {
		t.Due = parseDueTokenGo(dm[1], dm[2], now)
	}
	clean := dueTokenRe.ReplaceAllString(text, "")
	clean = strings.ReplaceAll(clean, "@等回覆", "")
	clean = strings.ReplaceAll(clean, "!!", "")
	t.Text = strings.TrimSpace(clean)
	if t.Text == "" {
		t.Text = "（待辦）"
	}
	return t
}

func collectTodos(st *reportState, now time.Time) []reportTodo {
	var out []reportTodo
	for i := range st.Contexts {
		c := &st.Contexts[i]
		if c.Status == "done" {
			continue
		}
		for _, line := range strings.Split(c.Body, "\n") {
			t := parseTodoLine(line, now)
			if t == nil {
				continue
			}
			t.CtxID = c.ID
			t.CtxTitle = c.displayTitle()
			t.Project = c.project()
			if t.Waiting && c.UpdatedAt > 0 {
				days := int(now.Sub(time.UnixMilli(c.UpdatedAt)).Hours() / 24)
				if days < 0 {
					days = 0
				}
				t.WaitDays = days
			}
			out = append(out, *t)
		}
	}
	return out
}

func dayStart(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

func dateKey(t time.Time) string { return t.Format("2006-01-02") }

// --- 下班收尾 ---

type stackItem struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	NextStep    string `json:"nextStep"`
	WindowLabel string `json:"windowLabel"`
}

type wrapUpReport struct {
	Stack         []stackItem  `json:"stack"`
	Overdue       []reportTodo `json:"overdue"`
	DueTomorrow   []reportTodo `json:"dueTomorrow"`
	Waiting       []reportTodo `json:"waiting"`
	InboxCount    int          `json:"inboxCount"`
	SuggestedTop3 []string     `json:"suggestedTop3"`
	TomorrowKey   string       `json:"tomorrowKey"`
}

func buildWrapUp(st *reportState, now time.Time) wrapUpReport {
	today := dayStart(now).UnixMilli()
	tomorrow := dayStart(now).AddDate(0, 0, 1).UnixMilli()
	dayAfter := dayStart(now).AddDate(0, 0, 2).UnixMilli()
	rep := wrapUpReport{
		Stack: []stackItem{}, Overdue: []reportTodo{},
		DueTomorrow: []reportTodo{}, Waiting: []reportTodo{},
		TomorrowKey: dateKey(dayStart(now).AddDate(0, 0, 1)),
	}
	byID := map[string]*reportCtx{}
	for i := range st.Contexts {
		byID[st.Contexts[i].ID] = &st.Contexts[i]
		if st.Contexts[i].Status == "inbox" {
			rep.InboxCount++
		}
	}
	for _, id := range st.Stack {
		c := byID[id]
		if c == nil {
			continue
		}
		item := stackItem{ID: c.ID, Title: c.displayTitle(), NextStep: nextStepOfBody(c.Body)}
		if c.Window != nil {
			item.WindowLabel = windowLabel(*c.Window)
		}
		rep.Stack = append(rep.Stack, item)
	}
	for _, t := range collectTodos(st, now) {
		if t.Done {
			continue
		}
		switch {
		case t.Due > 0 && t.Due < today:
			rep.Overdue = append(rep.Overdue, t)
		case t.Due >= tomorrow && t.Due < dayAfter:
			rep.DueTomorrow = append(rep.DueTomorrow, t)
		}
		if t.Waiting {
			rep.Waiting = append(rep.Waiting, t)
		}
	}
	sortTodos(rep.Overdue)
	sortTodos(rep.DueTomorrow)
	sort.SliceStable(rep.Waiting, func(i, j int) bool {
		return rep.Waiting[i].WaitDays > rep.Waiting[j].WaitDays
	})
	// 明天先做三件建議：逾期 !! → 明天到期 !! → 逾期 → 明天到期 → 棧頂下一步
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] && len(rep.SuggestedTop3) < 3 {
			seen[s] = true
			rep.SuggestedTop3 = append(rep.SuggestedTop3, s)
		}
	}
	for _, t := range rep.Overdue {
		if t.Boss {
			add(t.Text)
		}
	}
	for _, t := range rep.DueTomorrow {
		if t.Boss {
			add(t.Text)
		}
	}
	for _, t := range rep.Overdue {
		add(t.Text)
	}
	for _, t := range rep.DueTomorrow {
		add(t.Text)
	}
	if len(rep.Stack) > 0 {
		add(rep.Stack[0].NextStep)
	}
	if rep.SuggestedTop3 == nil {
		rep.SuggestedTop3 = []string{}
	}
	return rep
}

func sortTodos(ts []reportTodo) {
	sort.SliceStable(ts, func(i, j int) bool {
		if ts[i].Boss != ts[j].Boss {
			return ts[i].Boss
		}
		return ts[i].Due < ts[j].Due
	})
}

// --- 開工簡報 ---

type briefingReport struct {
	Top3       []string     `json:"top3"`
	Top3Date   string       `json:"top3Date"`
	TodayBoss  []reportTodo `json:"todayBoss"`
	Overdue    []reportTodo `json:"overdue"`
	StackTop   *stackItem   `json:"stackTop"`
	StackDepth int          `json:"stackDepth"`
	TodayKey   string       `json:"todayKey"`
}

func buildBriefing(st *reportState, now time.Time) briefingReport {
	today := dayStart(now).UnixMilli()
	tomorrow := dayStart(now).AddDate(0, 0, 1).UnixMilli()
	rep := briefingReport{
		Top3: []string{}, TodayBoss: []reportTodo{}, Overdue: []reportTodo{},
		StackDepth: len(st.Stack), TodayKey: dateKey(now),
	}
	// 昨晚收尾釘的「明天三件」：日期是今天（或已過期未處理）就顯示
	if len(st.Daily.Top3) > 0 && st.Daily.Top3Date <= rep.TodayKey {
		rep.Top3 = st.Daily.Top3
		rep.Top3Date = st.Daily.Top3Date
	}
	for _, t := range collectTodos(st, now) {
		if t.Done || t.Due == 0 {
			continue
		}
		if t.Boss && t.Due >= today && t.Due < tomorrow {
			rep.TodayBoss = append(rep.TodayBoss, t)
		}
		if t.Due < today {
			rep.Overdue = append(rep.Overdue, t)
		}
	}
	sortTodos(rep.TodayBoss)
	sortTodos(rep.Overdue)
	if len(st.Stack) > 0 {
		for i := range st.Contexts {
			if st.Contexts[i].ID == st.Stack[0] {
				c := &st.Contexts[i]
				item := stackItem{ID: c.ID, Title: c.displayTitle(), NextStep: nextStepOfBody(c.Body)}
				if c.Window != nil {
					item.WindowLabel = windowLabel(*c.Window)
				}
				rep.StackTop = &item
			}
		}
	}
	return rep
}

// --- 週報草稿 ---

func weekRange(now time.Time) (start, end time.Time) {
	d := dayStart(now)
	offset := (int(d.Weekday()) - 1 + 7) % 7 // back to Monday
	start = d.AddDate(0, 0, -offset)
	end = start.AddDate(0, 0, 7)
	return
}

func buildWeeklyMarkdown(st *reportState, now time.Time) string {
	start, end := weekRange(now)
	startMs, endMs := start.UnixMilli(), end.UnixMilli()
	inWeek := func(ts int64) bool { return ts >= startMs && ts < endMs }

	var doneCtx, activeCtx, branchNotes []string
	doneByProject := map[string][]string{}
	activeByProject := map[string][]string{}
	var doneTodos []string
	byID := map[string]*reportCtx{}
	for i := range st.Contexts {
		byID[st.Contexts[i].ID] = &st.Contexts[i]
	}
	for i := range st.Contexts {
		c := &st.Contexts[i]
		proj := c.project()
		if proj == "" {
			proj = "未分類"
		}
		completedAt := c.CompletedAt
		if completedAt == 0 {
			completedAt = c.UpdatedAt
		}
		switch {
		case c.Status == "done" && inWeek(completedAt):
			doneByProject[proj] = append(doneByProject[proj], c.displayTitle())
		case c.Status != "done" && inWeek(c.UpdatedAt):
			activeByProject[proj] = append(activeByProject[proj], c.displayTitle())
		}
		// 支線結論：支線已完成，或內文有「結論」行
		if c.ParentID != "" && inWeek(c.UpdatedAt) {
			parent := "（母卡已刪）"
			if p := byID[c.ParentID]; p != nil {
				parent = p.displayTitle()
			}
			conclusion := ""
			for _, line := range strings.Split(c.Body, "\n") {
				if strings.Contains(line, "結論") {
					conclusion = strings.TrimSpace(strings.TrimLeft(line, "-# "))
					break
				}
			}
			if c.Status == "done" || conclusion != "" {
				if conclusion == "" {
					conclusion = nextStepOfBody(c.Body)
				}
				branchNotes = append(branchNotes,
					fmt.Sprintf("%s（支線：%s）%s", parent, c.displayTitle(),
						ifNonEmpty("："+conclusion, conclusion)))
			}
		}
		// 本週完成的待辦（以所在 context 本週有更新近似）
		if inWeek(c.UpdatedAt) {
			for _, line := range strings.Split(c.Body, "\n") {
				if t := parseTodoLine(line, now); t != nil && t.Done {
					doneTodos = append(doneTodos, t.Text)
				}
			}
		}
	}
	doneCtx = flattenByProject(doneByProject)
	activeCtx = flattenByProject(activeByProject)

	var waiting, nextWeek []string
	nextStart, nextEnd := end.UnixMilli(), end.AddDate(0, 0, 7).UnixMilli()
	for _, t := range collectTodos(st, now) {
		if t.Done {
			continue
		}
		if t.Waiting {
			waiting = append(waiting, fmt.Sprintf("%s（等了約 %d 天）", t.Text, t.WaitDays))
		}
		if t.Due >= nextStart && t.Due < nextEnd {
			nextWeek = append(nextWeek, t.Text)
		}
	}
	for _, s := range st.Daily.Top3 {
		nextWeek = append(nextWeek, s)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# 週報草稿（%s – %s）\n\n",
		start.Format("2006-01-02"), end.AddDate(0, 0, -1).Format("2006-01-02"))
	b.WriteString("## 本週完成\n")
	writeBullets(&b, doneCtx)
	if len(doneTodos) > 0 {
		b.WriteString("\n完成的待辦：\n")
		writeBullets(&b, dedupStrings(doneTodos))
	}
	if len(branchNotes) > 0 {
		b.WriteString("\n支線結論：\n")
		writeBullets(&b, branchNotes)
	}
	b.WriteString("\n## 進行中\n")
	writeBullets(&b, activeCtx)
	b.WriteString("\n## 下週計畫\n")
	writeBullets(&b, dedupStrings(nextWeek))
	b.WriteString("\n## 等待事項\n")
	writeBullets(&b, waiting)
	b.WriteString("\n（由回棧依本週 context 自動產生草稿，請自行修飾後再交出）\n")
	return b.String()
}

func ifNonEmpty(s, cond string) string {
	if cond == "" {
		return ""
	}
	return s
}

func flattenByProject(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		for _, title := range m[k] {
			out = append(out, fmt.Sprintf("[%s] %s", k, title))
		}
	}
	return out
}

func writeBullets(b *strings.Builder, items []string) {
	if len(items) == 0 {
		b.WriteString("- （無）\n")
		return
	}
	for _, it := range items {
		b.WriteString("- " + it + "\n")
	}
}

func dedupStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// buildReport is the rsReport bridge: kind = wrap | brief | weekly.
func buildReport(kind, stateJSON string) (string, error) {
	var st reportState
	if err := json.Unmarshal([]byte(stateJSON), &st); err != nil {
		return "", err
	}
	now := time.Now()
	var v interface{}
	switch kind {
	case "wrap":
		v = buildWrapUp(&st, now)
	case "brief":
		v = buildBriefing(&st, now)
	case "weekly":
		v = map[string]string{"markdown": buildWeeklyMarkdown(&st, now)}
	default:
		return "", fmt.Errorf("unknown report kind %q", kind)
	}
	b, err := json.Marshal(v)
	return string(b), err
}
