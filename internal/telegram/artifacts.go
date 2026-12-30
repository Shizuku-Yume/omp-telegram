package telegram

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/publicsuffix"
)

var artifactHostLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
var artifactLinkPath = regexp.MustCompile(`^[/a-zA-Z0-9._~+-]*$`)

// Validate syntax only. Never resolve, fetch or follow a product URL. Restrict
// delivery to plain HTTPS links without credentials, query strings or fragments.
func ValidArtifactLink(raw string) bool {
	if len(raw) > 2048 || !strings.HasPrefix(raw, "https://") || strings.ContainsAny(raw, "?#%") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Host != u.Hostname() || !artifactLinkPath.MatchString(u.Path) {
		return false
	}
	host := strings.ToLower(u.Host)
	if len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if !artifactHostLabel.MatchString(label) || strings.HasPrefix(label, "xn--") {
			return false
		}
	}
	tld := host[strings.LastIndexByte(host, '.')+1:]
	if _, icann := publicsuffix.PublicSuffix(tld); !icann || tld == "arpa" {
		return false
	}
	for _, local := range []string{"localhost", "localtest.me", "lvh.me", "nip.io", "sslip.io", "localhost.run", "local.gd"} {
		if host == local || strings.HasSuffix(host, "."+local) {
			return false
		}
	}
	_, err = publicsuffix.EffectiveTLDPlusOne(host)
	return err == nil
}

func (c *Client) SendArtifactLink(ctx context.Context, chat, thread int64, raw string) (Message, error) {
	if !ValidArtifactLink(raw) {
		return Message{}, deliveryFailure(errors.New("telegram: invalid product link"), false)
	}
	fields := map[string]any{"chat_id": chat, "text": raw, "link_preview_options": map[string]bool{"is_disabled": true}}
	if thread != 0 {
		fields["message_thread_id"] = thread
	}
	var message Message
	err := c.call(ctx, "sendMessage", fields, &message, false)
	if err == nil && (message.MessageID <= 0 || message.Chat.ID != chat || message.MessageThreadID != thread) {
		err = deliveryFailure(errors.New("telegram: unconfirmed product link"), true)
	}
	return message, err
}

// CopyAttachment has no independent destination. The caller resolves messageID
// from a confirmed tool delivery in this same owner chat and topic.
func (c *Client) CopyAttachment(ctx context.Context, chat, thread, messageID int64) error {
	if chat <= 0 || thread < 0 || messageID <= 0 {
		return errors.New("telegram: invalid attachment reference")
	}
	fields := map[string]int64{"chat_id": chat, "from_chat_id": chat, "message_id": messageID}
	if thread != 0 {
		fields["message_thread_id"] = thread
	}
	var result struct {
		MessageID int64 `json:"message_id"`
	}
	if err := c.call(ctx, "copyMessage", fields, &result, false); err != nil {
		return err
	}
	if result.MessageID <= 0 {
		return deliveryFailure(errors.New("telegram: unconfirmed attachment copy"), true)
	}
	return nil
}
