package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

const widgetTestHTML = `<p id="status">看得到这张卡片吗？</p>
<button id="enable">看到了，启用提醒卡片</button>
<script>
const w=TelegramWidget,b=document.getElementById('enable'),s=document.getElementById('status');
function render(){if(w.chatData){s.textContent=w.chatData;b.disabled=true}}
w.onEvent('chatDataChanged',render);render();
b.addEventListener('click',()=>{
 if(b.disabled)return;
 b.disabled=true;s.textContent='正在测试…';
 w.request('enable').then(a=>{s.textContent=a.result;render()},()=>{
 s.textContent='未确认结果，请刷新面板查看。';render()});
});
</script>`

const testLifetime = 10 * time.Minute

// Only the owner's main actor changes the preference. The janitor may clear
// expired diagnostics, never enable a widget or touch a reminder message.
type widgetState struct {
	Bot     int64 `json:"bot"`
	Owner   int64 `json:"owner"`
	Enabled bool  `json:"enabled"`
	Test    int64 `json:"test,omitempty"`
	Expires int64 `json:"expires,omitempty"`
}

func (b *Bridge) widgetPath() string {
	return filepath.Join(b.cfg.DataDir, "reminder-widget.json")
}

func (b *Bridge) widgetState() (widgetState, error) {
	base := widgetState{Bot: b.bot.ID, Owner: b.cfg.AllowedUsers[0]}
	raw, err := os.ReadFile(b.widgetPath())
	if errors.Is(err, os.ErrNotExist) {
		return base, nil
	}
	if err != nil {
		return base, err
	}
	var s widgetState
	if err = json.Unmarshal(raw, &s); err != nil {
		return base, err
	}
	if s.Bot != base.Bot || s.Owner != base.Owner {
		return base, nil
	}
	return s, nil
}

// The reminder timer reads this same file between deliveries.
func (b *Bridge) saveWidget(s widgetState) error {
	b.widgetMu.Lock()
	defer b.widgetMu.Unlock()
	return b.saveWidgetLocked(s)
}

func (b *Bridge) saveWidgetLocked(s widgetState) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(b.cfg.DataDir, ".widget-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(raw)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), b.widgetPath())
}

func (b *Bridge) expireWidgetTest(ctx context.Context) {
	if !b.panelEnabled() || len(b.cfg.AllowedUsers) != 1 {
		return
	}
	s, err := b.widgetState()
	if err != nil || s.Test <= 0 || s.Expires > time.Now().Unix() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	// Telegram will not delete messages older than 48 hours.
	if time.Since(time.Unix(s.Expires, 0)) < 48*time.Hour-testLifetime && b.tg.Delete(ctx, s.Owner, s.Test) != nil {
		return
	}
	b.widgetMu.Lock()
	defer b.widgetMu.Unlock()
	if current, err := b.widgetState(); err == nil && current == s {
		s.Test, s.Expires = 0, 0
		_ = b.saveWidgetLocked(s)
	}
}

func (w *worker) panelWidget(p *panelCall) {
	b := w.b
	if w.key.thread != 0 || b.cfg.ActivityCommand == "" {
		p.fail("请在已接入提醒的主会话中设置卡片。")
		return
	}
	s, err := b.widgetState()
	if err != nil {
		p.fail("暂时无法读取卡片设置。")
		return
	}
	switch p.Value {
	case "":
		p.ok(map[string]bool{"enabled": s.Enabled, "pending": s.Test > 0 && s.Expires > time.Now().Unix()})
		return
	case "test":
		if s.Enabled || s.Test > 0 && s.Expires > time.Now().Unix() {
			p.fail("已启用或正在测试，请刷新查看。")
			return
		}
		if s.Test > 0 {
			b.expireWidgetTest(p.ctx)
		}
		mid, err := b.tg.SendWidget(p.ctx, s.Owner, widgetTestHTML, "提醒卡片测试 · 请在 10 分钟内点卡片里的按钮启用。若看不到按钮，仍使用普通提醒。")
		if err != nil {
			var rejection *telegram.APIError
			if errors.As(err, &rejection) && rejection.Code == 400 && strings.Contains(rejection.Description, "INPUT_MEDIA_WIDGET_NOT_ALLOWED") {
				p.fail("Telegram 暂未开放提醒卡片，已保留普通提醒和操作按钮。无需更换客户端。")
				return
			}
			p.fail("未确认测试卡片送达，仍使用普通提醒。")
			return
		}
		s.Test, s.Expires = mid, time.Now().Add(testLifetime).Unix()
		if err = b.saveWidget(s); err != nil {
			_ = b.tg.Delete(p.ctx, s.Owner, mid)
			p.fail("测试未保存，仍使用普通提醒。")
			return
		}
	case "off":
		s.Enabled = false
		if s.Test > 0 {
			s.Expires = time.Now().Unix()
		}
		if err = b.saveWidget(s); err != nil {
			p.fail("未能保存设置，请刷新核对。")
			return
		}
		if s.Test > 0 {
			b.expireWidgetTest(p.ctx)
		}
	default:
		p.fail("卡片设置无效。")
		return
	}
	p.ok(true)
}

