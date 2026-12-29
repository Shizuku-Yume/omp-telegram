package bridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"omp-telegram/internal/i18n"
	"omp-telegram/internal/telegram"
)

const traceLimit = 8

// Owned by the turn actor. Keep display projections only, never RPC frames,
// command lines, tool results, assignments, or assistant message history.
type personalTrace struct {
	running, recent      []traceCall
	children             []traceChild
	delegations          []traceChild
	finished, failed     int
	retries, compactions int
	publicSummary        string
	usage                traceUsage
	log                  *timelineLog
}

type traceCall struct {
	id, name, intent string
	started          time.Time
	duration         time.Duration
	failed           bool
}

func (w *worker) traceActive() bool {
	t := &w.progress.Trace
	return len(t.running) != 0 || t.finished != 0 || t.retries != 0 || t.compactions != 0 || w.progress.Todo.total != 0 && w.showTodoProgress()
}

// Read only display-safe argument fields. Native OMP lifts i to intent on
// some calls; host calls can carry the original arguments separately.
func (b *Bridge) traceIntent(name string, raw []byte) string {
	type args struct{ I, Path string }
	var event struct {
		Intent          string
		Args, Arguments args
	}
	if json.Unmarshal(raw, &event) == nil {
		for _, text := range [...]string{event.Args.I, event.Arguments.I, event.Intent} {
			if intent := menuText(text, 88); intent != "" {
				return intent
			}
		}
	}
	switch name {
	case "read", "write", "edit":
		verb := b.local("Reading", "阅读")
		if name == "edit" {
			verb = b.local("Editing", "修改")
		} else if name == "write" {
			verb = b.local("Writing", "写入")
		}
		path := event.Args.Path
		if path != "" && !strings.Contains(path, "://") && !strings.ContainsAny(path, "?#\r\n") {
			file, _, _ := strings.Cut(filepath.Base(path), ":")
			if file != "" && file != "." && file != ".." && file != "/" {
				return verb + " " + menuText(file, 48)
			}
		}
		return verb + b.local(" a file", "文件")
	case "grep", "find", "glob":
		return b.local("Searching files", "搜索文件")
	case "web_search":
		return b.local("Searching the web", "搜索网页")
	case "bash":
		return b.local("Running a command", "执行命令")
	case "eval":
		return b.local("Running code", "运行代码")
	case "task":
		return b.local("Delegating work", "分派子任务")
	case "wait":
		return b.local("Waiting for results", "等待结果")
	case "todo":
		return b.local("Updating the checklist", "更新任务清单")
	case "recall":
		return b.local("Recalling a memory", "回忆之前的约定")
	case "retain":
		return b.local("Saving a memory", "记下一件事")
	case "agenda":
		return b.local("Checking the agenda", "处理日程")
	case "watchers":
		return b.local("Managing background checks", "管理后台巡检")
	}
	return b.local("Using ", "使用 ") + name
}

func (w *worker) traceEvent(e rpcEvent, raw []byte) {
	t := &w.progress.Trace
	if t.log == nil && w.usesPanelDisplay() {
		t.log = &timelineLog{}
	}
	switch e.Type {
	case "message_update":
		if !w.displaySettings().Thinking {
			return
		}
		if summary := w.progress.Thinking.summary; summary != "" {
			t.publicSummary = summary
		} else if e.AssistantMessageEvent.ContentIndex != nil && strings.HasPrefix(e.AssistantMessageEvent.Type, "thinking_") {
			snapshot := e.Message
			if len(snapshot) == 0 {
				var frame struct {
					AssistantMessageEvent struct{ Partial json.RawMessage }
				}
				if json.Unmarshal(raw, &frame) != nil {
					return
				}
				snapshot = frame.AssistantMessageEvent.Partial
			} else if w.showThinkingPreview() {
				// The preview already checked this snapshot for public markers.
				return
			}
			if summary := visibleThinkingSummary(snapshot, e.AssistantMessageEvent.ContentIndex, w.thinkingPreviewLimit()); summary != "" {
				t.publicSummary = summary
			}
		}
	case "auto_compaction_start":
		t.compactions++
	case "auto_retry_start":
		t.retries++
		if t.log != nil {
			t.log.add(timelineEvent{Kind: "retry"})
		}
	case "agent_start":
		t.running = nil
	case "tool_execution_start", "host_tool_call":
		if e.ToolCallID == "" || e.ToolName == "" {
			return
		}
		name := menuText(e.ToolName, 32)
		intent := w.b.traceIntent(name, raw)
		for i := range t.running {
			if t.running[i].id == e.ToolCallID {
				t.running[i].name, t.running[i].intent = name, intent
				return
			}
		}
		if t.log != nil && name == "task" && e.Type == "tool_execution_start" {
			t.log.rememberParent(e.ToolCallID)
		}
		if len(t.running) < traceLimit && e.Type == "tool_execution_start" {
			t.running = append(t.running, traceCall{id: e.ToolCallID, name: name, intent: intent, started: time.Now()})
		}
	case "subagent_progress", "subagent_lifecycle":
		t.childEvent(e.Type, raw)
	case "tool_execution_update", "tool_execution_end":
		if e.ToolName == "task" {
			t.taskSnapshot(e.ToolCallID, raw)
		}
		if e.ToolName == "bash" && e.Type == "tool_execution_end" && !e.IsError && bytes.Contains(raw, []byte(`"delegations"`)) {
			t.delegationSnapshot(raw)
		}
		if e.Type != "tool_execution_end" {
			return
		}
		var call traceCall
		for i := range t.running {
			if t.running[i].id == e.ToolCallID {
				call = t.running[i]
				t.running = slices.Delete(t.running, i, i+1)
				break
			}
		}
		if call.id == "" {
			// The native progress map also covers calls beyond our display cap.
			tool, ok := w.progress.ActiveTools[e.ToolCallID]
			if !ok {
				return
			}
			call = traceCall{id: tool.ID, name: menuText(tool.Name, 32), started: tool.StartedAt}
		}
		call.duration, call.failed = time.Since(call.started), e.IsError
		if t.log != nil {
			status := "completed"
			if call.failed {
				status = "failed"
			}
			t.log.add(timelineTool(call.name, status, call.duration))
		}
		t.finished++
		if call.failed {
			t.failed++
		}
		if len(t.recent) == traceLimit {
			t.recent = slices.Delete(t.recent, 0, 1)
		}
		t.recent = append(t.recent, call)
	}
}

