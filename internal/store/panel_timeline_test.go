package store

import (
	"context"
	"testing"
)

func TestTimelinePrunesAcrossRotatedSessionsWithoutAffectingOtherTopics(t *testing.T) {
	s := openTestStore(t, t.TempDir())
	ctx := context.Background()
	b := Binding{Bot: 1, Chat: 7, Thread: 10, Session: "/session", SessionID: "abc"}
	other := b
	other.Thread++
	requireStoreOK(t, s.SaveTimeline(ctx, b, []byte(`{"status":"old"}`)))
	requireStoreOK(t, s.SaveTimeline(ctx, other, []byte(`{"status":"other"}`)))
	// Fill the remainder in one transaction, not hundreds of durable writes.
	_, err := s.DB.Exec(`WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<?)
 INSERT INTO panel_timeline(bot,chat,thread,identity,entry) SELECT 1,7,10,zeroblob(32),x'7b7d' FROM n`, timelineTopicLimit-1)
	requireStoreOK(t, err)
	b.Generation++
	requireStoreOK(t, s.SaveTimeline(ctx, b, []byte(`{"status":"new"}`)))
	rows, err := s.Timeline(ctx, b, 0, 5)
	requireStoreOK(t, err)
	if len(rows) != 1 || string(rows[0].Entry) != `{"status":"new"}` {
		t.Fatal("rotating the session bypassed topic retention")
	}
	rows, err = s.Timeline(ctx, other, 0, 5)
	requireStoreOK(t, err)
	if len(rows) != 1 || string(rows[0].Entry) != `{"status":"other"}` {
		t.Fatal("pruning removed another topic")
	}
	_, err = s.DB.Exec(`WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<?)
 INSERT INTO panel_timeline(bot,chat,thread,identity,entry) SELECT 1,7,100+x,zeroblob(32),x'7b7d' FROM n`, timelineGlobalLimit)
	requireStoreOK(t, err)
	requireStoreOK(t, s.SaveTimeline(ctx, b, []byte(`{}`)))
	var count int
	requireStoreOK(t, s.DB.QueryRow(`SELECT count(*) FROM panel_timeline`).Scan(&count))
	if count != timelineGlobalLimit {
		t.Fatalf("unbounded cross-topic history: %d entries", count)
	}
}
