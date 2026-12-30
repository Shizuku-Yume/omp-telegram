package store

import (
	"database/sql"
	"errors"
	"math"
	"testing"
)

func TestArtifactUpgradeKeepsOnlyUnambiguousReferences(t *testing.T) {
	dir := t.TempDir()
	s := openTestStore(t, dir)
	requireStoreOK(t, s.Save(Binding{Bot: 1, Chat: 7, Thread: 8, Generation: 1}))
	_, err := s.DB.Exec(`DROP INDEX idx_outbox_artifacts;
ALTER TABLE outbox DROP COLUMN artifact_bot;
INSERT INTO outbox(chat,thread,text,state,kind,name,message_id) VALUES
 (7,8,'','done','photo','snapshot.jpg',0),
 (7,8,'caption','done','document','100%_report.PDF',135),
 (7,8,'','done','document','session.jsonl',137),
 (7,8,'','uncertain','video','not-confirmed.mp4',0),
 (7,8,'','pending','photo','waiting.jpg',0);`)
	requireStoreOK(t, err)
	requireStoreOK(t, s.Close())
	s = openTestStore(t, dir)
	ctx := t.Context()
	items, err := s.PanelArtifacts(ctx, 1, 7, 8, math.MaxInt64, "", "", "", 10)
	requireStoreOK(t, err)
	if len(items) != 2 || items[0].Name != "100%_report.PDF" || items[1].Name != "snapshot.jpg" {
		t.Fatalf("unexpected legacy references: %+v", items)
	}
	for _, item := range items {
		if _, err := s.ArtifactMessage(ctx, 1, 7, 8, item.ID); item.CanResend || !errors.Is(err, sql.ErrNoRows) {
			t.Fatal("legacy rows cannot authorize a copy")
		}
	}
	matches, err := s.PanelArtifacts(ctx, 1, 7, 8, math.MaxInt64, "", "document", "%_REPORT", 10)
	requireStoreOK(t, err)
	if len(matches) != 1 || matches[0].ID != items[0].ID {
		t.Fatal("literal filename search did not find the document")
	}
	older, err := s.PanelArtifacts(ctx, 1, 7, 8, items[0].ID, "", "", "", 10)
	requireStoreOK(t, err)
	if len(older) != 1 || older[0].ID != items[1].ID {
		t.Fatal("cursor repeated or skipped a reference")
	}
	requireStoreOK(t, s.Save(Binding{Bot: 2, Chat: 7, Thread: 8, Generation: 1}))
	items, err = s.PanelArtifacts(ctx, 1, 7, 8, math.MaxInt64, "", "", "", 10)
	requireStoreOK(t, err)
	if len(items) != 0 {
		t.Fatal("legacy references exposed with ambiguous bot identity")
	}
	pending, err := s.ClaimNextOutput(ctx, math.MaxInt64)
	requireStoreOK(t, err)
	if pending.Name != "waiting.jpg" {
		t.Fatal("pending upload lost during upgrade")
	}
}
