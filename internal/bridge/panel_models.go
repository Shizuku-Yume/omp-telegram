package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"omp-telegram/internal/i18n"
	"omp-telegram/internal/omp"
)

type panelModelChoice struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Window      int64  `json:"window,omitempty"`
	Image       *bool  `json:"image,omitempty"`
	Reasoning   *bool  `json:"reasoning,omitempty"`
	OverContext bool   `json:"overContext,omitempty"`
	Favorite    bool   `json:"favorite,omitempty"`
	Failure     string `json:"failure,omitempty"`
}

type panelModelView struct {
	Model    string             `json:"model"`
	Thinking string             `json:"thinking"`
	Models   []panelModelChoice `json:"models,omitzero"`
	Levels   []string           `json:"levels"`
	Status   string             `json:"status,omitempty"`
	Context  string             `json:"context"`
	Percent  *float64           `json:"percent,omitempty"`
	Recent   []string           `json:"recent,omitempty"`
	Roles    []panelModelRole   `json:"roles,omitempty"`
	Once     *panelOnceView     `json:"once,omitempty"`
}

type panelModelOperation struct {
	call *panelCall
	// The lane publishes these fields through operationResult. Interruption
	// only needs the immutable call, never the in-flight result.
	view      panelModelView
	failure   string
	uncertain bool
	selection string
	prompt    string
	favorite  bool
}

func (p *panelCall) changesModel() bool { return p.Action == "model" || p.Action == "thinking" }

const panelModelBusy = "当前有任务或操作正在进行, 请稍后再试."

func (w *worker) panelModels(p *panelCall) {
	if p.Action == "model_result" || p.Action == "model_cancel" {
		w.panelOnceResult(p)
		return
	}
	if w.panelModel != nil || w.controlInProgress() || (p.changesModel() || p.Action == "model_once") &&
		(w.sessionControlBusy() || w.taskActive() || len(w.queue) != 0 || w.ask != nil || w.askSending != 0) {
		p.fail(panelModelBusy)
		return
	}
	op := &panelModelOperation{call: p}
	if !op.parseSelection() {
		p.fail("无效的模型或任务. 请使用普通文字, 不要输入命令.")
		return
	}
	if p.Action == "model_once" && w.panelOnceRunning() {
		p.fail("已有一次性任务正在运行.")
		return
	}
	client, err := w.ensureRuntime()
	if err != nil {
		p.fail("无法连接当前会话, 请先新建或恢复会话.")
		return
	}
	if p.changesModel() {
		w.beginControlOperation(controlModel)
	}
	w.panelModel = op
	configured := w.configuredThinking
	w.startOperation("panel_models", client, func(ctx context.Context) (json.RawMessage, error) {
		return nil, op.run(ctx, client, configured)
	}, 0, "", op)
}

func (w *worker) interruptPanelModel() {
	if op := w.panelModel; op != nil {
		w.panelModel = nil
		if op.call.changesModel() && w.controlOp == controlModel {
			w.endControlOperation()
		}
		op.call.fail("会话已中断, 请刷新查看当前设置.")
	}
}

func (w *worker) panelModelsFinished(result operationResult) {
	op := w.panelModel
	if op == nil || result.meta != op {
		return
	}
	p := op.call
	client, connected := w.runtimeClient()
	if !connected || result.generation != w.binding.Generation || client.ID() != result.clientID || result.turn != w.turn || p.changesModel() && w.controlOp != controlModel {
		w.interruptPanelModel()
		return
	}
	w.panelModel = nil
	if p.changesModel() {
		w.endControlOperation()
	}
	if op.uncertain {
		w.releaseRuntimeWithReason(true, "failure")
		p.fail("无法确认设置是否生效, 请刷新查看当前设置.")
		return
	}
	if op.failure != "" {
		p.fail(op.failure)
		return
	}
	if result.err != nil || result.cancelled {
		p.fail("无法读取当前模型或会话状态, 请稍后重试.")
		return
	}
	if p.changesModel() {
		w.configuredThinking = op.view.Thinking
		w.touchBinding()
	}
	if p.Action == "model_once" {
		w.startPanelOnce(op)
		return
	}
	if p.Action == "model" {
		w.panelModelHistory.use(op.view.Model)
	}
	if p.Action == "models" || p.Action == "model_favorite" {
		op.view.Once = w.panelOnceSnapshot()
		if err := w.populateModelHistory(op); err != nil {
			p.fail("无法读取或保存收藏, 请稍后重试.")
			return
		}
	}
	w.cachePanelStatus(op.view)
	p.ok(op.view)
}

