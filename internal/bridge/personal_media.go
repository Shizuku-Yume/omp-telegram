package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"omp-telegram/internal/media"
	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

type personalItem struct {
	Value string `json:"value"`
	Kind  string `json:"kind"`
	Path  string `json:"path"`
}

func (w *worker) personalMediaSchema(actions []string) map[string]any {
	description := "仅在当前私聊话题操作. 平常直接说话就好, 默认不引用. 想强调某句话或接回前文时, 可以用 reply 发一条引用回复, value 是你要说的话. 不填 ref 引用本轮原消息; 引用旧消息用 find 返回的 ref. find 查近期消息, kind 筛类型, value 可填原文片段. react 用 value 给当前消息或 ref 加一个普通表情. voice 用 value 说 1-4000 字, 长稿自动分段. stickers 列名称, sticker 用 value 发一张. album 用 items 一次发 2-10 个工作区图片或视频, value 为整组说明. video_note 用 path 发 60 秒内正方形 H.264 MP4, 可先用 personal_media 制作. 私人原件不直发, 可用 personal_media export 选择摘录或媒体后再发副本. 已发送不复述, 未确认不重发."
	return map[string]any{
		"name": socialTool, "label": "Telegram 私聊", "loadMode": "essential",
		"description": description + " compose 发一条独立图文, 可加 effect. edit 用 find 的 assistant_text ref 原地替换自己的整条消息. 两者填 value 或 blocks. emojis 查候选, receipts 看本话题实发结果、格式降级、特效和表情是否在回包出现, 不代表已读. 隐藏文字用 spoiler, 不在草稿复述. sequence 用 items 顺序发多条, 失败不重发整组. pin 用 ref 置顶自己的消息, unpin 只撤自己置顶的.",
		"parameters": map[string]any{"type": "object", "properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": append(actions, "album", "video_note")},
			"effect": map[string]any{"type": "string", "enum": []string{"heart", "party", "fire", "thumbs_up", "thumbs_down", "poop"}},
			"blocks": map[string]any{"type": "array", "minItems": 1, "maxItems": 64,
				"description": "按顺序组合. text 写 Markdown 段落; 连续 plain/spoiler/mark/sub/sup/emoji 排在同一段. quote 引用, details 折叠正文另填 title, photo 填工作区 path (最多 10 张), divider 分隔线.",
				"items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"kind"}, "properties": map[string]any{
					"kind":  map[string]any{"type": "string", "enum": []string{"text", "plain", "spoiler", "mark", "sub", "sup", "emoji", "quote", "details", "photo", "divider"}},
					"text":  map[string]any{"type": "string", "description": "正文或图片说明; emoji 自动匹配替代符"},
					"title": map[string]any{"type": "string"}, "path": map[string]any{"type": "string"},
					"id": map[string]any{"type": "string", "description": "emoji 的数字 ID, 用字符串"},
				}},
			},
			"value": map[string]any{"type": "string"},
			"ref":   map[string]any{"type": "string"},
			"kind":  map[string]any{"type": "string", "enum": []string{"text", "image", "file", "sticker"}},
			"path":  map[string]any{"type": "string"},
			"items": map[string]any{"type": "array", "minItems": 2, "maxItems": 10, "items": map[string]any{
				"type": "object", "required": []string{"kind"}, "additionalProperties": false,
				"properties": map[string]any{"path": map[string]any{"type": "string"}, "kind": map[string]any{"type": "string", "enum": []string{"photo", "video", "text", "voice", "sticker"}}, "value": map[string]any{"type": "string", "description": "仅 sequence: 文字、语音稿、贴纸名或照片图注. 照片另填 path. album 仅 photo/video."}},
			}},
		}, "required": []string{"action"}, "additionalProperties": false},
	}
}

func (b *Bridge) personalMediaProblem(r socialRequest) string {
	if r.Action == "video_note" {
		if r.Path == "" || len(r.Items) != 0 || r.Value != "" {
			return b.local("Provide only a square MP4 path.", "请只填写正方形 MP4 路径.")
		}
		return ""
	}
	if len(r.Items) < 2 || len(r.Items) > 10 || r.Path != "" || utf16Length(r.Value) > 1024 {
		return b.local("Provide 2-10 files and at most 1024 caption units.", "请选择 2-10 项, 说明至多 1024 个 UTF-16 单位.")
	}
	for _, item := range r.Items {
		if item.Kind != "photo" && item.Kind != "video" || item.Path == "" || item.Value != "" {
			return b.local("Each album item needs a photo or video path.", "请为每项提供图片或视频路径.")
		}
	}
	return ""
}

