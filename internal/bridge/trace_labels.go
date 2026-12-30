package bridge

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
)

// Tool names can come from arbitrary extensions. Only known identifiers may
// reach Telegram or the panel; a new tool still gets a useful generic phase.
var traceTools = map[string]struct{ en, zh string }{
	"read":           {"Reading a file", "正在阅读文件"},
	"write":          {"Writing a file", "正在写入文件"},
	"edit":           {"Editing a file", "正在修改文件"},
	"grep":           {"Searching file contents", "正在搜索文件内容"},
	"find":           {"Looking up relevant files", "正在查找相关文件"},
	"glob":           {"Finding files", "正在查找文件"},
	"web_search":     {"Searching the web", "正在查找网上的资料"},
	"bash":           {"Running a command", "正在执行命令"},
	"eval":           {"Running code", "正在运行代码"},
	"task":           {"Delegating work", "正在分派子任务"},
	"wait":           {"Waiting for results", "正在等待结果"},
	"todo":           {"Updating the checklist", "正在更新任务清单"},
	"goal":           {"Checking the current goal", "正在核对目标"},
	"recall":         {"Recalling a memory", "正在回忆之前的事"},
	"retain":         {"Saving a memory", "正在记下一件事"},
	"agenda":         {"Checking the agenda", "正在整理日程"},
	"chronicle":      {"Reviewing shared memories", "正在整理共同经历"},
	"experiments":    {"Reviewing experiments", "正在整理实验"},
	"interests":      {"Reviewing personal projects", "正在整理手头的事"},
	"maintenance":    {"Checking the environment", "正在检查运行环境"},
	"outreach":       {"Preparing a message", "正在准备消息"},
	"personal_media": {"Preparing media", "正在处理图片或贴纸"},
	"sharing":        {"Organizing ideas to share", "正在整理想分享的事"},
	"watchers":       {"Checking background tasks", "正在查看后台任务"},
	"telegram_send":  {"Sending an attachment", "正在发送附件"},
	socialTool:       {"Preparing a reply", "正在准备回复"},
}

func traceToolName(name string) string {
	if _, ok := traceTools[name]; ok {
		return name
	}
	return ""
}

// Check before truncation. Declared display fields may still quote a path,
// an authorization header, an assignment or a pasted shell command.
var unsafeTraceText = regexp.MustCompile(`(?i)[\\/\x00-\x08\x0b\x0c\x0e-\x1f\x7f\x{202a}-\x{202e}\x{2066}-\x{2069}]|(?:bearer|authorization|password|api[_-]?key|token|secret)\s*[:= ]|\b(?:sk-|ghp_|github_pat_)[a-z0-9_-]{8,}|[a-z0-9_-]{40,}|\$\(|&&|\|\||-----BEGIN `)
var traceFileName = regexp.MustCompile(`^[\p{L}\p{N}_-][\p{L}\p{N}_ .-]{0,47}$`)

func traceLabel(s string, limit int) string {
	if len(s) > 1024 || strings.ContainsAny(s, "\r\n`") || unsafeTraceText.MatchString(s) {
		return ""
	}
	return menuText(s, limit)
}

// OMP can lift i to intent; host tools carry arguments separately. Never
// inspect command lines, search queries, tool outputs or child assignments.
func (b *Bridge) traceIntent(name string, raw []byte) string {
	label, known := traceTools[name]
	if !known {
		return b.local("Using a tool", "正在使用工具")
	}
	type args struct{ I, Path string }
	var event struct {
		Intent          string
		Args, Arguments args
	}
	if json.Unmarshal(raw, &event) == nil {
		for _, text := range [...]string{event.Args.I, event.Arguments.I, event.Intent} {
			if intent := traceLabel(text, 88); intent != "" {
				return intent
			}
		}
		if name == "read" || name == "write" || name == "edit" {
			path := event.Args.Path
			if path == "" {
				path = event.Arguments.Path
			}
			file, _, _ := strings.Cut(filepath.Base(path), ":")
			if !strings.Contains(path, "://") && !strings.ContainsAny(path, "?#\r\n\\") && traceFileName.MatchString(file) && !unsafeTraceText.MatchString(file) {
				verb := b.local("Reading", "阅读")
				if name == "edit" {
					verb = b.local("Editing", "修改")
				} else if name == "write" {
					verb = b.local("Writing", "写入")
				}
				return verb + " " + file
			}
		}
	}
	return b.local(label.en, label.zh)
}
