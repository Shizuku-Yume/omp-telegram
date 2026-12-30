package store

import (
	"context"
	"database/sql"
	"encoding/json"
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
	if !exists {
		// Legacy exports were always captionless documents. Keep only unambiguous
		// tool sends as metadata (0); never infer a Telegram message ID for them.
		if _, err := tx.Exec(`ALTER TABLE outbox ADD COLUMN artifact_bot INTEGER;
UPDATE outbox SET artifact_bot=0 WHERE state='done' AND
 (kind IN ('photo','video') OR (kind='document' AND text<>''));
CREATE INDEX idx_outbox_artifacts ON outbox(chat,thread,id) WHERE state='done' AND artifact_bot IS NOT NULL;`); err != nil {
			return err
		}
	}
	// inbox_id controls reply routing and progress cleanup. Artifact delivery
	// can outlive completion and must never participate in either protocol.
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('outbox') WHERE name='artifact_task')").Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	_, err := tx.Exec(`ALTER TABLE outbox ADD COLUMN artifact_task TEXT;
CREATE INDEX idx_outbox_artifact_task ON outbox(chat,thread,artifact_task,id) WHERE artifact_task IS NOT NULL;`)
	return err
}

func (s *Store) EnqueueArtifact(chat, thread int64, task, kind, path, name, caption string) error {
	if kind != "photo" && kind != "document" && kind != "video" && kind != "link" {
		return fmt.Errorf("unsupported attachment kind %q", kind)
	}
	now := time.Now().Unix()
	_, err := s.DB.Exec(`INSERT INTO outbox(chat,thread,text,state,kind,path,name,created_at,updated_at,next_attempt_at,artifact_bot,artifact_task)
VALUES(?,?,?,'pending',?,?,?,?,?,?,-1,?)`, chat, thread, caption, kind, path, name, now, now, now, task)
	return err
}

func (s *Store) MarkAttachmentDelivered(id, bot, messageID int64) error {
	result, err := s.DB.Exec(`UPDATE outbox SET state='done',message_id=?,next_attempt_at=0,updated_at=?,
artifact_bot=CASE WHEN artifact_bot=-1 AND ?>0 THEN ? END
WHERE id=? AND state='sending' AND kind IN ('photo','document','video','link')`, messageID, time.Now().Unix(), bot, bot, id)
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
	Task      string `json:"task,omitempty"`
}

// Legacy rows lack a bot ID. Only show their names in a topic with an
// unambiguous current owner binding, never as copyable messages.
func (s *Store) PanelArtifacts(ctx context.Context, bot, chat, thread, before int64, task, kind, search string, limit int) ([]PanelArtifact, error) {
	const query = `SELECT id,name,kind,updated_at,artifact_bot>0,coalesce(artifact_task,'')
FROM outbox WHERE chat=? AND thread=? AND state='done' AND artifact_bot IS NOT NULL
AND kind IN ('photo','document','video','link') AND id<? AND (?='' OR kind=?)
AND (?='' OR instr(lower(name),lower(?))>0) AND `
	const confirmed = `artifact_bot=? AND artifact_bot>0 AND message_id>0`
	const order = ` ORDER BY id DESC LIMIT ?`
	var rows *sql.Rows
	var err error
	if task != "" {
		rows, err = s.DB.QueryContext(ctx, query+confirmed+` AND artifact_task=?`+order,
			chat, thread, before, kind, kind, search, search, bot, task, limit)
	} else {
		rows, err = s.DB.QueryContext(ctx, query+`((`+confirmed+`) OR (artifact_bot=0 AND kind<>'link'
 AND EXISTS (SELECT 1 FROM bindings WHERE bot=? AND chat=? AND thread=?)
 AND NOT EXISTS (SELECT 1 FROM bindings WHERE bot<>? AND chat=? AND thread=?)))`+order,
			chat, thread, before, kind, kind, search, search, bot, bot, chat, thread, bot, chat, thread, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []PanelArtifact{}
	for rows.Next() {
		var a PanelArtifact
		if err := rows.Scan(&a.ID, &a.Name, &a.Kind, &a.Delivered, &a.CanResend, &a.Task); err != nil {
			return nil, err
		}
		items = append(items, a)
	}
	return items, rows.Err()
}

func (s *Store) ArtifactMessage(ctx context.Context, bot, chat, thread, id int64) (int64, error) {
	var message int64
	err := s.DB.QueryRowContext(ctx, `SELECT message_id FROM outbox WHERE id=? AND artifact_bot=? AND artifact_bot>0
AND chat=? AND thread=? AND state='done' AND kind IN ('photo','document','video','link') AND message_id>0`,
		id, bot, chat, thread).Scan(&message)
	return message, err
}

type ArtifactReceipt struct {
	Count int
	State InboxState
}

// Read both views in one snapshot. The last receipt can arrive before the
// timeline write, and retention can remove individual copies independently.
func (s *Store) ArtifactReceipts(ctx context.Context, b Binding, tasks []string) (map[string]ArtifactReceipt, error) {
	keys, err := json.Marshal(tasks)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT k.value,
 (SELECT count(*) FROM outbox WHERE chat=? AND thread=? AND artifact_task=k.value
  AND artifact_bot=? AND artifact_bot>0 AND state='done' AND message_id>0
  AND kind IN ('photo','document','video','link')), coalesce(i.state,'')
FROM json_each(?) AS k LEFT JOIN attachment_turns AS t ON t.chat=? AND t.thread=? AND t.task=k.value
LEFT JOIN inbox AS i ON i.id=t.inbox_id`, b.Chat, b.Thread, b.Bot, string(keys), b.Chat, b.Thread)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	receipts := make(map[string]ArtifactReceipt, len(tasks))
	for rows.Next() {
		var task string
		var receipt ArtifactReceipt
		if err := rows.Scan(&task, &receipt.Count, &receipt.State); err != nil {
			return nil, err
		}
		receipts[task] = receipt
	}
	return receipts, rows.Err()
}
