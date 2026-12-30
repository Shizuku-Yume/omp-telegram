package bridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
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
	running, recent          []traceCall
	children                 []traceChild
	delegations              []traceChild
	finished, failed, social int
	retries, compactions     int
	publicSummary            string
	closedTodo               todoProgress
	childrenOmitted          bool
	usage                    traceUsage
	log                      *timelineLog
}

type traceCall struct {
	id, name, intent string
	started          time.Time
	duration         time.Duration
	failed           bool
}

func (w *worker) traceActive() bool {
	t := &w.progress.Trace
	for _, call := range t.running {
		if call.name != socialTool {
			return true
		}
	}
	return t.finished > t.social || t.failed != 0 || t.retries != 0 || t.compactions != 0 || (w.progress.Todo.total != 0 || t.closedTodo.total != 0) && w.showTodoProgress()
}

func (t *personalTrace) waiting() bool {
	return len(t.running) == 1 && t.running[0].name == "wait"
}

func (w *worker) traceSummary(text string) {
	if text == "" || unsafeTraceText.MatchString(text) {
		return
	}
	t := &w.progress.Trace
	t.publicSummary = strings.Clone(telegram.TailForTelegram(text, min(500, w.thinkingPreviewLimit())))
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
			w.traceSummary(summary)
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
				w.traceSummary(summary)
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
		name := traceToolName(e.ToolName)
		intent := w.b.traceIntent(name, raw)
		for i := range t.running {
			if t.running[i].id == e.ToolCallID {
				t.running[i].name, t.running[i].intent = name, intent
				return
			}
		}
		if name == "task" && e.Type == "tool_execution_start" {
			w.timelineLog().rememberParent(e.ToolCallID)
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
			name := traceToolName(tool.Name)
			call = traceCall{id: tool.ID, name: name, intent: w.b.traceIntent(name, nil), started: tool.StartedAt}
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
		if call.name == socialTool {
			t.social++
		}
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
			w.traceSummary(block.Thinking)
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

// Do not churn a draft every second just for the clock. Completed work gets
// the measured whole seconds; live time advances in five-second steps.
func traceDuration(d time.Duration, live bool) string {
	if live {
		d = d.Truncate(5 * time.Second)
	}
	if d < time.Second {
		return ""
	}
	return " · " + d.Truncate(time.Second).String()
}

func (c *traceCall) description() string {
	if c.name == "" {
		return c.intent
	}
	return c.intent + " · " + c.name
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
	case w.compacting:
		return w.tr(i18n.Msg.CompactingContext)
	case w.ask != nil || w.askSending != 0:
		return b.local("Waiting for your reply", "等你回复")
	case w.progress.Retrying:
		return w.tr(i18n.Msg.RetryingAutomatically)
	case w.awaitingContinuation:
		return b.local("Waiting to resume", "等待继续处理")
	case t.waiting():
		return b.local("Waiting for results", "正在等待结果")
	case len(t.running) != 0:
		return t.running[len(t.running)-1].intent
	case len(w.progress.ActiveTools) != 0:
		return w.tr(i18n.Msg.RunningTools)
	case w.displaySettings().Thinking && w.progress.Thinking.active:
		return w.tr(i18n.Msg.ThinkingPhase)
	case w.stream.Len() > 0:
		return b.local("Writing a reply", "正在回复")
	default:
		return b.local("Working", "正在处理")
	}
}

func (w *worker) traceHeader(normalHeader string, final bool) string {
	return w.traceHeaderAt(normalHeader, final, time.Now())
}

func (w *worker) traceHeaderAt(normalHeader string, final bool, now time.Time) string {
	display := w.displaySettings()
	if !display.Status {
		normalHeader = ""
	}
	if final && !display.Details {
		return normalHeader
	}
	if final && !w.traceActive() && !(display.Thinking && w.progress.Trace.publicSummary != "" && !w.progress.StartedAt.IsZero() && now.Sub(w.progress.StartedAt) >= 5*time.Second) {
		if w.usesPanelDisplay() {
			return normalHeader
		}
		return ""
	}
	phase, details := w.traceText(now, final)
	return telegram.RichHeader(phase, details, normalHeader)
}

func (w *worker) traceText(now time.Time, final bool) (string, string) {
	t, b := &w.progress.Trace, w.b
	display := w.displaySettings()
	phase := w.tracePhase(final)
	todo := w.progress.Todo
	if final && todo.total == 0 {
		todo = t.closedTodo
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
	// Put real counts in the collapsed line too: basic drafts display only
	// this line, and an unfinished checklist is not a successful outcome.
	if todo.total > 0 && w.showTodoProgress() {
		phase += fmt.Sprintf(b.local(" · TODO %d/%d", " · 待办 %d/%d"), todo.closed-todo.abandoned, todo.total)
		if todo.abandoned > 0 {
			phase += fmt.Sprintf(b.local(", %d abandoned", ", %d 已放弃"), todo.abandoned)
		}
		if display.Todo {
			for _, row := range todo.rows[:min(len(todo.rows), 5)] {
				add(traceLabel(strings.Trim(row, "\n`"), 90))
			}
		}
	}
	if children := b.childProgress(t); children != "" {
		phase += " · " + children
	}
	if !w.progress.StartedAt.IsZero() {
		phase += traceDuration(now.Sub(w.progress.StartedAt), !final)
	}
	if !final {
		for _, call := range t.running {
			add("▶ " + call.description() + traceDuration(now.Sub(call.started), true))
		}
	}
	if t.compactions > 0 {
		add(fmt.Sprintf(b.local("Context compactions started: %d", "已开始压缩上下文 %d 次"), t.compactions))
	}
	if t.retries > 0 {
		add(fmt.Sprintf(b.local("Automatic retries: %d", "自动重试 %d 次"), t.retries))
	}
	add(b.delegationProgress(t.delegations))
	for _, child := range t.delegations[:min(len(t.delegations), traceLimit)] {
		add(b.traceChildLine(child))
	}
	// A detached child can finish well after the parent leaves recent calls.
	// Show open work first, then terminal outcomes, with a shared row cap.
	shown := 0
	for _, terminal := range []bool{false, true} {
		for _, child := range t.children {
			if shown == traceLimit {
				break
			}
			if terminalChild(child.status) == terminal {
				add(b.traceChildLine(child))
				shown++
			}
		}
	}
	if display.Thinking && t.publicSummary != "" {
		add(b.local("Thinking summary", "思考摘要") + "\n" + telegram.TailForTelegram(t.publicSummary, min(500, w.thinkingPreviewLimit())))
	}
	if t.finished > 0 {
		if !final {
			add(fmt.Sprintf(b.local("Tool calls: %d · Failed: %d", "工具调用 %d 次 · 失败 %d 次"), t.finished, t.failed))
		}
		for i := len(t.recent) - 1; i >= 0; i-- {
			call := t.recent[i]
			mark := "✓ "
			if call.failed {
				mark = "× "
			}
			add(mark + call.description() + traceDuration(call.duration, false))
		}
	}
	add(w.traceUsageText(final))
	if final && details.Len() == 0 && todo.total > 0 && w.showTodoProgress() {
		// Even count-only receipts should fold with the normal status bar.
		add(fmt.Sprintf(b.local("Still open: %d", "仍待处理: %d"), todo.total-todo.closed))
	}
	return phase, details.String()
}
