package store

import (
	"context"
	"crypto/rand"
)

// Telegram message IDs are unique within a chat, including private topics.
// Source IDs only point into the ordinary retention-managed queues. They do
// not keep the queues alive or preserve text after cleanup.
const referenceSchema = `CREATE TABLE IF NOT EXISTS personal_references (
 bot INTEGER NOT NULL, chat INTEGER NOT NULL, thread INTEGER NOT NULL,
 message_id INTEGER NOT NULL, kind TEXT NOT NULL CHECK(kind IN
 ('owner_text','owner_image','owner_file','assistant_text','assistant_image','assistant_file','assistant_sticker')),
 created_at INTEGER NOT NULL, token TEXT NOT NULL UNIQUE,
 inbox_id INTEGER, outbox_id INTEGER, merged INTEGER NOT NULL DEFAULT 0,
 reaction TEXT NOT NULL DEFAULT '', reaction_at INTEGER NOT NULL DEFAULT 0, reaction_update INTEGER NOT NULL DEFAULT -1,
 PRIMARY KEY(bot,chat,thread,message_id), UNIQUE(bot,chat,message_id));
CREATE INDEX IF NOT EXISTS personal_reference_topic ON personal_references(bot,chat,thread,created_at,message_id);
CREATE INDEX IF NOT EXISTS personal_reference_time ON personal_references(created_at);
CREATE TRIGGER IF NOT EXISTS trim_personal_references AFTER INSERT ON personal_references BEGIN
 DELETE FROM personal_references WHERE rowid IN (
  SELECT rowid FROM personal_references WHERE bot=NEW.bot AND chat=NEW.chat AND thread=NEW.thread
  ORDER BY created_at DESC,message_id DESC LIMIT -1 OFFSET 512);
 DELETE FROM personal_references WHERE rowid IN (
  SELECT rowid FROM personal_references ORDER BY created_at DESC,rowid DESC LIMIT -1 OFFSET 8192);
END;
CREATE TABLE IF NOT EXISTS personal_edits (
 bot INTEGER NOT NULL, chat INTEGER NOT NULL, thread INTEGER NOT NULL,
 message_id INTEGER NOT NULL, outbox_id INTEGER, PRIMARY KEY(bot,chat,thread,message_id));
CREATE TABLE IF NOT EXISTS letter_bodies(token TEXT PRIMARY KEY,body TEXT NOT NULL);
DELETE FROM letter_bodies WHERE token IN (SELECT token FROM personal_references JOIN personal_edits USING(bot,chat,thread,message_id));
-- An interrupted request may have reached Telegram. Retire its original
-- body before startup releases the shared actions_pending=2 claims.
UPDATE outbox SET header_editable=0,header_pending=0 WHERE id IN (SELECT outbox_id FROM personal_edits);
UPDATE personal_references SET outbox_id=NULL WHERE (bot,chat,thread,message_id) IN
 (SELECT bot,chat,thread,message_id FROM personal_edits);
DELETE FROM personal_edits;`

type PersonalReference struct {
	Ref        string `json:"ref"`
	MessageID  int64  `json:"message_id"`
	Kind       string `json:"kind"`
	CreatedAt  int64  `json:"created_at"`
	Reaction   string `json:"owner_reaction,omitempty"`
	ReactionAt int64  `json:"reaction_at,omitempty"`
}

func (s *Store) ReferenceInput(id int64, state InboxState) ([]byte, error) {
	var raw []byte
	err := s.DB.QueryRow(`SELECT raw FROM inbox WHERE id=? AND state=?`, id, state).Scan(&raw)
	return raw, err
}

