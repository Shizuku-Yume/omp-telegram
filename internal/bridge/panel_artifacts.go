package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"omp-telegram/internal/media"
	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

const artifactPageSize = 20

// Keep the Telegram update ID out of the panel. This is a grouping key, never
// an authorization token: reads and copies must still match bot/chat/topic.
func (w *worker) artifactTask() string {
	if !w.taskActive() {
		return ""
	}
	var input [16]byte
	binary.BigEndian.PutUint64(input[:8], uint64(w.active))
	binary.BigEndian.PutUint64(input[8:], uint64(w.progress.StartedAt.UnixNano()))
	key := sha256.Sum256(input[:])
	return hex.EncodeToString(key[:16])
}

func (b *Bridge) fillTimelineArtifacts(ctx context.Context, binding store.Binding, page *timelinePage) {
	var tasks []string
	for _, entry := range page.History {
		if entry.ArtifactTask != "" {
			tasks = append(tasks, entry.ArtifactTask)
		}
	}
	if len(tasks) == 0 {
		return
	}
	receipts, err := b.db.ArtifactReceipts(ctx, binding, tasks)
	if err != nil {
		page.Incomplete = true
		return
	}
	for i := range page.History {
		entry := &page.History[i]
		receipt := receipts[entry.ArtifactTask]
		entry.ArtifactCount = receipt.Count
		if entry.Status == string(store.InboxDelivering) {
			entry.Status = string(receipt.State)
			if entry.Status == "" {
				entry.Status = "receipt_expired"
			}
		}
	}
}

func artifactDisplayName(item store.PanelArtifact) string {
	if item.Kind == "link" {
		if !artifactLinkName.MatchString(item.Name) {
			return "HTTPS"
		}
		return item.Name
	}
	// Only a basename is expected. Don't turn a disguised URL or signed
	// download into a preview, even for an old outbox row.
	if strings.ContainsAny(item.Name, `/\:?#&=%@`) {
		return "附件"
	}
	return media.SafeFilename(item.Name)
}

type artifactPage struct {
	Items []store.PanelArtifact `json:"items"`
	Next  string                `json:"next,omitempty"`
}

func (w *worker) panelArtifacts(p *panelCall) {
	b, key := w.b, w.key
	bot := b.bot.ID
	if bot <= 0 || !w.personal() || key.thread != p.Thread {
		p.fail("无法访问这个会话的成果。")
		return
	}
	if p.Action == "artifactResend" {
		id, err := strconv.ParseInt(p.Value, 10, 64)
		if err != nil || id <= 0 {
			p.fail("请选择要重发的成果。")
			return
		}
		message, err := b.db.ArtifactMessage(p.ctx, bot, key.chat, key.thread, id)
		if err != nil {
			p.fail("这份成果已无法重发，请刷新列表。")
			return
		}
		ctx, cancel := context.WithCancel(p.ctx)
		stop := context.AfterFunc(w.ctx, cancel)
		w.background.Add(1)
		go func() {
			defer w.background.Done()
			defer cancel()
			defer stop()
			if err := b.tg.CopyAttachment(ctx, key.chat, key.thread, message); err != nil {
				if telegram.DeliveryUncertain(err) || ctx.Err() != nil {
					p.fail("未能确认重发结果，请先查看会话。")
				} else {
					p.fail("重发失败，原消息可能已被删除。")
				}
				return
			}
			p.ok(true)
		}()
		return
	}
	var filter struct {
		Kind   string `json:"kind"`
		Search string `json:"search"`
		Before string `json:"before"`
		Task   string `json:"task"`
	}
	if (p.Value != "" && json.Unmarshal([]byte(p.Value), &filter) != nil) || len(filter.Search) > 640 {
		p.fail("请检查搜索条件。")
		return
	}
	if filter.Task != "" && (len(filter.Task) != 32 || strings.Trim(filter.Task, "0123456789abcdef") != "") {
		p.fail("请重新选择任务。")
		return
	}
	switch filter.Kind {
	case "", "document", "photo", "video", "link":
	default:
		p.fail("请选择成果类型。")
		return
	}
	before := int64(math.MaxInt64)
	if filter.Before != "" {
		var err error
		before, err = strconv.ParseInt(filter.Before, 10, 64)
		if err != nil || before <= 0 {
			p.fail("请刷新成果列表。")
			return
		}
	}
	w.background.Add(1)
	go func() {
		defer w.background.Done()
		items, err := b.db.PanelArtifacts(p.ctx, bot, key.chat, key.thread, before, filter.Task, filter.Kind, strings.TrimSpace(filter.Search), artifactPageSize+1)
		if err != nil {
			p.fail("暂时无法读取成果。")
			return
		}
		result := artifactPage{Items: items}
		if len(items) > artifactPageSize {
			result.Items = items[:artifactPageSize]
			result.Next = strconv.FormatInt(items[artifactPageSize-1].ID, 10)
		}
		for i := range result.Items {
			result.Items[i].Name = artifactDisplayName(result.Items[i])
		}
		p.ok(result)
	}()
}
