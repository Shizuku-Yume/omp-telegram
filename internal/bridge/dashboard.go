package bridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// Augment an actor snapshot on the HTTP goroutine. A slow or unavailable
// calendar adapter must not block message handling or fail the whole home.
func (b *Bridge) dashboardExtras(parent context.Context, home map[string]any) {
	if data, err := os.ReadFile(filepath.Join(b.cfg.DataDir, "panel-assets.json")); err == nil {
		var assets map[string]string
		if json.Unmarshal(data, &assets) == nil {
			home["assets"] = assets
		}
	}
	if b.cfg.ActivityCommand == "" {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 900*time.Millisecond)
	defer cancel()
	p := &panelCall{ctx: ctx, Action: "calendar_summary", reply: make(chan panelReply, 1)}
	b.panelCompanion(p)
	if reply := <-p.reply; reply.Error == "" {
		home["calendar"] = reply.Data
	}
}
