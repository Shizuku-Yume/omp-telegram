package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
)

// This optional, disposable panel history uses the existing private database.
// It contains only display projections, never the session file name or RPC data.
const timelineSchema = `CREATE TABLE IF NOT EXISTS panel_timeline (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 bot INTEGER NOT NULL, chat INTEGER NOT NULL, thread INTEGER NOT NULL,
 identity BLOB NOT NULL, entry BLOB NOT NULL
);
CREATE INDEX IF NOT EXISTS panel_timeline_topic ON panel_timeline(bot,chat,thread,id)`

const timelineTopicLimit = 100
const timelineGlobalLimit = 1000

type TimelineRow struct {
	ID    int64
	Entry json.RawMessage
}

func timelineIdentity(b Binding) [32]byte {
	return sha256.Sum256([]byte(b.Session + "\x00" + b.SessionID))
}

func (s *Store) SaveTimeline(ctx context.Context, b Binding, entry json.RawMessage) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	identity := timelineIdentity(b)
	if _, err := tx.ExecContext(ctx, `INSERT INTO panel_timeline(bot,chat,thread,identity,entry) VALUES(?,?,?,?,?)`, b.Bot, b.Chat, b.Thread, identity[:], entry); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM panel_timeline WHERE id IN (
 SELECT id FROM panel_timeline WHERE bot=? AND chat=? AND thread=? ORDER BY id DESC LIMIT -1 OFFSET ?
)`, b.Bot, b.Chat, b.Thread, timelineTopicLimit); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM panel_timeline WHERE id <= (
 SELECT id FROM panel_timeline ORDER BY id DESC LIMIT 1 OFFSET ?
)`, timelineGlobalLimit); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Timeline(ctx context.Context, b Binding, before int64, limit int) ([]TimelineRow, error) {
	identity := timelineIdentity(b)
	rows, err := s.DB.QueryContext(ctx, `SELECT id,entry FROM panel_timeline
 WHERE bot=? AND chat=? AND thread=? AND identity=? AND (?=0 OR id<?) ORDER BY id DESC LIMIT ?`,
		b.Bot, b.Chat, b.Thread, identity[:], before, before, min(timelineTopicLimit, max(1, limit)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var history []TimelineRow
	for rows.Next() {
		var row TimelineRow
		if err := rows.Scan(&row.ID, &row.Entry); err != nil {
			return nil, err
		}
		history = append(history, row)
	}
	return history, rows.Err()
}
