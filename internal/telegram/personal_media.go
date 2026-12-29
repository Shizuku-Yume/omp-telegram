package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"strconv"
	"time"
)

type AlbumPart struct {
	Kind, Name, Path string
}

func (c *Client) SendVideoNote(ctx context.Context, chat, thread int64, path string) (Message, error) {
	var m Message
	file, err := openUpload(path, "video", 50_000_000)
	if err != nil {
		return m, err
	}
	defer file.Close()
	_, _, err = c.upload(ctx, file, chat, thread, "sendVideoNote", "video_note", "note.mp4", "", 0, 50_000_000, &m)
	if err == nil && (m.Chat.ID != chat || m.MessageThreadID != thread || m.MessageID <= 0) {
		err = deliveryFailure(errors.New("telegram: unverified video note receipt"), true)
	}
	return m, err
}

// A group is a single delivery. A short, duplicate or misdirected response is
// ambiguous, never a reason to resend individual members.
func (c *Client) SendAlbum(ctx context.Context, chat, thread int64, parts []AlbumPart, caption string) ([]Message, error) {
	if len(parts) < 2 || len(parts) > 10 {
		return nil, errors.New("telegram: invalid album size")
	}
	files := make([]*os.File, len(parts))
	media := make([]map[string]string, len(parts))
	for i, part := range parts {
		limit := int64(50_000_000)
		if part.Kind == "photo" {
			limit = 10_000_000
		} else if part.Kind != "video" {
			return nil, errors.New("telegram: invalid album type")
		}
		file, err := openUpload(part.Path, part.Kind, limit)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		files[i] = file
		media[i] = map[string]string{"type": part.Kind, "media": "attach://part" + strconv.Itoa(i)}
	}
	if caption != "" {
		media[0]["caption"] = caption
	}
	encoded, err := json.Marshal(media)
	if err != nil {
		return nil, err
	}
	reader, writer := io.Pipe()
	defer reader.Close()
	form := multipart.NewWriter(writer)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/bot"+c.token+"/sendMediaGroup", reader)
	if err != nil {
		return nil, errors.New("telegram: invalid album endpoint")
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	done := make(chan error, 1)
	go func() {
		err := form.WriteField("chat_id", strconv.FormatInt(chat, 10))
		if err == nil && thread != 0 {
			err = form.WriteField("message_thread_id", strconv.FormatInt(thread, 10))
		}
		if err == nil {
			err = form.WriteField("media", string(encoded))
		}
		for i, file := range files {
			if err != nil {
				break
			}
			var dst io.Writer
			dst, err = form.CreateFormFile("part"+strconv.Itoa(i), parts[i].Name)
			if err == nil {
				_, err = io.Copy(dst, file)
			}
		}
		if err == nil {
			err = form.Close()
		}
		_ = writer.CloseWithError(err)
		done <- err
	}()
	client := *c.http
	client.Timeout = 5 * time.Minute
	resp, requestErr := client.Do(req)
	_ = reader.Close()
	writeErr := <-done
	if requestErr != nil {
		return nil, deliveryFailure(errors.New("telegram: album transport failed"), true)
	}
	var messages []Message
	if _, _, err := c.decodeResponse(ctx, resp, &messages, false); err != nil {
		return nil, err
	}
	if writeErr != nil || len(messages) != len(parts) {
		return nil, deliveryFailure(errors.New("telegram: incomplete album"), true)
	}
	seen := make(map[int64]bool, len(messages))
	for _, m := range messages {
		if m.Chat.ID != chat || m.MessageThreadID != thread || m.MessageID <= 0 || seen[m.MessageID] {
			return nil, deliveryFailure(errors.New("telegram: unverified album receipt"), true)
		}
		seen[m.MessageID] = true
	}
	return messages, nil
}
