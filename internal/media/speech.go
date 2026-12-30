package media

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"omp-telegram/internal/telegram"
)

const (
	maxVoiceBytes      = 8_000_000
	maxTranscriptBytes = 16 << 10
)

var (
	ErrVoiceUnavailable = errors.New("voice transcription is not configured")
	ErrInvalidVoice     = errors.New("send a standalone voice note of at most 120 seconds and 8 MB")
	ErrSpeechFailed     = errors.New("speech processing failed; try again or send text")
)

// ValidateVoice runs before admission and again before accessing Telegram.
func ValidateVoice(m telegram.Message, command string) error {
	if !filepath.IsAbs(command) {
		return ErrVoiceUnavailable
	}
	if !validVoice(m, 120, maxVoiceBytes) {
		return ErrInvalidVoice
	}
	return nil
}

func validVoice(m telegram.Message, duration int, size int64) bool {
	v := m.Voice
	return v != nil && v.FileID != "" && v.Duration >= 0 && v.Duration <= duration && v.FileSize >= 0 && v.FileSize <= size &&
		m.MediaGroupID == "" && m.Text == "" && m.WebAppData == nil && m.Document == nil && m.Video == nil && m.VideoNote == nil && m.Audio == nil && len(m.Photo) == 0
}

// CompanionVoice permits longer notes only with the segmented local decoder.
func CompanionVoice(m telegram.Message, command string) bool {
	return filepath.IsAbs(command) && validVoice(m, 3600, MaxDownloadBytes)
}

// PrepareVoice uses the private incoming spool but retains only a text prompt.
func PrepareVoice(ctx context.Context, client downloader, dataDir string, m telegram.Message, command string) (Input, error) {
	if err := ValidateVoice(m, command); err != nil {
		return Input{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	return prepareMessages(ctx, client, dataDir, []telegram.Message{m}, false, command, nil)
}

func transcribeVoice(ctx context.Context, client downloader, directory string, m telegram.Message, command string) (Input, error) {
	path := filepath.Join(directory, "voice.ogg")
	if err := client.Download(ctx, m.Voice.FileID, path, maxVoiceBytes); err != nil {
		if ctx.Err() != nil {
			return Input{}, ctx.Err()
		}
		if errors.Is(err, telegram.ErrDownloadTooLarge) {
			return Input{}, ErrInvalidVoice
		}
		return Input{}, ErrSpeechFailed
	}
	var text strings.Builder
	if err := RunSpeech(ctx, command, []string{"transcribe", path}, nil, &text, maxTranscriptBytes); err != nil {
		return Input{}, err
	}
	transcript := strings.TrimSpace(text.String())
	if transcript == "" || !utf8.ValidString(transcript) || strings.ContainsRune(transcript, 0) {
		return Input{}, ErrSpeechFailed
	}
	// A fixed non-command prefix keeps even a leading slash out of RPC command dispatch.
	prompt := "Telegram voice transcript:\n" + transcript
	if m.Caption != "" {
		prompt += "\n\nCaption:\n" + m.Caption
	}
	return Input{Text: prompt}, nil
}

type speechOutput struct {
	writer    io.Writer
	remaining int64
	cancel    context.CancelFunc
}

func (out *speechOutput) Write(p []byte) (int, error) {
	if int64(len(p)) > out.remaining {
		out.cancel()
		return 0, ErrSpeechFailed
	}
	n, err := out.writer.Write(p)
	out.remaining -= int64(n)
	return n, err
}

// RunSpeech never forwards daemon credentials, command errors or stderr. Kill
// the process group on cancellation so a spawned codec cannot hold pipes open.
func RunSpeech(ctx context.Context, command string, args []string, stdin io.Reader, stdout io.Writer, maxBytes int64) error {
	if !filepath.IsAbs(command) {
		return ErrVoiceUnavailable
	}
	runCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	output := speechOutput{writer: stdout, remaining: maxBytes, cancel: cancel}
	cmd := exec.CommandContext(runCtx, command, args...)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + os.Getenv("HOME")}
	cmd.Stdin, cmd.Stdout = stdin, &output
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || runCtx.Err() != nil || output.remaining == maxBytes {
		return ErrSpeechFailed
	}
	return nil
}
