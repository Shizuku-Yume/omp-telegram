package store

import (
	"context"
	"encoding/json"
)

// Only the latest confirmed visible version is searchable. Expiring a
// reference also removes its derived content and pin authority.
const deliveryFeedbackSchema = `
CREATE TABLE IF NOT EXISTS assistant_pins(token TEXT PRIMARY KEY);
CREATE TRIGGER IF NOT EXISTS forget_personal_content AFTER DELETE ON personal_references BEGIN
 DELETE FROM letter_bodies WHERE token=OLD.token;
 DELETE FROM assistant_pins WHERE token=OLD.token;
END;
CREATE TABLE IF NOT EXISTS private_receipts(bot INTEGER NOT NULL,chat INTEGER NOT NULL,thread INTEGER NOT NULL,
 at INTEGER NOT NULL DEFAULT(unixepoch()), info TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS private_receipts_target ON private_receipts(bot,chat,thread);
CREATE TRIGGER IF NOT EXISTS trim_private_receipts AFTER INSERT ON private_receipts BEGIN
 DELETE FROM private_receipts WHERE rowid IN (SELECT rowid FROM private_receipts WHERE bot=NEW.bot AND chat=NEW.chat AND thread=NEW.thread ORDER BY rowid DESC LIMIT -1 OFFSET 32);
 DELETE FROM private_receipts WHERE rowid IN (SELECT rowid FROM private_receipts ORDER BY rowid DESC LIMIT -1 OFFSET 1024);
END;`

const putLetter = `INSERT OR REPLACE INTO letter_bodies(token,body)
 SELECT token,? FROM personal_references WHERE bot=? AND chat=? AND thread=? AND message_id=? AND kind='assistant_text'`

func (s *Store) SaveLetter(bot, chat, thread, id int64, body string) error {
	_, err := s.DB.Exec(putLetter, body, bot, chat, thread, id)
	return err
}

func (s *Store) IsAuthoredLetter(ctx context.Context, bot, chat, thread, id int64) bool {
	var found bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM personal_references JOIN letter_bodies USING(token) WHERE bot=? AND chat=? AND thread=? AND message_id=?)`, bot, chat, thread, id).Scan(&found)
	return err == nil && found
}

func (s *Store) LetterContext(ctx context.Context, bot, chat, thread, id int64) string {
	var text string
	err := s.DB.QueryRowContext(ctx, `SELECT coalesce(l.body,o.text,'') FROM personal_references r
 LEFT JOIN letter_bodies l ON l.token=r.token
 LEFT JOIN outbox o ON o.id=r.outbox_id AND o.state='done' AND o.message_id=r.message_id AND o.assistant_body=1 AND o.chat=r.chat AND o.thread=r.thread
 WHERE r.bot=? AND r.chat=? AND r.thread=? AND r.message_id=? AND r.kind='assistant_text'`, bot, chat, thread, id).Scan(&text)
	if err != nil {
		return ""
	}
	return text
}

func (s *Store) PinTarget(ctx context.Context, bot, chat, thread int64, ref string, remove bool) (int64, error) {
	var id int64
	err := s.DB.QueryRowContext(ctx, `SELECT message_id FROM personal_references r WHERE bot=? AND chat=? AND thread=? AND token=? AND kind IN ('assistant_text','assistant_file','assistant_image','assistant_sticker') AND EXISTS(SELECT 1 FROM assistant_pins WHERE token=r.token)=?`, bot, chat, thread, ref, remove).Scan(&id)
	return id, err
}

func (s *Store) RecordPin(ctx context.Context, ref string, remove bool) error {
	if remove {
		_, err := s.DB.ExecContext(ctx, `DELETE FROM assistant_pins WHERE token=?`, ref)
		return err
	}
	_, err := s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO assistant_pins SELECT token FROM personal_references WHERE token=?`, ref)
	return err
}

// Do not put message bodies, filenames, API descriptions or full updates here.
type DeliveryReceipt struct {
	At             int64    `json:"at,omitempty"`
	ID             int64    `json:"message_id,omitempty"`
	Action         string   `json:"action"`
	Status         string   `json:"status"`
	Format         string   `json:"format,omitempty"`
	Effect         string   `json:"effect,omitempty"`
	EffectReturned bool     `json:"effect_returned,omitempty"`
	Emoji          []string `json:"emoji,omitempty"`
	EmojiReturned  []string `json:"emoji_returned,omitempty"`
}

func (s *Store) SaveReceipt(bot, chat, thread int64, r DeliveryReceipt) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.DB.Exec(`INSERT INTO private_receipts(bot,chat,thread,info) VALUES(?,?,?,?)`, bot, chat, thread, string(data))
	return err
}
func (s *Store) Receipts(ctx context.Context, bot, chat, thread int64) ([]DeliveryReceipt, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT at,info FROM private_receipts WHERE bot=? AND chat=? AND thread=? AND at>=unixepoch()-86400*14 ORDER BY rowid DESC LIMIT 32`, bot, chat, thread)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DeliveryReceipt{}
	for rows.Next() {
		var r DeliveryReceipt
		var raw []byte
		if err = rows.Scan(&r.At, &raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