// Keep discovery, validation and readback on one serialized RPC lane. Once a
// setter is submitted, a disconnected browser must not cancel verification.
func (op *panelModelOperation) run(ctx context.Context, client *omp.Client, configured string) error {
	p := op.call
	query, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(p.ctx, cancel)
	defer stop()
	var selection omp.Model
	if p.Action == "models" || op.selection != "" {
		raw, err := client.Call(query, "get_available_models", nil)
		if err != nil {
			return err
		}
		op.view.Models, err = panelModelCatalog(raw)
		if err != nil {
			return err
		}
		if p.Action == "models" {
			op.view.loadRoleMetadata(query, client)
		}
		if op.selection != "" {
			if !slices.ContainsFunc(op.view.Models, func(m panelModelChoice) bool { return m.ID == op.selection }) {
				op.failure = "该模型已不可用, 请刷新模型列表."
				return nil
			}
			selection.Provider, selection.ID, _ = strings.Cut(op.selection, "/")
		}
	}
	raw, err := client.Call(query, "get_state", nil)
	if err != nil {
		return err
	}
	var state panelModelState
	if err := json.Unmarshal(raw, &state); err != nil {
		return err
	}
	state.fill(&op.view, configured)
	if p.Action == "status" {
		var stats json.RawMessage
		if p.Value == "detail" {
			statsCtx, done := context.WithTimeout(query, 3*time.Second)
			defer done()
			stats, _ = client.Call(statsCtx, "get_session_stats", nil)
		}
		op.view.Status = state.status(op.view, stats)
	}
	if !p.changesModel() {
		return nil
	}
	if idle, _ := confirmedRuntimeIdle(raw); !idle {
		op.failure = panelModelBusy
		return nil
	}
	var method string
	var args map[string]any
	if p.Action == "model" {
		method, args = "set_model", map[string]any{"provider": selection.Provider, "modelId": selection.ID}
	} else {
		if op.view.Model == "" || !slices.Contains(op.view.Levels, p.Value) {
			op.failure = "当前模型不支持该思考级别, 请刷新后重新选择."
			return nil
		}
		method, args = "set_thinking_level", map[string]any{"level": p.Value}
	}
	if err := p.ctx.Err(); err != nil {
		return err
	}
	ack, err := client.Call(ctx, method, args)
	if err != nil {
		op.uncertain = uncertainOperationOutcome(err, false)
		op.failure = "OMP 未接受该设置, 请刷新后重新选择."
		return err
	}
	op.uncertain = true
	raw, err = client.Call(ctx, "get_state", nil)
	if err != nil {
		return err
	}
	var after panelModelState
	if err := json.Unmarshal(raw, &after); err != nil {
		return err
	}
	after.fill(&op.view, "")
	if p.Action == "model" {
		var selected omp.Model
		if json.Unmarshal(ack, &selected) != nil || selected != selection || after.Model != selection {
			return nil
		}
	} else if after.Model != state.Model || op.view.Thinking != p.Value || !slices.Contains(op.view.Levels, p.Value) {
		return nil
	}
	op.uncertain = false
	return nil
}

func panelModelID(m omp.Model) string {
	if m.Provider == "" || m.ID == "" || strings.Contains(m.Provider, "/") || strings.HasPrefix(m.ID, "/") ||
		strings.HasPrefix(m.ID, "~/") || strings.HasPrefix(m.ID, "./") {
		return ""
	}
	id := m.Provider + "/" + m.ID
	if len(id) > 2049 || strings.ContainsAny(id, `\?#`) || strings.Contains(id, "//") || strings.Contains(id, "/../") || strings.IndexFunc(id, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}) >= 0 {
		return ""
	}
	return id
}

