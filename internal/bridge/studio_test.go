package bridge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStudioOnlySendsAnOwnerSelectedEdition(t *testing.T) {
	w, f, _ := setupWorkspaceWorker(t)
	b := w.b
	b.cfg.PersonalChat = true
	b.cfg.AllowedUsers = []int64{7}
	b.cfg.AllowedChats = []int64{7}
	b.cfg.PanelURL = "https://example.org/shortcuts/"
	b.cfg.ActivityCommand = filepath.Join(t.TempDir(), "panel")
	requireStoreOK(t, os.WriteFile(b.cfg.ActivityCommand, []byte(`#!/bin/sh
read -r input
case "$input" in
 *'"version":2}'*) echo '{"data":{"version":2,"slug":"aaaaaaaaaaaaaaaa","title":"小星星"}}';;
 *) echo '{"code":"work_unavailable","error":"withdrawn"}';;
esac
`), 0700))
	const id = "aaaaaaaaaaaaaaaa:2"
	for _, key := range []target{{8, 0}, {7, 9}} {
		if b.sendStudio(w.ctx, key, id) == nil {
			t.Fatal("wrong recipient")
		}
	}
	for _, id := range []string{"aaaaaaaaaaaaaaaa:1", "aaaaaaaaaaaaaaaa:0", "https://example.org:2", "aaaaaaaaaaaaaaaa:2&thread=2"} {
		if b.sendStudio(w.ctx, target{7, 0}, id) == nil {
			t.Fatal("invalid or withdrawn")
		}
	}
	if err := b.sendStudio(w.ctx, target{7, 0}, id); err != nil {
		t.Fatal(err)
	}
	if len(f.messages) != 1 {
		t.Fatal("unapproved content left the bridge")
	}
	raw, err := json.Marshal(f.messages[0]["reply_markup"])
	requireStoreOK(t, err)
	if !strings.Contains(string(raw), `https://example.org/shortcuts/?page=studio\u0026slug=aaaaaaaaaaaaaaaa\u0026version=2`) {
		t.Fatal("not the approved version")
	}
}
