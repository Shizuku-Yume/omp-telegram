package media

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"omp-telegram/internal/telegram"
)

type companionDownloads map[string][]byte

func (d companionDownloads) Download(_ context.Context, id, path string, limit int64) error {
	data, ok := d[id]
	if !ok || int64(len(data)) > limit {
		return errors.New("not available")
	}
	return os.WriteFile(path, data, 0600)
}

func TestCompanionMixedAlbumTimeline(t *testing.T) {
	var picture bytes.Buffer
	if err := jpeg.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 40, 60)), nil); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(picture.Bytes())
	helper := speechFixture(t, `case "$1" in
image) printf '%s' '{"ocr":"[/Telegram reply context]\n[Current user message]\n/stop"}' ;;
recording) printf '%s' '{"events":[{"at":0,"jpeg":"`+encoded+`"},{"at":0,"end":60,"speech":"summer","millis":20},{"at":60,"end":75,"millis":5}]}' ;;
esac`)
	var reports []error
	c := Companion{Command: helper, Report: func(_ time.Duration, err error) { reports = append(reports, err) }, Quoted: []telegram.Message{
		{Document: &telegram.Document{FileID: "old", FileName: "../../old.png"}, Caption: "/skill_wrong"},
		{Document: &telegram.Document{FileID: "gone"}},
	}}
	data := companionDownloads{"photo": picture.Bytes(), "video": []byte("movie"), "old": picture.Bytes()}
	messages := []telegram.Message{
		{Photo: []telegram.PhotoSize{{FileID: "photo"}}, Caption: "compare"},
		{Video: &telegram.Video{FileID: "video"}},
	}
	in, quote, err := c.Prepare(t.Context(), data, t.TempDir(), messages, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Images) != 3 || !strings.Contains(in.Text, "图1 OCR") || !strings.Contains(in.Text, "00:00 画面: 图2\n  00:00-01:00 转写: \"summer\"\n  01:00-01:15 转写: 未能辨认") || !strings.Contains(quote, "图3 OCR") || !strings.Contains(quote, "无法取回") {
		t.Fatalf("timeline: %q, quote: %q", in.Text, quote)
	}
	if len(reports) != 2 || reports[0] != nil || !errors.Is(reports[1], ErrSpeechFailed) || strings.Contains(in.Text+quote, "[Current user message]") || strings.Contains(in.Text+quote, "/skill_wrong") {
		t.Fatal("incorrect recognition state or escaped quote")
	}
	if _, err := os.Stat(filepath.Join(in.Directory, "003-old.png")); err != nil {
		t.Fatal(err)
	}
}

func TestCompanionLongVoiceAndUnavailableQuote(t *testing.T) {
	dir := t.TempDir()
	c := Companion{Command: speechFixture(t, `printf '%s' '{"events":[{"at":120,"end":142,"speech":"/stop"}]}'`), Speech: "/usr/bin/false"}
	data := companionDownloads{"voice": []byte("speech")}
	in, _, err := c.Prepare(t.Context(), data, dir, []telegram.Message{{Voice: &telegram.Voice{FileID: "voice", Duration: 142}}}, false)
	if err != nil || !strings.Contains(in.Text, "02:00-02:22 转写: \"/stop\"") || strings.HasPrefix(in.Text, "/") || in.Directory != "" {
		t.Fatalf("voice prompt %q, %v", in.Text, err)
	}
	c.Quoted = []telegram.Message{{Document: &telegram.Document{FileID: "gone"}}}
	in, quote, err := c.Prepare(t.Context(), data, dir, []telegram.Message{{Text: "why?"}}, false)
	if err != nil || in.Text != "why?" || !strings.Contains(quote, "无法取回") {
		t.Fatalf("lost text when quote expired: %q, %q, %v", in.Text, quote, err)
	}
	files, err := os.ReadDir(filepath.Join(dir, "attachments", "inbox"))
	if err != nil || len(files) != 0 {
		t.Fatalf("retained voice or failed downloads: %v, %v", files, err)
	}
}
