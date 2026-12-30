package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"omp-telegram/internal/omp"
	"omp-telegram/internal/store"
)

type panelModelRole struct {
	Role  string `json:"role"`
	Model string `json:"model"`
	Auto  bool   `json:"auto,omitempty"`
}

var panelRoleName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

// The native picker resolves roles in the live session, including presets and
// custom roles outside the cycle order. Don't expose the provider's raw labels.
func (v *panelModelView) loadRoleMetadata(ctx context.Context, client *omp.Client) {
	if len(v.Models) == 0 {
		return
	}
	raw, err := client.Call(ctx, "get_model_picker", map[string]any{"limit": len(v.Models)})
	if err != nil {
		return
	}
	v.applyPicker(raw)
}

func (v *panelModelView) applyPicker(raw json.RawMessage) {
	var picker struct {
		Rows []struct {
			omp.Model
			Roles []struct {
				Role string
				Auto bool
			}
			Thinking    []string
			OverContext bool
		}
	}
	if json.Unmarshal(raw, &picker) != nil || len(picker.Rows) == 0 {
		return
	}
	byID := make(map[string]*panelModelChoice, len(v.Models))
	for i := range v.Models {
		byID[v.Models[i].ID] = &v.Models[i]
	}
	for _, row := range picker.Rows {
		m := byID[panelModelID(row.Model)]
		if m == nil {
			continue
		}
		m.OverContext = row.OverContext
		if m.Reasoning == nil && slices.ContainsFunc(row.Thinking, func(level string) bool {
			return level != "off" && level != "auto" && omp.ValidThinkingSelector(level)
		}) {
			supported := true
			m.Reasoning = &supported
		}
		for _, role := range row.Roles {
			if role.Role != "default" && panelRoleName.MatchString(role.Role) {
				v.Roles = append(v.Roles, panelModelRole{Role: role.Role, Model: m.ID, Auto: role.Auto})
			}
		}
	}
}

type panelModelHistory struct {
	recent   []string
	failures map[string]panelModelFailure
}

type panelModelFailure struct {
	kind string
	at   time.Time
}

func (h *panelModelHistory) use(id string) {
	if id == "" || len(h.recent) > 0 && h.recent[0] == id {
		return
	}
	if i := slices.Index(h.recent, id); i >= 0 {
		h.recent = slices.Delete(h.recent, i, i+1)
	}
	h.recent = slices.Insert(h.recent[:min(len(h.recent), 7)], 0, id)
}

func (h *panelModelHistory) record(id, failure string, now time.Time) {
	if id == "" {
		return
	}
	h.use(id)
	if failure == "" {
		return
	}
	if h.failures == nil {
		h.failures = make(map[string]panelModelFailure)
	}
	if len(h.failures) >= 64 {
		var oldest string
		for key, f := range h.failures {
			if oldest == "" || f.at.Before(h.failures[oldest].at) {
				oldest = key
			}
		}
		delete(h.failures, oldest)
	}
	h.failures[id] = panelModelFailure{kind: failure, at: now}
}

func modelFailureKind(m message) string {
	if m.StopReason == "aborted" || m.StopReason != "error" && m.ErrorMessage == "" && m.ErrorClassificationMessage == "" && m.ErrorStatus == 0 {
		return ""
	}
	if m.ErrorStatus == 429 || isRateLimitedError(m.ErrorMessage) || isRateLimitedError(m.ErrorClassificationMessage) {
		return "429"
	}
	if m.ErrorStatus == 404 || m.ErrorStatus == 503 {
		return "unavailable"
	}
	return "failure"
}

// Record identities and categories only; never retain diagnostics or output.
func (w *worker) observePanelModel(e rpcEvent) {
	if e.Type != "message_end" || !w.personal() {
		return
	}
	var m message
	if json.Unmarshal(e.Message, &m) != nil || m.Role != "assistant" || m.StopReason == "aborted" {
		return
	}
	failure := modelFailureKind(m)
	if w.key.thread == 0 && w.taskRunning() && m.ModelID != "" && m.Provider != "" {
		if failure != "" {
			w.b.recordSignal(store.ModelFailure)
		} else if m.StopReason == "stop" || m.StopReason == "length" {
			w.b.recordSignal(store.ModelSuccess)
		}
	}
	if w.usesPanelDisplay() {
		id := panelModelID(omp.Model{Provider: m.Provider, ID: m.ModelID})
		w.panelModelHistory.record(id, failure, time.Now())
	}
}

// Favorites are per topic, so all writes to a given file belong to one actor.
func (w *worker) populateModelHistory(op *panelModelOperation) error {
	file := filepath.Join(w.b.cfg.DataDir, fmt.Sprintf("panel-models-%d-%d-%d.json", w.b.bot.ID, w.key.chat, w.key.thread))
	var favorites []string
	data, err := os.ReadFile(file)
	if err == nil {
		if err := json.Unmarshal(data, &favorites); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if op.call.Action == "model_favorite" {
		i := slices.Index(favorites, op.selection)
		if op.favorite && i < 0 {
			favorites = append(favorites, op.selection)
		} else if !op.favorite && i >= 0 {
			favorites = slices.Delete(favorites, i, i+1)
		}
		f, err := os.CreateTemp(w.b.cfg.DataDir, ".panel-models-*")
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		if err := json.NewEncoder(f).Encode(favorites); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		if err := os.Rename(f.Name(), file); err != nil {
			return err
		}
	}
	h := &w.panelModelHistory
	op.view.Recent = slices.Clone(h.recent)
	for i := range op.view.Models {
		m := &op.view.Models[i]
		m.Favorite = slices.Contains(favorites, m.ID)
		if f, ok := h.failures[m.ID]; ok && time.Since(f.at) < 24*time.Hour {
			m.Failure = f.kind
		}
	}
	return nil
}

func (op *panelModelOperation) parseSelection() bool {
	p := op.call
	switch p.Action {
	case "models":
		return p.Value == ""
	case "status":
		return p.Value == "" || p.Value == "detail"
	case "thinking":
		return omp.ValidThinkingSelector(p.Value)
	case "model":
		op.selection = p.Value
	case "model_favorite":
		if len(p.Value) < 2 || p.Value[0] != '+' && p.Value[0] != '-' {
			return false
		}
		op.selection, op.favorite = p.Value[1:], p.Value[0] == '+'
	case "model_once":
		var request struct{ Model, Prompt string }
		if json.Unmarshal([]byte(p.Value), &request) != nil {
			return false
		}
		op.selection, op.prompt = request.Model, strings.TrimSpace(request.Prompt)
		if op.prompt == "" || strings.HasPrefix(op.prompt, "/") || strings.HasPrefix(op.prompt, "!") || strings.ContainsRune(op.prompt, 0) {
			return false
		}
	default:
		return false
	}
	return op.selection != ""
}
