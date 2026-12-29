package telegram

import (
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestPersonalMediaGroupReceipts(t *testing.T) {
	dir := t.TempDir()
	photo, err := os.Create(filepath.Join(dir, "p.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(photo, image.NewRGBA(image.Rect(0, 0, 20, 20))); err != nil {
		t.Fatal(err)
	}
	if err := photo.Close(); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(dir, "v.mp4")
	if err := os.WriteFile(video, []byte("video data"), 0600); err != nil {
		t.Fatal(err)
	}
	parts := []AlbumPart{{"photo", "p.png", photo.Name()}, {"video", "v.mp4", video}}
	first := Message{Chat: Chat{ID: 7}, MessageThreadID: 12, MessageID: 41}
	second := first
	second.MessageID++
	wrong := second
	wrong.MessageThreadID++
	for _, tc := range []struct {
		name   string
		result []Message
		ok     bool
	}{{"complete", []Message{first, second}, true}, {"short", []Message{first}, false}, {"duplicate", []Message{first, first}, false}, {"other_topic", []Message{first, wrong}, false}} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if filepath.Base(r.URL.Path) != "sendMediaGroup" || r.ParseMultipartForm(1<<20) != nil || r.FormValue("chat_id") != "7" || r.FormValue("message_thread_id") != "12" {
					t.Error("wrong request destination or protocol")
					w.WriteHeader(400)
					return
				}
				var group []map[string]string
				if json.Unmarshal([]byte(r.FormValue("media")), &group) != nil || len(group) != 2 || group[0]["caption"] != "一起看" || group[1]["caption"] != "" || group[0]["type"] != "photo" || group[1]["type"] != "video" || group[0]["media"] != "attach://part0" || group[1]["media"] != "attach://part1" {
					t.Error("incorrect native media group")
				}
				file, _, err := r.FormFile("part1")
				if err != nil {
					t.Error(err)
					return
				}
				defer file.Close()
				if body, err := io.ReadAll(file); err != nil || string(body) != "video data" {
					t.Error("video upload changed")
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": tc.result})
			}))
			defer server.Close()
			client := New("offline", nil)
			client.baseURL = server.URL
			got, err := client.SendAlbum(t.Context(), 7, 12, parts, "一起看")
			if requests.Load() != 1 || tc.ok && (err != nil || len(got) != 2 || got[1].MessageID != 42) || !tc.ok && (!DeliveryUncertain(err) || len(got) != 0) {
				t.Fatalf("unexpected album receipt: %v, %v", got, err)
			}
		})
	}
}
