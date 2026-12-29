package telegram

import (
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type videoTransport struct{ t *testing.T }

func (v videoTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	if !strings.HasSuffix(r.URL.Path, "/sendVideo") {
		v.t.Errorf("wrong video endpoint: %s", r.URL.Path)
	}
	file, header, err := r.FormFile("video")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil || string(data) != "clip" || header.Filename != "clip.mp4" || r.FormValue("caption") != "caption" || r.FormValue("message_thread_id") != "20" {
		v.t.Error("video payload or routing changed")
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":42}}`))}, nil
}

func TestSendVideoUsesVideoFieldAndThread(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshot")
	if err := os.WriteFile(path, []byte("clip"), 0400); err != nil {
		t.Fatal(err)
	}
	client := New("fixture", slog.Default())
	client.http.Transport = videoTransport{t}
	m, err := client.SendFile(t.Context(), 1, 20, "video", path, "clip.mp4", "caption", SendOptions{})
	if err != nil || m.MessageID != 42 {
		t.Fatalf("video upload = %d, %v", m.MessageID, err)
	}
}
