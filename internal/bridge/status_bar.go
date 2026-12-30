package bridge

import (
	"omp-telegram/internal/config"
	"omp-telegram/internal/i18n"
)

var (
	disabledStatusBar = config.StatusBar{Progress: [][]string{}, Final: [][]string{}}
	defaultStatusBar  config.StatusBar
)

// Use the configured field groups when available. Turning the bar back on
// with all three groups explicitly empty selects the standard compact fields.
func (w *worker) statusBar() *config.StatusBar {
	if w.usesPanelDisplay() {
		if !w.b.panelDisplay().Status {
			return &disabledStatusBar
		}
		if !w.b.configuredDisplay().Status {
			return &defaultStatusBar
		}
	}
	return &w.b.cfg.StatusBar
}

func (w *worker) renderStatusBar(kind string, values compactStatusFields) string {
	switch kind {
	case "progress":
		values.status = w.tr(i18n.Msg.Processing)
	case "intermediate":
		if w.personal() && !w.research.root {
			return ""
		}
		values.status = w.tr(i18n.Msg.Assistant)
	case "final":
		values.status = assistantCompletedIcon
	}
	fields := w.statusBar().Fields(kind)
	if kind == "progress" {
		return renderCompactFields(fields, values)
	}
	// Omit whole fields rather than truncating a dirty marker or literal fence.
	return renderCompactFieldsLimit(fields, values, assistantHeaderUnits)
}

func (w *worker) statusNeedsNative(kind string) bool {
	for _, group := range w.statusBar().Fields(kind) {
		for _, field := range group {
			switch field {
			case "model", "thinking", "fast", "context", "speed", "quota":
				return true
			}
		}
	}
	return false
}

func (w *worker) liveStatusNeedsNative() bool {
	return w.statusNeedsNative("intermediate") || !w.progressHidden() && w.statusNeedsNative("progress")
}
