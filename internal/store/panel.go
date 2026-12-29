package store

import (
	"context"
	"fmt"
	"time"
)

// PanelHistory returns candidate identities only. A history row predates the
// saved session ID, so the caller must verify the native file before use.
func (s *Store) PanelHistory(ctx context.Context, bot, chat, thread int64) ([]Binding, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT workspace,session FROM history
WHERE bot=? AND chat=? AND thread=? GROUP BY workspace,session ORDER BY MAX(rowid) DESC`, bot, chat, thread)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var history []Binding
	for rows.Next() {
		var b Binding
		if err := rows.Scan(&b.Workspace, &b.Session); err != nil {
			return nil, err
		}
		b.SessionID = sessionIDFromPath(b.Session)
		if b.SessionID != "" {
			history = append(history, b)
		}
	}
	return history, rows.Err()
}

// ReservePanelPrompt uses a separate, decreasing sequence that survives inbox
// cleanup. Only the recovery address is durable, never a replayable prompt.
func (s *Store) ReservePanelPrompt(ctx context.Context, b Binding) (int64, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var id int64
	if err = tx.QueryRowContext(ctx, `INSERT INTO meta(key,value) VALUES('panel_inbox',-1)
ON CONFLICT(key) DO UPDATE SET value=value-1 RETURNING value`).Scan(&id); err != nil {
		return 0, err
	}
	now := time.Now().Unix()
	raw := fmt.Appendf(nil, `{"message":{"chat":{"id":%d},"message_thread_id":%d}}`, b.Chat, b.Thread)
	result, err := tx.ExecContext(ctx, `INSERT INTO inbox(id,raw,state,created_at,updated_at)
SELECT ?,?,'pending',?,? FROM bindings WHERE bot=? AND chat=? AND thread=? AND generation=?
AND workspace=? AND session=? AND session_id=? AND running=1`, id, raw, now, now, b.Bot, b.Chat, b.Thread, b.Generation, b.Workspace, b.Session, b.SessionID)
	if err != nil {
		return 0, err
	}
	if n, err := result.RowsAffected(); err != nil {
		return 0, err
	} else if n != 1 {
		return 0, ErrStaleBinding
	}
	return id, tx.Commit()
}