func (s *Store) RecordReference(bot, chat, thread int64, r PersonalReference, inbox, outbox int64, merged bool) error {
	_, err := s.DB.Exec(`INSERT INTO personal_references(bot,chat,thread,message_id,kind,created_at,token,inbox_id,outbox_id,merged)
SELECT ?,?,?,?,?,?,?,NULLIF(?,0),NULLIF(?,0),? WHERE ?=0 OR EXISTS (
 SELECT 1 FROM outbox WHERE id=? AND chat=? AND thread=? AND state='done'
 AND (assistant_body=1 OR artifact_bot IN (-1,?)))
ON CONFLICT(bot,chat,message_id) DO NOTHING`,
		bot, chat, thread, r.MessageID, r.Kind, r.CreatedAt, rand.Text(), inbox, outbox, merged, outbox, outbox, chat, thread, bot)
	return err
}

func (s *Store) ResolveReference(bot, chat, thread int64, token string) (int64, error) {
	var id int64
	err := s.DB.QueryRow(`SELECT message_id FROM personal_references WHERE bot=? AND chat=? AND thread=? AND token=?`, bot, chat, thread, token).Scan(&id)
	return id, err
}

// BeginPersonalEdit also claims direct sends, which have no outbox row.
// Keep the claim independent of reference trimming. A submitted turn can
// still attach buttons or finalize a header, even after its first bubble sent.
func (s *Store) BeginPersonalEdit(ctx context.Context, bot, chat, thread int64, ref string) (int64, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var messageID, outboxID int64
	err = tx.QueryRowContext(ctx, `INSERT INTO personal_edits(bot,chat,thread,message_id,outbox_id)
SELECT r.bot,r.chat,r.thread,r.message_id,r.outbox_id FROM personal_references r
WHERE r.bot=? AND r.chat=? AND r.thread=? AND r.token=? AND r.message_id>0
 AND r.kind='assistant_text' AND r.inbox_id IS NULL AND (r.outbox_id IS NULL OR EXISTS (
 SELECT 1 FROM outbox o WHERE o.id=r.outbox_id AND o.chat=r.chat AND o.thread=r.thread AND o.message_id=r.message_id
 AND o.state='done' AND o.kind='text' AND o.assistant_body=1
 AND o.header_pending=0 AND o.actions_pending=0 AND o.final_actions=''
 AND NOT EXISTS (SELECT 1 FROM final_actions WHERE outbox_id=o.id)
 AND NOT EXISTS (SELECT 1 FROM inbox WHERE id=o.inbox_id AND state IN ('pending','submitted','delivering'))))
ON CONFLICT DO NOTHING RETURNING message_id,coalesce(outbox_id,0)`, bot, chat, thread, ref).Scan(&messageID, &outboxID)
	if err != nil {
		return 0, err
	}
	if outboxID != 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE outbox SET actions_pending=2 WHERE id=?`, outboxID); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return messageID, nil
}

// A definitive rejection retains the original match. Ambiguous writes clear
// the stale search source without indexing an unconfirmed replacement.
func (s *Store) FinishPersonalEdit(ctx context.Context, bot, chat, thread, messageID int64, edited bool, replacement *string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var outboxID int64
	err = tx.QueryRowContext(ctx, `DELETE FROM personal_edits WHERE bot=? AND chat=? AND thread=? AND message_id=?
RETURNING coalesce(outbox_id,0)`, bot, chat, thread, messageID).Scan(&outboxID)
	if err != nil {
		return err
	}
	if outboxID != 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE outbox SET actions_pending=0,
header_editable=CASE WHEN ? THEN 0 ELSE header_editable END,
header_pending=CASE WHEN ? THEN 0 ELSE header_pending END WHERE id=?`, edited, edited, outboxID); err != nil {
			return err
		}
	}
	if edited {
		if _, err = tx.ExecContext(ctx, `UPDATE personal_references SET outbox_id=NULL WHERE bot=? AND chat=? AND thread=? AND message_id=?`, bot, chat, thread, messageID); err != nil {
			return err
		}
		if replacement != nil {
			_, err = tx.ExecContext(ctx, putLetter, *replacement, bot, chat, thread, messageID)
		} else {
			_, err = tx.ExecContext(ctx, `DELETE FROM letter_bodies WHERE token=(SELECT token FROM personal_references WHERE bot=? AND chat=? AND thread=? AND message_id=?)`, bot, chat, thread, messageID)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Do not expose payloads, headers, quotes, filenames, or previews. A literal
// match considers only current confirmed text/caption, never surrounding JSON.
// The first inbox row of a burst contains all fragments joined by newlines.
func (s *Store) FindReferences(ctx context.Context, bot, chat, thread int64, kind, query string) ([]PersonalReference, error) {
	const base = `SELECT r.token,r.message_id,r.kind,r.created_at,r.reaction,r.reaction_at FROM personal_references r
WHERE r.bot=? AND r.chat=? AND r.thread=? AND (?='' OR r.kind IN ('owner_'||?, 'assistant_'||?))`
	const match = ` AND (EXISTS (
 SELECT 1 FROM inbox i WHERE i.id=r.inbox_id AND length(i.raw)>0 AND json_valid(CAST(i.raw AS TEXT))
 AND json_extract(CAST(i.raw AS TEXT),'$.message.message_id')=r.message_id
 AND json_extract(CAST(i.raw AS TEXT),'$.message.chat.id')=r.chat
 AND json_extract(CAST(i.raw AS TEXT),'$.message.message_thread_id')=r.thread
 AND json_extract(CAST(i.raw AS TEXT),'$.message.from.id')=r.chat
 AND instr(coalesce((SELECT v.body FROM owner_revisions v WHERE v.inbox_id=i.id AND v.bot=r.bot AND v.chat=r.chat AND v.thread=r.thread AND v.message_id=r.message_id),CASE WHEN r.merged THEN substr(json_extract(CAST(i.raw AS TEXT),'$.message.text'),1,
 instr(json_extract(CAST(i.raw AS TEXT),'$.message.text'),char(10))-1)
 ELSE coalesce(nullif(json_extract(CAST(i.raw AS TEXT),'$.message.text'),''),json_extract(CAST(i.raw AS TEXT),'$.message.caption')) END),?)>0)
 OR EXISTS (SELECT 1 FROM letter_bodies l WHERE l.token=r.token AND instr(l.body,?)>0)
 OR EXISTS (SELECT 1 FROM outbox o WHERE o.id=r.outbox_id AND o.state='done' AND o.chat=r.chat AND o.thread=r.thread
 AND (o.assistant_body=1 OR o.kind IN ('photo','document','video')) AND instr(o.text,?)>0))`
	const tail = ` ORDER BY r.created_at DESC,r.message_id DESC LIMIT 16`
	if query == "" {
		return s.references(ctx, base+tail, bot, chat, thread, kind, kind, kind)
	}
	return s.references(ctx, base+match+tail, bot, chat, thread, kind, kind, kind, query, query, query)
}

func (s *Store) references(ctx context.Context, query string, args ...any) ([]PersonalReference, error) {
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	refs := []PersonalReference{}
	for rows.Next() {
		var r PersonalReference
		if err := rows.Scan(&r.Ref, &r.MessageID, &r.Kind, &r.CreatedAt, &r.Reaction, &r.ReactionAt); err != nil {
			return nil, err
		}
		refs = append(refs, r)
	}
	return refs, rows.Err()
}

// Telegram can redeliver an update if advancing the poll offset fails.
// Keep removal timestamps too, so neither retries nor old edits resurrect it.
func (s *Store) SetReferenceReaction(bot, chat, messageID, date, updateID int64, reaction string) error {
	_, err := s.DB.Exec(`UPDATE personal_references SET reaction=?,reaction_at=?,reaction_update=?
WHERE bot=? AND chat=? AND message_id=? AND (reaction_at,reaction_update)<(?,?)`,
		reaction, date, updateID, bot, chat, messageID, date, updateID)
	return err
}

func (s *Store) RecentReactions(ctx context.Context, bot, chat, thread, since int64) ([]PersonalReference, error) {
	return s.references(ctx, `SELECT token,message_id,kind,created_at,reaction,reaction_at FROM personal_references
WHERE bot=? AND chat=? AND thread=? AND reaction_at>=? ORDER BY reaction_at DESC,reaction_update DESC LIMIT 4`, bot, chat, thread, since)
}
