package bridge

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const panelDisplayFile = "panel-display.json"

type panelDisplay struct {
	Progress bool `json:"progress"`
	Thinking bool `json:"thinking"`
	Todo     bool `json:"todo"`
	Details  bool `json:"details"`
	Status   bool `json:"status"`
}

func (b *Bridge) configuredDisplay() panelDisplay {
	progress := !b.cfg.ProgressMessagesDisabled()
	bar := &b.cfg.StatusBar
	return panelDisplay{
		Progress: progress,
		Thinking: b.cfg.ShowThinking,
		Todo:     b.cfg.ShowTodo || b.cfg.ProgressMode == "verbose",
		Details:  progress,
		Status:   len(bar.Fields("progress")) != 0 || len(bar.Fields("intermediate")) != 0 || len(bar.Fields("final")) != 0,
	}
}

func (b *Bridge) panelDisplay() panelDisplay {
	if saved := b.display.Load(); saved != nil {
		return *saved
	}
	return b.configuredDisplay()
}

// Require a complete replacement. In particular, null, repeated names and
// omitted switches must never silently change a privacy preference.
func parsePanelDisplay(value string) (panelDisplay, error) {
	var d panelDisplay
	fields := map[string]*bool{"progress": &d.Progress, "thinking": &d.Thinking, "todo": &d.Todo, "details": &d.Details, "status": &d.Status}
	invalid := errors.New("invalid panel display settings")
	dec := json.NewDecoder(strings.NewReader(value))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return panelDisplay{}, invalid
	}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] == nil {
			return panelDisplay{}, invalid
		}
		token, err := dec.Token()
		on, ok := token.(bool)
		if err != nil || !ok {
			return panelDisplay{}, invalid
		}
		*fields[name] = on
		delete(fields, name)
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') || len(fields) != 0 {
		return panelDisplay{}, invalid
	}
	if _, err := dec.Token(); err != io.EOF {
		return panelDisplay{}, invalid
	}
	return d, nil
}

func (b *Bridge) loadPanelDisplay() error {
	if !b.panelEnabled() {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(b.cfg.DataDir, panelDisplayFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	d, err := parsePanelDisplay(string(data))
	if err != nil {
		return err
	}
	b.display.Store(&d)
	return nil
}

// The panel serializes writers. Publish the immutable snapshot to all topic
// workers only after atomically replacing the previous file in DataDir.
func (b *Bridge) savePanelDisplay(value string) (panelDisplay, error) {
	d, err := parsePanelDisplay(value)
	if err != nil {
		return panelDisplay{}, err
	}
	file, err := os.CreateTemp(b.cfg.DataDir, ".panel-display-*")
	if err != nil {
		return panelDisplay{}, err
	}
	defer os.Remove(file.Name())
	if err := json.NewEncoder(file).Encode(d); err != nil {
		file.Close()
		return panelDisplay{}, err
	}
	if err := file.Close(); err != nil {
		return panelDisplay{}, err
	}
	if err := os.Rename(file.Name(), filepath.Join(b.cfg.DataDir, panelDisplayFile)); err != nil {
		return panelDisplay{}, err
	}
	b.display.Store(&d)
	return d, nil
}

func (w *worker) usesPanelDisplay() bool {
	return w.b != nil && w.b.panelEnabled() && w.personal()
}

func (w *worker) displaySettings() panelDisplay {
	if w.usesPanelDisplay() {
		return w.b.panelDisplay()
	}
	return w.b.configuredDisplay()
}

func (w *worker) typingDisabled() bool {
	return w.b.cfg.ProgressMode == "off" && !(w.usesPanelDisplay() && w.b.display.Load() != nil)
}

// Panel progress always uses the safe summary, including the editable
// fallback on Telegram servers without native draft support.
func (w *worker) verboseProgress() bool {
	return w.b != nil && w.b.cfg.ProgressMode == "verbose" && !w.usesPanelDisplay()
}

func (w *worker) collectTrace() bool {
	if !w.personal() {
		return false
	}
	d := w.displaySettings()
	return d.Progress || d.Details || w.usesPanelDisplay()
}

func (w *worker) showThinkingPreview() bool {
	d := w.displaySettings()
	return d.Thinking && (d.Progress || d.Details && w.personal())
}

// Outside the panel show_todo=false still allows the count without task text.
func (w *worker) showTodoProgress() bool {
	return !w.usesPanelDisplay() || w.b.panelDisplay().Todo
}
