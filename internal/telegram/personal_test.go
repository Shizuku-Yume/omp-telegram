package telegram

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestPersonalUploadsUseNativeFieldsAndRejectUnsafeFiles(t *testing.T) {
	for _, thread := range []int64{0, 11} {
		t.Run(fmt.Sprint(thread), func(t *testing.T) {
			testPersonalUploads(t, thread)
		})
	}
}

func testPersonalUploads(t *testing.T, thread int64) {
	wantThread := ""
	if thread != 0 {
		wantThread = fmt.Sprint(thread)
	}
	voice := make([]byte, 28)
	copy(voice, "OggS")
	voice[26] = 1
	voice = append(voice, "OpusHead"...)
	sticker := []byte("RIFF\x04\x00\x00\x00WEBP")
	client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		var field string
		var expected []byte
		switch filepath.Base(r.URL.Path) {
		case "sendVoice":
			field, expected = "voice", voice
		case "sendSticker":
			field, expected = "sticker", sticker
		default:
			t.Errorf("unexpected method %q", r.URL.Path)
			return
		}
		file, header, err := r.FormFile(field)
		if err != nil {
			t.Error(err)
			return
		}
		defer file.Close()
		data, err := io.ReadAll(file)
		if err != nil || string(data) != string(expected) || r.FormValue("chat_id") != "7" || r.FormValue("message_thread_id") != wantThread || header.Filename == "private-name.webp" {
			t.Errorf("unexpected personal upload %q %q %v", header.Filename, data, err)
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":9}}`)
	})
	path := filepath.Join(t.TempDir(), "private-name.webp")
	if err := os.WriteFile(path, sticker, 0600); err != nil {
		t.Fatal(err)
	}
	if m, err := client.SendSticker(t.Context(), 7, thread, path); err != nil || m.MessageID != 9 {
		t.Fatalf("sticker id=%d err=%v", m.MessageID, err)
	}
	if err := os.Symlink(path, path+".link"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.SendSticker(t.Context(), 7, thread, path+".link"); err == nil {
		t.Fatal("accepted a sticker symlink")
	}
	f, err := os.CreateTemp(t.TempDir(), "voice")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(voice); err != nil {
		t.Fatal(err)
	}
	if m, err := client.SendVoice(t.Context(), 7, thread, f); err != nil || m.MessageID != 9 {
		t.Fatalf("voice id=%d err=%v", m.MessageID, err)
	}
	if _, err := f.WriteAt([]byte("not Opus"), 28); err != nil {
		t.Fatal(err)
	}
	if _, err := client.SendVoice(t.Context(), 7, thread, f); err == nil {
		t.Fatal("uploaded non-Opus output")
	}
}
