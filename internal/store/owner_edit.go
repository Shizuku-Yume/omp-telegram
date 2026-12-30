package store

import (
	"context"
	"database/sql"
	"errors"
)

// Keep at most the latest replacement, never an editor transcript. Capture
// the native session at admission, not when an edit happens to arrive. An
// edit may precede admission, but cannot become context without that proof.
const ownerRevisionSchema = `
CREATE TABLE IF NOT EXISTS owner_revisions (
 inbox_id INTEGER PRIMARY KEY, bot INTEGER NOT NULL, chat INTEGER NOT NULL, thread INTEGER NOT NULL,
 message_id INTEGER NOT NULL, session TEXT, body TEXT, edited_at INTEGER, update_id INTEGER, consumed_by INTEGER);
CREATE INDEX IF NOT EXISTS owner_revision_pending ON owner_revisions(bot,chat,thread,edited_at DESC,update_id DESC)
 WHERE body IS NOT NULL AND consumed_by IS NULL;
CREATE INDEX IF NOT EXISTS owner_revision_claim ON owner_revisions(consumed_by) WHERE consumed_by IS NOT NULL;
CREATE INDEX IF NOT EXISTS owner_revision_waiting ON owner_revisions(update_id DESC) WHERE session IS NULL;
CREATE TRIGGER IF NOT EXISTS admit_owner_reference AFTER INSERT ON personal_references
WHEN NEW.inbox_id IS NOT NULL AND NEW.kind IN ('owner_text','owner_image','owner_file') BEGIN
 INSERT INTO owner_revisions(inbox_id,bot,chat,thread,message_id,session)
 SELECT NEW.inbox_id,NEW.bot,NEW.chat,NEW.thread,NEW.message_id,coalesce((SELECT session FROM bindings
  WHERE bot=NEW.bot AND chat=NEW.chat AND thread=NEW.thread),'')
 WHERE EXISTS(SELECT 1 FROM inbox WHERE id=NEW.inbox_id)
 ON CONFLICT(inbox_id) DO UPDATE SET session=excluded.session
 WHERE bot=NEW.bot AND chat=NEW.chat AND thread=NEW.thread AND message_id=NEW.message_id;
END;
CREATE TRIGGER IF NOT EXISTS forget_owner_reference AFTER DELETE ON personal_references WHEN OLD.inbox_id IS NOT NULL BEGIN
 DELETE FROM owner_revisions WHERE inbox_id=OLD.inbox_id;
END;
CREATE TRIGGER IF NOT EXISTS forget_owner_source AFTER DELETE ON inbox BEGIN
 DELETE FROM owner_revisions WHERE inbox_id=OLD.id;
END;
CREATE TRIGGER IF NOT EXISTS reopen_owner_edits AFTER UPDATE OF state ON inbox
WHEN OLD.state='submitted' AND NEW.state='pending' BEGIN
 UPDATE owner_revisions SET consumed_by=NULL WHERE consumed_by=OLD.id;
END;`

// OwnerEditSource first tries the ordinary reference index. A polling batch
// may also contain edits of a still queued message or a just-merged fragment
// whose root has yet to receive its prompt ACK. Don't scan historical bodies.
func (s *Store) OwnerEditSource(bot, chat, thread, message int64) (int64, []byte, error) {
	var id int64
	var raw []byte
	err := s.DB.QueryRow(`SELECT i.id,i.raw FROM personal_references r JOIN inbox i ON i.id=r.inbox_id
 WHERE r.bot=? AND r.chat=? AND r.thread=? AND r.message_id=? AND r.kind IN ('owner_text','owner_image','owner_file')`,
		bot, chat, thread, message).Scan(&id, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		err = s.DB.QueryRow(`SELECT id,raw FROM inbox WHERE id IN (
 SELECT id FROM inbox WHERE state IN ('pending','submitted') UNION ALL
 SELECT id FROM (SELECT id FROM inbox WHERE state='done' ORDER BY id DESC LIMIT 512))
 AND json_valid(CAST(raw AS TEXT)) AND json_extract(CAST(raw AS TEXT),'$.message.message_id')=?
 AND json_extract(CAST(raw AS TEXT),'$.message.chat.id')=?
 AND json_extract(CAST(raw AS TEXT),'$.message.message_thread_id')=? LIMIT 1`, message, chat, thread).Scan(&id, &raw)
	}
	return id, raw, err
}

