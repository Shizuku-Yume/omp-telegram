package media

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"omp-telegram/internal/telegram"
)

type voiceDownload struct {
	path string
}

func (d *voiceDownload) Download(_ context.Context, id, path string, limit int64) error {
	if id != "voice" || limit != maxVoiceBytes {
		return errors.New("unexpected download")
	}
	d.path = path
	return os.WriteFile(path, []byte("fixture"), 0600)
}

func speechFixture(t *testing.T, body string) string {
	t.Helper()
	command := filepath.Join(t.TempDir(), "speech tool")
	if err := os.WriteFile(command, []byte("#!/bin/sh\nset -eu\n"+body+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return command
}

func TestVoiceTranscriptNeverStartsWithCommand(t *testing.T) {
	t.Setenv("BRIDGE_TEST_SECRET", "private")
	command := speechFixture(t, `test "${BRIDGE_TEST_SECRET-unset}" = unset
 test "$#" = 2 && test "$1" = transcribe || exit 1
 test "$(cat "$2")" = fixture
 printf '  /stop now\n'`)
	m := telegram.Message{Voice: &telegram.Voice{FileID: "voice", Duration: 120}, Caption: "/skill:example"}
	d := &voiceDownload{}
	input, err := PrepareVoice(t.Context(), d, t.TempDir(), m, command)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(strings.TrimSpace(input.Text), "/") || !strings.Contains(input.Text, "/stop now") || !strings.Contains(input.Text, m.Caption) {
		t.Fatalf("voice prompt = %q", input.Text)
	}
	if _, err := os.Stat(filepath.Dir(d.path)); !os.IsNotExist(err) || input.Directory != "" || strings.Contains(input.Text, d.path) {
		t.Fatal("raw audio retained or exposed")
	}
}

func TestVoiceRejectsInvalidInputsBeforeDownload(t *testing.T) {
	m := telegram.Message{Voice: &telegram.Voice{FileID: "voice", Duration: 1}}
	for _, tc := range []telegram.Message{
		{Voice: &telegram.Voice{FileID: "voice", Duration: 121}},
		{Voice: &telegram.Voice{FileID: "voice", FileSize: maxVoiceBytes + 1}},
		{Voice: m.Voice, Text: "/stop"},
		{Voice: m.Voice, Document: &telegram.Document{FileID: "other"}},
		{Voice: m.Voice, MediaGroupID: "group"},
	} {
		if _, err := PrepareVoice(t.Context(), nil, t.TempDir(), tc, "/bin/false"); err != ErrInvalidVoice {
			t.Fatalf("invalid input not rejected: %v", err)
		}
	}
	if _, err := PrepareVoice(t.Context(), nil, t.TempDir(), m, "relative"); err != ErrVoiceUnavailable {
		t.Fatalf("invalid command = %v", err)
	}
	if _, err := PrepareAlbum(t.Context(), nil, t.TempDir(), []telegram.Message{{Video: &telegram.Video{FileID: "video"}}, m}); err != ErrUnsupportedAlbumMember {
		t.Fatalf("invalid voice album = %v", err)
	}
}

func TestSpeechFailureIsBoundedAndPrivate(t *testing.T) {
	m := telegram.Message{Voice: &telegram.Voice{FileID: "voice", Duration: 2}}
	for _, body := range []string{`printf 'private' >&2; exit 2`, `printf '  '`, `printf '\377'`, `printf '%016385d' 0`} {
		d := &voiceDownload{}
		input, err := PrepareVoice(t.Context(), d, t.TempDir(), m, speechFixture(t, body))
		if err != ErrSpeechFailed || input.Text != "" {
			t.Fatalf("failed transcription leaked output: %v (%d bytes)", err, len(input.Text))
		}
		if _, err := os.Stat(filepath.Dir(d.path)); !os.IsNotExist(err) {
			t.Fatal("failed transcription retained audio")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := RunSpeech(ctx, "/bin/false", nil, nil, io.Discard, 1); err != context.Canceled {
		t.Fatalf("lost cancellation: %v", err)
	}
}
