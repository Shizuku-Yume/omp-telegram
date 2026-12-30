package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"omp-telegram/internal/media"
	"omp-telegram/internal/telegram"
)

type personalItem struct {
	Kind string `json:"kind"`
	Path string `json:"path"`
}

func (w *worker) personalMediaSchema(actions []string) map[string]any {
	description := "仅在当前私聊话题操作. find 查近期原消息, kind 筛类型, value 可填原文片段; reply 用 find 的 ref 引用原消息, value 为正文. react 用 value 给当前消息或 ref 加一个普通表情. voice 用 value 说 1-4000 字, 长稿自动分段. stickers 列名称, sticker 用 value 发一张. album 用 items 一次发 2-10 个工作区图片或视频, value 为整组说明. video_note 用 path 发 60 秒内正方形 H.264 MP4, 可先用 personal_media 制作. 不发日记或私密附件. 已发送不复述, 未确认不重发."
	if slices.Contains(actions, "studio") {
		description += " studio 用 value=slug:版本号 发送指定版本作品的入口."
	}
	return map[string]any{
		"name": socialTool, "label": "Telegram 私聊", "loadMode": "essential",
		"description": description,
		"parameters": map[string]any{"type": "object", "properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": append(actions, "album", "video_note")},
			"value":  map[string]any{"type": "string"},
			"ref":    map[string]any{"type": "string"},
			"kind":   map[string]any{"type": "string", "enum": []string{"text", "image", "file", "sticker"}},
			"path":   map[string]any{"type": "string"},
			"items": map[string]any{"type": "array", "minItems": 2, "maxItems": 10, "items": map[string]any{
				"type": "object", "required": []string{"kind", "path"}, "additionalProperties": false,
				"properties": map[string]any{"path": map[string]any{"type": "string"}, "kind": map[string]any{"type": "string", "enum": []string{"photo", "video"}}},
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
		if item.Kind != "photo" && item.Kind != "video" || item.Path == "" {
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
		b.qualityDirect(key, err)
		if err == nil {
			b.recordDirectReference(key, message, "assistant_file")
		}
		return err
	}
	messages, err := b.tg.SendAlbum(ctx, key.chat, key.thread, files, r.Value)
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
	return nil
}