func widgetSender(u telegram.Update, q *telegram.WidgetQuery) (*telegram.Message, int64) {
	if u.Message != nil || u.CallbackQuery != nil || u.Stopped != nil || q.ID == "" || q.Type.Type != "data" || q.WidgetID != "" || q.InlineMessageID != "" || q.From.IsBot || q.Chat.ID <= 0 || q.Chat.Type != "private" || q.Chat.ID != q.From.ID || q.MessageID <= 0 || len(q.Data) == 0 || len(q.Data) > 64 {
		return nil, 0
	}
	return &telegram.Message{Chat: q.Chat, MessageID: q.MessageID}, q.From.ID
}

func (w *worker) handleWidget(in incoming) {
	q, b := in.widget, w.b
	if !w.personal() || !b.panelEnabled() || w.key.thread != 0 || q.From.ID != w.key.chat || b.cfg.ActivityCommand == "" {
		w.mark(in.id, store.InboxIgnored)
		return
	}
	if !w.mark(in.id, store.InboxSubmitted) {
		return
	}
	defer w.mark(in.id, store.InboxDone)
	ctx, cancel := context.WithTimeout(w.ctx, 10*time.Second)
	defer cancel()
	s, err := b.widgetState()
	if err != nil || s.Owner != q.From.ID {
		_ = b.tg.AnswerWidget(ctx, q.ID, "无法读取卡片设置，请稍后再试。")
		return
	}
	if q.Data == "enable" && !s.Enabled && s.Test == q.MessageID && s.Expires > time.Now().Unix() {
		// A successful send alone is not a compatibility test: require both
		// an owner tap from this exact message and the in-place data update.
		if b.tg.EditWidget(ctx, s.Owner, s.Test, "测试通过，正在启用…") != nil {
			_ = b.tg.AnswerWidget(ctx, q.ID, "测试失败，仍使用普通提醒。")
			return
		}
		text := "测试未完成，仍使用普通提醒。"
		s.Enabled = b.tg.AnswerWidget(ctx, q.ID, "请刷新面板查看结果。") == nil && s.Expires > time.Now().Unix()
		s.Expires = time.Now().Unix()
		if b.saveWidget(s) == nil && s.Enabled {
			text = "提醒卡片已启用。"
		}
		_ = b.tg.EditWidget(ctx, s.Owner, s.Test, text)
		return
	}
	parts := activityAction.FindStringSubmatch(q.Data)
	if !s.Enabled || parts == nil || parts[1] == "list" || len(parts[2]) != 16 {
		_ = b.tg.AnswerWidget(ctx, q.ID, "卡片未启用或已过期，请刷新面板。")
		return
	}
	page, err := b.readActivity(ctx, "widget", parts[1]+":"+parts[2]+":"+strconv.FormatInt(q.MessageID, 10))
	if err != nil || len(page.Text) > 1000 {
		_ = b.tg.AnswerWidget(ctx, q.ID, "结果未确认，请在提醒列表中核对。")
		return
	}
	if !page.Applied {
		_ = b.tg.AnswerWidget(ctx, q.ID, page.Text)
		return
	}
	_ = b.tg.AnswerWidget(ctx, q.ID, "ok:"+page.Text)
	_ = b.tg.EditWidget(ctx, s.Owner, q.MessageID, page.Text)
}