func splitSpeech(text string) []string {
	var parts []string
	runes := []rune(text)
	for len(runes) > 500 {
		cut := 500
	search:
		for _, punctuation := range []string{"。！？!?；;\n", "，,、：: "} {
			for i := 499; i >= 199; i-- {
				if strings.ContainsRune(punctuation, runes[i]) {
					cut = i + 1
					break search
				}
			}
		}
		if s := string(runes[:cut]); strings.TrimSpace(s) != "" {
			parts = append(parts, s)
		}
		runes = runes[cut:]
	}
	if s := string(runes); strings.TrimSpace(s) != "" {
		parts = append(parts, s)
	}
	return parts
}

func (b *Bridge) sendLongVoice(ctx context.Context, key target, messageID int64, r socialRequest) error {
	for _, part := range splitSpeech(r.Value) {
		r.Value = part
		if err := b.sendSocial(ctx, key, messageID, r); err != nil {
			return err
		}
	}
	return nil
}

// Inspect the closed-workspace snapshot, not a caller-controlled URL or path.
func compatibleNote(ctx context.Context, path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/ffprobe", "-v", "error", "-protocol_whitelist", "file", "-f", "mov", "-enable_drefs", "0", "-i", "/proc/self/fd/3", "-show_entries", "format=duration:stream=width,height,codec_name,codec_type,pix_fmt", "-of", "json")
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.ExtraFiles = []*os.File{file}
	data, err := cmd.Output()
	var result struct {
		Format  struct{ Duration string }
		Streams []struct {
			Width, Height int
			Codec         string `json:"codec_name"`
			Kind          string `json:"codec_type"`
			Pixels        string `json:"pix_fmt"`
		}
	}
	if err != nil || json.Unmarshal(data, &result) != nil {
		return false
	}
	duration, err := strconv.ParseFloat(result.Format.Duration, 64)
	if err != nil || !(duration > 0 && duration <= 60) {
		return false
	}
	video, audio := false, false
	for _, stream := range result.Streams {
		switch {
		case !video && stream.Kind == "video" && stream.Codec == "h264" && stream.Pixels == "yuv420p" && stream.Width == stream.Height && stream.Width > 0 && stream.Width <= 640:
			video = true
		case !audio && stream.Kind == "audio" && stream.Codec == "aac":
			audio = true
		default:
			return false
		}
	}
	return video
}

func (b *Bridge) sendPersonalMedia(ctx context.Context, key target, workspace string, r socialRequest) error {
	spool := filepath.Join(b.cfg.DataDir, "attachments", "outbox")
	if r.Action == "video_note" {
		r.Items = []personalItem{{Kind: "video", Path: r.Path}}
	}
	files := make([]telegram.AlbumPart, 0, len(r.Items))
	for _, item := range r.Items {
		file, err := media.PersonalSnapshot(ctx, workspace, spool, item.Path, item.Kind, "")
		if err != nil {
			return err
		}
		defer os.Remove(file.Path)
		files = append(files, telegram.AlbumPart{Kind: file.Kind, Name: file.Name, Path: file.Path})
	}
	if r.Action == "video_note" {
		if !compatibleNote(ctx, files[0].Path) {
			return errors.New("incompatible video note")
		}
		message, err := b.tg.SendVideoNote(ctx, key.chat, key.thread, files[0].Path)
		b.receipt(key, store.DeliveryReceipt{ID: message.MessageID, Action: r.Action, Status: deliveryState(err)})
		b.qualityDirect(key, err)
		if err == nil {
			b.recordDirectReference(key, message, "assistant_file")
		}
		return err
	}
	messages, err := b.tg.SendAlbum(ctx, key.chat, key.thread, files, r.Value)
	b.receipt(key, store.DeliveryReceipt{Action: r.Action, Status: deliveryState(err)})
	b.qualityDirect(key, err)
	if err != nil {
		return err
	}
	for i, message := range messages {
		kind := "assistant_image"
		if files[i].Kind == "video" {
			kind = "assistant_file"
		}
		b.recordDirectReference(key, message, kind)
	}
	b.rememberAlbum(key, messages)
	return nil
}