func panelModelCatalog(raw json.RawMessage) ([]panelModelChoice, error) {
	var catalog struct {
		Models []struct {
			omp.Model
			ContextWindow int64           `json:"contextWindow"`
			Input         []string        `json:"input"`
			Reasoning     json.RawMessage `json:"reasoning"`
		} `json:"models"`
	}
	if json.Unmarshal(raw, &catalog) != nil || catalog.Models == nil {
		return nil, errors.New("invalid model catalog")
	}
	choices := make([]panelModelChoice, 0, len(catalog.Models))
	seen := make(map[string]bool, len(catalog.Models))
	for _, model := range catalog.Models {
		id := panelModelID(model.Model)
		if id != "" && !seen[id] {
			seen[id] = true
			choice := panelModelChoice{ID: id, Label: model.ID, Window: max(0, model.ContextWindow)}
			if len(model.Input) > 0 {
				image := slices.Contains(model.Input, "image")
				choice.Image = &image
			}
			if string(model.Reasoning) == "true" || string(model.Reasoning) == "false" {
				reasoning := string(model.Reasoning) == "true"
				choice.Reasoning = &reasoning
			}
			choices = append(choices, choice)
		}
	}
	return choices, nil
}

type panelModelState struct {
	statusState
	ThinkingLevel  string          `json:"thinkingLevel"`
	ThinkingLevels json.RawMessage `json:"thinkingLevels"`
}

func (s panelModelState) fill(view *panelModelView, fallback string) {
	view.Model = panelModelID(s.Model)
	view.Context = s.contextText(i18n.Chinese)
	view.Percent = nil
	if usage := s.ContextUsage; usage != nil {
		var percent float64
		switch {
		case usage.Percent != nil && validStatusNumber(*usage.Percent):
			percent = *usage.Percent
		case usage.Tokens != nil && *usage.Tokens >= 0 && usage.ContextWindow != nil && *usage.ContextWindow > 0:
			percent = float64(*usage.Tokens) / float64(*usage.ContextWindow) * 100
		default:
			percent = -1
		}
		if percent >= 0 {
			percent = min(100, percent)
			view.Percent = &percent
		}
	}
	view.Thinking = ""
	view.Levels = []string{}
	// A missing ladder is not evidence that legacy hard-coded levels work.
	if s.ThinkingLevels != nil {
		settings := modelSettings{ThinkingLevel: s.ThinkingLevel, ConfiguredThinking: s.Thinking, ThinkingLevels: s.ThinkingLevels}
		levels := settings.thinkingOptions()
		if len(levels) == 0 {
			return
		}
		view.Levels = levels
	}
	view.Thinking = s.Thinking.Or(fallback)
	if view.Thinking == "" && !s.Thinking.Invalid() && validEffectiveThinking(s.ThinkingLevel) {
		view.Thinking = s.ThinkingLevel
	}
}

func (s panelModelState) status(view panelModelView, raw json.RawMessage) string {
	model, thinking := view.Model, view.Thinking
	if model == "" {
		model = "未知"
	}
	if thinking == "" {
		thinking = "不可用"
	} else if thinking == "auto" && validEffectiveThinking(s.ThinkingLevel) {
		thinking += " (当前 " + s.ThinkingLevel + ")"
	}
	text := fmt.Sprintf("模型: %s\n思考级别: %s\n快速模式: %s\n上下文: %s\n输出速度: %s", model, thinking, s.fastText(i18n.Chinese), s.contextText(i18n.Chinese), s.speedText(i18n.Chinese))
	var stats struct {
		Tokens struct {
			Total *int64 `json:"total"`
		} `json:"tokens"`
		Cost *float64 `json:"cost"`
	}
	if json.Unmarshal(raw, &stats) == nil {
		if total := stats.Tokens.Total; total != nil && *total >= 0 {
			text += "\n会话用量: " + statusTokens(*total) + " tokens"
		}
		if stats.Cost != nil && validStatusNumber(*stats.Cost) && *stats.Cost > 0 {
			text += fmt.Sprintf("\n估算费用: $%.4f", *stats.Cost)
		}
	}
	return text
}
