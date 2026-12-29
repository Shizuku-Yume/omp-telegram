package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Keep provenance with the outbox row so retention also removes the reference.
// NULL excludes non-tool sends (including session exports), -1 marks queued
// tool sends, and only a confirmed delivery gets the actual sending bot ID.
func ensureArtifactSchema(tx *sql.Tx) error {
	var exists bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('outbox') WHERE name='artifact_bot')").Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	// Legacy exports were always captionless documents. Keep only unambiguous
	// tool sends as metadata (0); never infer a Telegram message ID for them.
	_, err := tx.Exec(`ALTER TABLE outbox ADD COLUMN artifact_bot INTEGER;
UPDATE outbox SET artifact_bot=0 WHERE state='done' AND
 (kind IN ('photo','video') OR (kind='document' AND text<>''));
CREATE INDEX idx_outbox_artifacts ON outbox(chat,thread,id) WHERE state='done' AND artifact_bot IS NOT NULL;`)
	return err
}

func (s *Store) EnqueueArtifact(chat, thread int64, kind, path, name, caption string) error {
	if kind != "photo" && kind != "document" && kind != "video" {
		return fmt.Errorf("unsupported attachment kind %q", kind)
	}
	now := time.Now().Unix()
	_, err := s.DB.Exec(`INSERT INTO outbox(chat,thread,text,state,kind,path,name,created_at,updated_at,next_attempt_at,artifact_bot)
VALUES(?,?,?,'pending',?,?,?,?,?,?,-1)`, chat, thread, caption, kind, path, name, now, now, now)
	return err
}

func (s *Store) MarkAttachmentDelivered(id, bot, messageID int64) error {
	result, err := s.DB.Exec(`UPDATE outbox SET state='done',message_id=?,next_attempt_at=0,updated_at=?,
artifact_bot=CASE WHEN artifact_bot=-1 AND ?>0 THEN ? END
WHERE id=? AND state='sending' AND kind IN ('photo','document','video')`, messageID, time.Now().Unix(), bot, bot, id)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return fmt.Errorf("%w: attachment delivered", ErrOutboxStateTransition)
	}
	return nil
}

type PanelArtifact struct {
	ID        int64  `json:"id,string"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Delivered int64  `json:"delivered"`
	CanResend bool   `json:"canResend"`
}

// Legacy rows lack a bot ID. Only show their names in a topic with an
// unambiguous current owner binding, never as copyable messages.
func (s *Store) PanelArtifacts(ctx context.Context, bot, chat, thread, before int64, kind, search string, limit int) ([]PanelArtifact, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,name,kind,updated_at,artifact_bot>0 AND message_id>0
FROM outbox WHERE chat=? AND thread=? AND state='done' AND artifact_bot IS NOT NULL
AND (artifact_bot=? OR (artifact_bot=0 AND EXISTS (SELECT 1 FROM bindings WHERE bot=? AND chat=? AND thread=?)
 AND NOT EXISTS (SELECT 1 FROM bindings WHERE bot<>? AND chat=? AND thread=?)))
AND kind IN ('photo','document','video') AND id<? AND (?='' OR kind=?)
AND (?='' OR instr(lower(name),lower(?))>0) ORDER BY id DESC LIMIT ?`,
		chat, thread, bot, bot, chat, thread, bot, chat, thread, before, kind, kind, search, search, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []PanelArtifact{}
	for rows.Next() {
		var a PanelArtifact
		if err := rows.Scan(&a.ID, &a.Name, &a.Kind, &a.Delivered, &a.CanResend); err != nil {
			return nil, err
		}
		items = append(items, a)
	}
	return items, rows.Err()
}

func (s *Store) ArtifactMessage(ctx context.Context, bot, chat, thread, id int64) (int64, error) {
	var message int64
	err := s.DB.QueryRowContext(ctx, `SELECT message_id FROM outbox WHERE id=? AND artifact_bot=? AND artifact_bot>0
AND chat=? AND thread=? AND state='done' AND kind IN ('photo','document','video') AND message_id>0`,
		id, bot, chat, thread).Scan(&message)
	return message, err
}