type OwnerRevision struct {
	InboxID   int64  `json:"-"`
	UpdateID  int64  `json:"-"`
	MessageID int64  `json:"message_id"`
	Ref       string `json:"ref"`
	CreatedAt int64  `json:"created_at"`
	EditedAt  int64  `json:"edit_date"`
	Body      string `json:"text_or_caption"`
}

// An unchanged edit (including a metadata-only event) advances the ordering
// fence without rearming a delivered correction. Bound unadmitted candidates
// independently of reference trimming, including rejected or cancelled tasks.
func (s *Store) RecordOwnerEdit(bot, chat, thread int64, v OwnerRevision, original string) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`INSERT INTO owner_revisions(inbox_id,bot,chat,thread,message_id,body,edited_at,update_id,consumed_by)
 SELECT ?,?,?,?,?,?,?,?,CASE WHEN ?=? THEN -1 END WHERE EXISTS(SELECT 1 FROM inbox WHERE id=?)
 ON CONFLICT(inbox_id) DO UPDATE SET body=excluded.body,edited_at=excluded.edited_at,update_id=excluded.update_id,
 consumed_by=CASE WHEN body IS NULL THEN excluded.consumed_by WHEN body=excluded.body THEN consumed_by END
 WHERE bot=excluded.bot AND chat=excluded.chat AND thread=excluded.thread AND message_id=excluded.message_id
 AND (edited_at IS NULL OR (edited_at,update_id)<(excluded.edited_at,excluded.update_id))`,
		v.InboxID, bot, chat, thread, v.MessageID, v.Body, v.EditedAt, v.UpdateID, v.Body, original, v.InboxID)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(`DELETE FROM owner_revisions WHERE inbox_id IN (
 SELECT inbox_id FROM owner_revisions WHERE session IS NULL ORDER BY update_id DESC LIMIT -1 OFFSET 512)`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) OwnerEdits(ctx context.Context, bot, chat, thread, current int64, session string) ([]OwnerRevision, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT v.inbox_id,v.update_id,v.message_id,v.edited_at,v.body,coalesce(r.token,''),coalesce(r.created_at,0)
 FROM owner_revisions v LEFT JOIN personal_references r ON r.bot=v.bot AND r.chat=v.chat AND r.thread=v.thread
 AND r.message_id=v.message_id AND r.inbox_id=v.inbox_id
 WHERE v.bot=? AND v.chat=? AND v.thread=? AND v.body IS NOT NULL AND v.consumed_by IS NULL
 AND (v.inbox_id=? OR (v.session<>'' AND v.session=? AND r.token IS NOT NULL))
 ORDER BY v.inbox_id=? DESC,v.edited_at DESC,v.update_id DESC LIMIT 5`, bot, chat, thread, current, session, current)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var edits []OwnerRevision
	for rows.Next() {
		var v OwnerRevision
		if err := rows.Scan(&v.InboxID, &v.UpdateID, &v.MessageID, &v.EditedAt, &v.Body, &v.Ref, &v.CreatedAt); err != nil {
			return nil, err
		}
		edits = append(edits, v)
	}
	return edits, rows.Err()
}

// Claim only revisions that fit the actual RPC frame, before sending it.
// A newer edit racing preparation stays available; an uncertain submission
// never releases its claim. Only an explicit pre-admission reopen does.
func (s *Store) ClaimOwnerEdits(ctx context.Context, current int64, edits []OwnerRevision) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	for _, v := range edits {
		res, err := tx.ExecContext(ctx, `UPDATE owner_revisions SET consumed_by=?
 WHERE inbox_id=? AND update_id=? AND consumed_by IS NULL
 AND EXISTS(SELECT 1 FROM inbox WHERE id=? AND state='submitted' AND task_submission=1)`, current, v.InboxID, v.UpdateID, current)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		if err != nil || n != 1 {
			return false, err
		}
	}
	return true, tx.Commit()
}
