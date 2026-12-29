package bridge

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"omp-telegram/internal/media"
	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

const artifactPageSize = 20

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
	}
	if (p.Value != "" && json.Unmarshal([]byte(p.Value), &filter) != nil) || len(filter.Search) > 640 {
		p.fail("请检查搜索条件。")
		return
	}
	switch filter.Kind {
	case "", "document", "photo", "video":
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
		items, err := b.db.PanelArtifacts(p.ctx, bot, key.chat, key.thread, before, filter.Kind, strings.TrimSpace(filter.Search), artifactPageSize+1)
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
			result.Items[i].Name = media.SafeFilename(result.Items[i].Name)
		}
		p.ok(result)
	}()
}
