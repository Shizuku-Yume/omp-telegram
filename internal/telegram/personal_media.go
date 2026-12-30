package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"strconv"
	"strings"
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
	media := make([]map[string]string, len(parts))
	for i, part := range parts {
		if part.Kind != "photo" && part.Kind != "video" {
			return nil, errors.New("telegram: invalid album type")
		}
		media[i] = map[string]string{"type": part.Kind, "media": "attach://part" + strconv.Itoa(i)}
	}
	if caption != "" {
		media[0]["caption"] = caption
	}
	encoded, err := json.Marshal(media)
	if err != nil {
		return nil, err
	}
	fields := map[string]any{"chat_id": chat, "media": string(encoded)}
	if thread != 0 {
		fields["message_thread_id"] = thread
	}
	var messages []Message
	if err := c.uploadParts(ctx, "sendMediaGroup", fields, "part", parts, &messages); err != nil {
		return nil, err
	}
	if len(messages) != len(parts) {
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

// uploadParts sends a single multipart request. Nested fields are already JSON strings.
func (c *Client) uploadParts(ctx context.Context, method string, fields map[string]any, prefix string, parts []AlbumPart, result any) error {
	files := make([]*os.File, len(parts))
	for i, part := range parts {
		if strings.ContainsAny(part.Name, "\r\n\x00") {
			return deliveryFailure(errors.New("telegram: invalid attachment name"), false)
		}
		limit := int64(50_000_000)
		if part.Kind == "photo" {
			limit = 10_000_000
		}
		file, err := openUpload(part.Path, part.Kind, limit)
		if err != nil {
			return deliveryFailure(err, false)
		}
		defer file.Close()
		files[i] = file
	}
	reader, writer := io.Pipe()
	defer reader.Close()
	form := multipart.NewWriter(writer)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/bot"+c.token+"/"+method, reader)
	if err != nil {
		return deliveryFailure(errors.New("telegram: invalid API endpoint"), false)
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	done := make(chan error, 1)
	go func() {
		var err error
		for key, value := range fields {
			if err = form.WriteField(key, fmt.Sprint(value)); err != nil {
				break
			}
		}
		for i, file := range files {
			if err != nil {
				break
			}
			var dst io.Writer
			dst, err = form.CreateFormFile(prefix+strconv.Itoa(i), parts[i].Name)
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
		if ctx.Err() != nil {
			return deliveryFailure(ctx.Err(), true)
		}
		return withReason(reasonTransportFailed, errors.New("telegram: multipart transport failed"))
	}
	if _, _, err := c.decodeResponse(ctx, resp, result, false); err != nil {
		return err
	}
	if writeErr != nil {
		return withReason(reasonTransportFailed, errors.New("telegram: incomplete upload"))
	}
	return nil
}
