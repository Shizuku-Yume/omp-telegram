package bridge

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPersonalVoiceSentenceSplit(t *testing.T) {
	first := strings.Repeat("甲", 280) + "。"
	text := first + strings.Repeat("乙", 170) + "，" + strings.Repeat("丙", 800)
	parts := splitSpeech(text)
	if len(parts) < 3 || parts[0] != first || strings.Join(parts, "") != text {
		t.Fatal("speech was repeated, lost or cut at a comma before a sentence break")
	}
	for _, part := range parts {
		if utf8.RuneCountInString(part) > 500 {
			t.Fatal("speech exceeds synthesizer limit")
		}
	}
}

func TestPersonalAlbumRefusesEscapeBeforeSending(t *testing.T) {
	var b Bridge
	b.cfg.DataDir = t.TempDir()
	work := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.mp4")
	for _, path := range []string{outside, filepath.Join(work, "first.mp4")} {
		if err := os.WriteFile(path, []byte("data"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(work, "link.mp4")); err != nil {
		t.Fatal(err)
	}
	r := socialRequest{Action: "album", Items: []personalItem{{Kind: "video", Path: "first.mp4"}, {Kind: "video", Path: "link.mp4"}}}
	if err := b.sendPersonalMedia(context.Background(), target{chat: 7}, work, r); err == nil {
		t.Fatal("album accepted an external file")
	}
	files, err := os.ReadDir(filepath.Join(b.cfg.DataDir, "attachments", "outbox"))
	if err != nil || len(files) != 0 {
		t.Fatalf("failed album leaked a snapshot: %v, %v", files, err)
	}
}

func TestPersonalVideoNoteCodecAndGeometry(t *testing.T) {
	for _, binary := range []string{"/usr/bin/ffmpeg", "/usr/bin/ffprobe"} {
		if _, err := os.Stat(binary); err != nil {
			t.Skip("requires FFmpeg")
		}
	}
	for _, tc := range []struct {
		size, codec string
		want        bool
	}{{"240x240", "libx264", true}, {"240x160", "libx264", false}, {"240x240", "mpeg4", false}} {
		path := filepath.Join(t.TempDir(), "test.mp4")
		cmd := exec.CommandContext(t.Context(), "/usr/bin/ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=blue:s="+tc.size+":d=0.2", "-c:v", tc.codec, "-threads", "1", "-pix_fmt", "yuv420p", path)
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		if compatibleNote(t.Context(), path) != tc.want {
			t.Fatalf("unexpected video note decision for %s %s", tc.size, tc.codec)
		}
	}
}
