package telegram

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"time"
)

// Telegram's standard reaction set, excluding custom and paid reactions.
var standardReactions = strings.Fields("👍 👎 ❤ 🔥 🥰 👏 😁 🤔 🤯 😱 🤬 😢 🎉 🤩 🤮 💩 🙏 👌 🕊 🤡 🥱 🥴 😍 🐳 ❤‍🔥 🌚 🌭 💯 🤣 ⚡ 🍌 🏆 💔 🤨 😐 🍓 🍾 💋 🖕 😈 😴 😭 🤓 👻 👨‍💻 👀 🎃 🙈 😇 😨 🤝 ✍ 🤗 🫡 🎅 🎄 ☃ 💅 🤪 🗿 🆒 💘 🙉 🦄 😘 💊 🙊 😎 👾 🤷‍♂ 🤷 🤷‍♀ 😡")

func StandardReaction(emoji string) string {
	emoji = strings.ReplaceAll(emoji, "\ufe0f", "")
	if !slices.Contains(standardReactions, emoji) {
		return ""
	}
	return emoji
}

func (c *Client) SetReaction(ctx context.Context, chatID, messageID int64, emoji string) error {
	emoji = StandardReaction(emoji)
	if messageID <= 0 || emoji == "" {
		return errors.New("telegram: invalid reaction or target")
	}
	return c.call(ctx, "setMessageReaction", map[string]any{
		"chat_id": chatID, "message_id": messageID,
		"reaction": []map[string]string{{"type": "emoji", "emoji": emoji}},
	}, nil, false)
}

const (
	MaxVoiceBytes   = 10 << 20
	maxStickerBytes = 512 << 10
)

// SendVoice reads the private speech helper's Ogg Opus output, not a model-supplied path.
func (c *Client) SendVoice(ctx context.Context, chatID, threadID int64, file *os.File) (Message, error) {
	var header [36]byte
	if _, err := file.ReadAt(header[:], 0); err != nil || string(header[:4]) != "OggS" || header[26] != 1 || string(header[28:]) != "OpusHead" {
		return Message{}, errors.New("telegram: expected Ogg Opus voice")
	}
	if _, err := file.Seek(0, 0); err != nil {
		return Message{}, err
	}
	return c.uploadPersonal(ctx, chatID, threadID, file, "sendVoice", "voice", "voice.ogg", MaxVoiceBytes)
}

func (c *Client) SendSticker(ctx context.Context, chatID, threadID int64, path string) (Message, error) {
	file, err := openUpload(path, "sticker", maxStickerBytes)
	if err != nil {
		return Message{}, err
	}
	defer file.Close()
	var header [12]byte
	if _, err := file.ReadAt(header[:], 0); err != nil || string(header[:4]) != "RIFF" || string(header[8:]) != "WEBP" {
		return Message{}, errors.New("telegram: expected WebP sticker")
	}
	return c.uploadPersonal(ctx, chatID, threadID, file, "sendSticker", "sticker", "sticker.webp", maxStickerBytes)
}

func (c *Client) uploadPersonal(ctx context.Context, chatID, threadID int64, file *os.File, method, field, name string, limit int64) (Message, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var message Message
	_, _, err := c.upload(ctx, file, chatID, threadID, method, field, name, "", 0, limit, &message)
	return message, err
}
