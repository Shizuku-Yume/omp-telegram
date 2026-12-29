package store

import "context"

type PanelTopic struct {
	Thread int64
	Name   string
}

// PanelTopics excludes unbound topic events, private messages from other owners
// and all session paths. Keep closed sessions available for explicit recovery.
func (s *Store) PanelTopics(ctx context.Context, bot, chat int64) ([]PanelTopic, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT b.thread,coalesce(n.name,'') FROM bindings b
LEFT JOIN topic_names n USING(bot,chat,thread)
WHERE b.bot=? AND b.chat=? AND b.thread>0 AND b.generation>0 ORDER BY b.last_used_at DESC,b.thread`, bot, chat)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var topics []PanelTopic
	for rows.Next() {
		var t PanelTopic
		if err := rows.Scan(&t.Thread, &t.Name); err != nil {
			return nil, err
		}
		topics = append(topics, t)
	}
	return topics, rows.Err()
}