// The accepted message path also covers terminal-only agent_end snapshots.
// Some providers mark public blocks only after streaming has stopped.
func (w *worker) traceAssistant(m message) {
	t := &w.progress.Trace
	t.observeUsage(m.Usage)
	if !w.displaySettings().Thinking || !bytes.Contains(m.Content, []byte(`"summary"`)) && !bytes.Contains(m.Content, []byte(`"titles"`)) {
		return
	}
	var blocks []struct {
		Type, Thinking  string
		Summary, Titles bool
	}
	if json.Unmarshal(m.Content, &blocks) != nil {
		return
	}
	for i := len(blocks) - 1; i >= 0; i-- {
		block := &blocks[i]
		if block.Type == "thinking" && (block.Summary || block.Titles) && strings.TrimSpace(block.Thinking) != "" {
			t.publicSummary = strings.Clone(telegram.TailForTelegram(block.Thinking, min(500, w.thinkingPreviewLimit())))
			if w.usesPanelDisplay() {
				w.timelineLog().summary(t.publicSummary)
			}
			return
		}
	}
}

type traceUsage struct {
	calls                int
	input, output, total int64
	cost                 float64
}

// Missing components invalidate only their own aggregate. A partial sum
// would understate usage across tool continuations.
func (t *personalTrace) observeUsage(usage *messageUsage) {
	u := &t.usage
	u.calls++
	if usage == nil {
		*u = traceUsage{calls: u.calls, input: -1, output: -1, total: -1, cost: -1}
		return
	}
	add := func(sum *int64, n *int64) {
		if *sum < 0 || n == nil || *n < 0 || *n > math.MaxInt64-*sum {
			*sum = -1
		} else {
			*sum += *n
		}
	}
	add(&u.input, usage.Input)
	add(&u.output, usage.Output)
	add(&u.total, usage.TotalTokens)
	if usage.Cost == nil || usage.Cost.Total == nil || !validStatusNumber(*usage.Cost.Total) || !validStatusNumber(u.cost+*usage.Cost.Total) || u.cost < 0 {
		u.cost = -1
	} else {
		u.cost += *usage.Cost.Total
	}
}

func (w *worker) traceUsageText(final bool) string {
	kind := "progress"
	if final {
		kind = "final"
	}
	var fields []string
	if m := &w.replyStatus.metrics; m.lastContextKnown && w.b.cfg.StatusBar.Has(kind, "context") {
		fields = append(fields, w.b.local("Context ", "上下文 ")+statusTokens(m.lastContext))
	}
	if u := &w.progress.Trace.usage; u.calls > 0 {
		if u.input >= 0 {
			fields = append(fields, w.b.local("Input ", "输入 ")+statusTokens(u.input))
		}
		if u.output >= 0 {
			fields = append(fields, w.b.local("Output ", "输出 ")+statusTokens(u.output))
		}
		if u.total > 0 {
			fields = append(fields, w.b.local("Total ", "总计 ")+statusTokens(u.total)+" tokens")
		}
		if u.cost >= 0 {
			fields = append(fields, fmt.Sprintf(w.b.local("Reported cost $%.4g", "上报费用 $%.4g"), u.cost))
		}
	}
	return strings.Join(fields, " · ")
}

