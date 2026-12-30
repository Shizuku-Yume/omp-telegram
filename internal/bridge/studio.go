package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"omp-telegram/internal/telegram"
	"regexp"
	"strconv"
	"strings"
)

var studioReference = regexp.MustCompile(`^[a-f0-9]{16}:[1-9][0-9]{0,8}$`)

// A work ID is a locator, never a capability. Verify the selected version on
// send and let the authenticated panel check every subsequent read again.
func (b *Bridge) sendStudio(ctx context.Context, key target, value string) error {
	unavailable := errors.New("studio version not on display")
	if !b.personalChat(key.chat, key.thread) || key.thread != 0 || !b.panelEnabled() || !studioReference.MatchString(value) {
		return unavailable
	}
	slug, version, _ := strings.Cut(value, ":")
	p := &panelCall{Action: "studio_detail", Value: `{"slug":"` + slug + `","version":` + version + `}`, ctx: ctx, reply: make(chan panelReply, 1)}
	b.panelCompanion(p)
	data, ok := (<-p.reply).Data.(json.RawMessage)
	var detail struct {
		Slug    string
		Version int
		Title   string
	}
	if !ok || json.Unmarshal(data, &detail) != nil || detail.Slug != slug || strconv.Itoa(detail.Version) != version || detail.Title == "" {
		return unavailable
	}
	base, err := url.Parse(b.cfg.PanelURL)
	if err != nil {
		return unavailable
	}
	base.RawQuery = url.Values{"page": {"studio"}, "slug": {slug}, "version": {version}}.Encode()
	button := telegram.Button{Text: "打开作品", WebApp: &telegram.WebAppInfo{URL: base.String()}}
	m, err := b.tg.Send(ctx, key.chat, 0, "《"+detail.Title+"》", telegram.SendOptions{Keyboard: &telegram.Keyboard{InlineKeyboard: [][]telegram.Button{{button}}}})
	b.qualityDirect(key, err)
	if err == nil {
		b.recordDirectReference(key, m, "assistant_text")
	}
	return err
}
