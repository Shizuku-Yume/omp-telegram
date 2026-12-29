package store

import (
	"context"
	"database/sql"
)

// A panel alias is local to its topic. Neither titles nor previews from the
// native transcript are copied into the bridge database.
func ensurePanelSessionSchema(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS panel_sessions (
 bot INTEGER NOT NULL, chat INTEGER NOT NULL, thread INTEGER NOT NULL,
 session_id TEXT NOT NULL COLLATE NOCASE, alias TEXT NOT NULL DEFAULT '',
 favorite INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(bot,chat,thread,session_id))`)
	return err
}

type PanelSessionLabel struct {
	Alias    string
	Favorite bool
}

func (s *Store) PanelSessionLabels(ctx context.Context, bot, chat, thread int64) (map[string]PanelSessionLabel, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT lower(session_id),alias,favorite FROM panel_sessions WHERE bot=? AND chat=? AND thread=?`, bot, chat, thread)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	labels := make(map[string]PanelSessionLabel)
	for rows.Next() {
		var id string
		var label PanelSessionLabel
		if err := rows.Scan(&id, &label.Alias, &label.Favorite); err != nil {
			return nil, err
		}
		labels[id] = label
	}
	return labels, rows.Err()
}

func (s *Store) PanelSessionAlias(ctx context.Context, b Binding) string {
	var alias string
	_ = s.DB.QueryRowContext(ctx, `SELECT alias FROM panel_sessions WHERE bot=? AND chat=? AND thread=? AND session_id=?`, b.Bot, b.Chat, b.Thread, b.SessionID).Scan(&alias)
	return alias
}

func (s *Store) SetPanelSessionLabel(ctx context.Context, current Binding, id string, alias *string, favorite *bool) error {
	result, err := s.DB.ExecContext(ctx, `INSERT INTO panel_sessions(bot,chat,thread,session_id,alias,favorite)
SELECT bot,chat,thread,?,COALESCE(?,''),COALESCE(?,0) FROM bindings
WHERE bot=? AND chat=? AND thread=? AND generation=? AND session=?
ON CONFLICT(bot,chat,thread,session_id) DO UPDATE SET alias=COALESCE(?,alias), favorite=COALESCE(?,favorite)`,
		id, alias, favorite, current.Bot, current.Chat, current.Thread, current.Generation, current.Session, alias, favorite)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrStaleBinding
	}
	return nil
}