func traceTime(d time.Duration) string {
	return fmt.Sprintf("%.1fs", d.Seconds())
}

func (w *worker) tracePhase(final bool) string {
	t, b := &w.progress.Trace, w.b
	switch {
	case final:
		if t.finished == 0 {
			return b.local("Reply generated", "已生成回复")
		}
		if t.failed > 0 {
			return fmt.Sprintf(b.local("Tool calls: %d · Failed: %d", "工具调用 %d 次 · 失败 %d 次"), t.finished, t.failed)
		}
		return fmt.Sprintf(b.local("Completed tool calls: %d", "已完成 %d 项操作"), t.finished)
	case w.progress.Retrying:
		return w.tr(i18n.Msg.RetryingAutomatically)
	case w.compacting:
		return w.tr(i18n.Msg.CompactingContext)
	case len(t.running) != 0:
		return t.running[len(t.running)-1].intent
	case w.displaySettings().Thinking && w.progress.Thinking.active:
		return w.tr(i18n.Msg.ThinkingPhase)
	case w.stream.Len() > 0:
		return b.local("Writing a reply", "正在回复")
	default:
		return b.local("Working", "正在处理")
	}
}

func (w *worker) traceHeader(normalHeader string, final bool) string {
	t, b := &w.progress.Trace, w.b
	now := time.Now()
	elapsed := now.Sub(w.progress.StartedAt)
	display := w.displaySettings()
	showSummary := display.Thinking && t.publicSummary != ""
	if !display.Status {
		normalHeader = ""
	}
	if final && !display.Details {
		return normalHeader
	}
	if final && !w.traceActive() && !(showSummary && !w.progress.StartedAt.IsZero() && elapsed >= 5*time.Second) {
		if w.usesPanelDisplay() {
			return normalHeader
		}
		return ""
	}
	phase := w.tracePhase(final)
	if !w.progress.StartedAt.IsZero() {
		phase += " · " + traceTime(elapsed)
	}
	var details strings.Builder
	remaining := 3000
	add := func(text string) {
		if text == "" {
			return
		}
		units := utf16Length(text) + 1
		if units > remaining {
			return
		}
		if details.Len() > 0 {
			details.WriteByte('\n')
		}
		details.WriteString(text)
		remaining -= units
	}
	add(w.traceUsageText(final))
	if t.compactions > 0 {
		add(fmt.Sprintf(b.local("Context compactions: %d", "上下文压缩 %d 次"), t.compactions))
	}
	if t.retries > 0 {
		add(fmt.Sprintf(b.local("Automatic retries: %d", "自动重试 %d 次"), t.retries))
	}
	if w.progress.Todo.total > 0 && w.showTodoProgress() {
		todo := w.progress.Todo
		add(w.tr(i18n.Msg.TodoProgress, todo.closed, todo.total))
		for _, row := range todo.rows[:min(len(todo.rows), 5)] {
			add(menuText(strings.Trim(row, "\n`"), 90))
		}
	}
	if showSummary {
		add(w.tr(i18n.Msg.ThinkingSummary) + "\n" + telegram.TailForTelegram(t.publicSummary, min(500, w.thinkingPreviewLimit())))
	}
	for _, child := range t.delegations {
		add(b.traceChildLine(child))
	}
	addChildren := func(parent string) {
		for _, child := range t.children {
			if child.parent == parent {
				add(b.traceChildLine(child))
			}
		}
	}
	// Detached work may outlive its parent's place in the recent call list.
	for _, child := range t.children {
		if !t.hasParent(child.parent) {
			add(b.local("Subagent", "子任务") + b.traceChildLine(child))
		}
	}
	if !final {
		for _, call := range t.running {
			add("▶ " + call.name + " · " + call.intent + " · " + traceTime(now.Sub(call.started)))
			addChildren(call.id)
		}
	}
	if t.finished > 0 {
		add(fmt.Sprintf(b.local("Tool calls: %d · Failed: %d", "工具调用 %d 次 · 失败 %d 次"), t.finished, t.failed))
		for i := len(t.recent) - 1; i >= 0; i-- {
			call := t.recent[i]
			mark := "✓ "
			if call.failed {
				mark = "× "
			}
			line := mark + call.name
			if call.intent != "" {
				line += " · " + call.intent
			}
			add(line + " · " + traceTime(call.duration))
			addChildren(call.id)
		}
	}
	return telegram.RichHeader(phase, details.String(), normalHeader)
}
