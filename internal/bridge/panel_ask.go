package bridge

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/url"
	"strconv"
	"strings"

	"omp-telegram/internal/i18n"
	"omp-telegram/internal/telegram"
)

// The URL identifies a single delivered interaction. It grants no access on
// its own; both reads and writes run on the authenticated owner's worker.
func (w *worker) renderPanelAsk(a *askRequest) {
	u, err := url.Parse(w.b.cfg.PanelURL)
	if err != nil {
		a.panel = false
		w.renderAsk(a)
		return
	}
	query := u.Query()
	query.Set("page", "ask")
	query.Set("thread", strconv.FormatInt(w.key.thread, 10))
	query.Set("ask", a.token)
	u.RawQuery = query.Encode()
	keyboard := &telegram.Keyboard{InlineKeyboard: [][]telegram.Button{
		{{Text: w.b.local("Open form", "打开填写"), WebApp: &telegram.WebAppInfo{URL: u.String()}}},
		{{Text: w.b.local("Use chat", "聊天回答"), CallbackData: a.token + ":chat"}, {Text: w.tr(i18n.Msg.Cancel), CallbackData: a.token + ":cancel"}},
	}}
	w.deliverAsk(a, w.askQuestionIntro(a.displayQuestion()), keyboard, "", nil)
}

func (w *worker) panelAskPending() bool {
	a := w.ask
	if a == nil || !a.panel || a.cancel != nil || w.uiStopped || w.exportingSession != "" || a.user != w.key.chat || !w.askScope(a) {
		return false
	}
	_, connected := w.runtimeClient()
	c, ok := w.confirms[a.token]
	return connected && ok && c.action == "ask" && c.user == a.user && c.generation == a.generation &&
		c.epoch == a.epoch && c.messageID == a.messageID && a.messageID != 0
}

type panelAskOption struct {
	Label    string `json:"label"`
	Detail   string `json:"detail,omitempty"`
	Selected bool   `json:"selected,omitempty"`
}

type panelAskField struct {
	Question    string           `json:"question"`
	Header      string           `json:"header,omitempty"`
	Options     []panelAskOption `json:"options,omitempty"`
	Multi       bool             `json:"multi,omitempty"`
	Other       bool             `json:"other,omitempty"`
	Required    bool             `json:"required,omitempty"`
	Kind        string           `json:"kind,omitempty"`
	Text        string           `json:"text,omitempty"`
	Placeholder string           `json:"placeholder,omitempty"`
	Min         *float64         `json:"min,omitempty"`
	Max         *float64         `json:"max,omitempty"`
	MinLength   int              `json:"minLength,omitempty"`
	MaxLength   int              `json:"maxLength,omitempty"`
}

// Never expose the native HTML, hidden fields, internal IDs or option values.
func (a *askRequest) panelFields() []panelAskField {
	fields := make([]panelAskField, len(a.questions))
	for i, q := range a.questions {
		f := &fields[i]
		f.Question, f.Header, f.Multi = q.Question, q.Header, q.Multi
		f.Options = make([]panelAskOption, len(q.Options))
		for j, o := range q.Options {
			f.Options[j] = panelAskOption{Label: o.Label, Detail: askOptionDetail(o)}
		}
		switch a.method {
		case "form":
			field := a.form.fields[i]
			f.Kind, f.Required, f.Other = field.inputType, field.required, field.other
			f.Text, f.Placeholder = field.value, field.placeholder
			f.Min, f.Max, f.MinLength, f.MaxLength = field.min, field.max, field.minLength, field.maxLength
			for j, selected := range field.selected {
				f.Options[j].Selected = selected
			}
		case "ask":
			f.Other, f.Required = true, !q.Multi
		default:
			f.Kind, f.Placeholder = a.method, a.placeholder
			if a.prefill != nil {
				f.Text = *a.prefill
			}
		}
	}
	return fields
}

type panelAskSubmission struct {
	Token  string `json:"token"`
	Fields []struct {
		Selected []*int  `json:"selected"`
		Text     *string `json:"text"`
	} `json:"fields"`
}

func (w *worker) panelAsk(p *panelCall) {
	const expired = "这个问题已结束或已更换，请回到聊天查看。"
	if !w.panelAskPending() {
		p.fail(expired)
		return
	}
	a := w.ask
	if p.Action == "ask" {
		if p.Value != "" && p.Value != a.token {
			p.fail(expired)
			return
		}
		p.ok(map[string]any{"token": a.token, "fields": a.panelFields()})
		return
	}
	if p.Action == "askCancel" {
		if p.Value != a.token {
			p.fail(expired)
			return
		}
		w.askCancelReceipt = true
		w.endAsk(true)
		p.ok(true)
		return
	}
	var submission panelAskSubmission
	dec := json.NewDecoder(strings.NewReader(p.Value))
	dec.DisallowUnknownFields()
	if dec.Decode(&submission) != nil || dec.Decode(new(any)) != io.EOF || submission.Token != a.token {
		p.fail(expired)
		return
	}
	response, problem := a.panelResponse(submission)
	if problem != "" {
		p.fail(problem)
		return
	}
	w.endAsk(false)
	w.sendAskResponse(a, response)
	p.ok(true)
}

// Validate the entire submission before consuming the interaction. A rejected
// field must not mutate defaults or leave partially committed answers behind.
func (a *askRequest) panelResponse(submission panelAskSubmission) (map[string]any, string) {
	if len(submission.Fields) != len(a.questions) {
		return nil, "问题数量不符，请刷新后重试。"
	}
	var data map[string]any
	var answers []askAnswer
	if a.form != nil {
		data = maps.Clone(a.formData)
	} else if a.method == "ask" {
		answers = make([]askAnswer, len(a.questions))
	}
	for i, input := range submission.Fields {
		q := a.questions[i]
		if input.Text == nil || input.Selected == nil {
			return nil, fmt.Sprintf("请检查第 %d 项的回答。", i+1)
		}
		text := *input.Text
		selected := make(map[int]bool, len(input.Selected))
		for _, j := range input.Selected {
			if j == nil || *j < 0 || *j >= len(q.Options) || selected[*j] {
				return nil, fmt.Sprintf("请检查第 %d 项的选项。", i+1)
			}
			selected[*j] = true
		}
		if !q.Multi && (len(selected) > 1 || len(selected) == 1 && strings.TrimSpace(text) != "") {
			return nil, fmt.Sprintf("第 %d 项只能选一个答案。", i+1)
		}
		switch a.method {
		case "form":
			field := a.form.fields[i]
			value, reason := askFormAnswer(field, selected, text)
			if reason != "" {
				return nil, fmt.Sprintf("请检查第 %d 项的回答。", i+1)
			}
			if value != nil {
				data[field.name] = value
			}
		case "ask":
			text = strings.TrimSpace(text)
			if !q.Multi && len(selected) == 0 && text == "" {
				return nil, fmt.Sprintf("请回答第 %d 项。", i+1)
			}
			answer := askAnswer{ID: q.ID, SelectedOptions: make([]string, 0, len(selected)), CustomInput: text}
			for j, option := range q.Options {
				if selected[j] {
					answer.SelectedOptions = append(answer.SelectedOptions, option.Label)
				}
			}
			answers[i] = answer
		default:
			return map[string]any{"value": text}, ""
		}
	}
	if a.form != nil {
		return map[string]any{"data": data}, ""
	}
	return map[string]any{"answers": answers}, ""
}
