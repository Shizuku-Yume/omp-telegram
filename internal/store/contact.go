package store

import "time"

// Seed once from the bounded reference index, not session-file modification
// times. Compaction, extension reloads and status reads are not conversation.
func (s *Store) SeedContact(bot, chat int64) error {
	_, err := s.DB.Exec(`WITH recent AS (
    SELECT coalesce(max(CASE WHEN kind LIKE 'owner_%' THEN created_at END),0)*1000 owner,
      coalesce(max(CASE WHEN kind LIKE 'assistant_%' THEN created_at END),0)*1000 reply,
      coalesce(max(CASE WHEN thread=0 AND kind LIKE 'owner_%' THEN created_at END),0)*1000 principal
    FROM personal_references WHERE bot=? AND chat=?
  ) INSERT OR IGNORE INTO meta(key,value)
    SELECT 'contact_owner_ms',owner FROM recent UNION ALL
    SELECT 'contact_main_ms',principal FROM recent UNION ALL
    SELECT 'contact_reply_ms',reply FROM recent UNION ALL SELECT 'contact_revision',0`, bot, chat)
	return err
}

// A signal contains neither a message nor model/provider diagnostics.
type Signal uint8

const (
	ReplyDelivered Signal = iota
	ModelSuccess
	ModelFailure
	WorkerFailure
	PollFailure
)

func (s *Store) RecordSignal(kind Signal, at time.Time) error {
	var err error
	switch kind {
	case ReplyDelivered:
		_, err = s.DB.Exec(`INSERT INTO meta(key,value) VALUES('contact_reply_ms',?),('contact_revision',1)
    ON CONFLICT(key) DO UPDATE SET value=CASE excluded.key WHEN 'contact_revision' THEN value+1 ELSE max(value,excluded.value) END`, at.UnixMilli())
	case ModelSuccess:
		_, err = s.DB.Exec(`INSERT INTO meta(key,value) VALUES('model_success_at',?),('model_failures',0)
    ON CONFLICT(key) DO UPDATE SET value=excluded.value`, at.Unix())
	case ModelFailure, WorkerFailure:
		key, counter := "model_failure_at", "model_failures"
		if kind == WorkerFailure {
			key, counter = "worker_error_at", "worker_errors"
		}
		_, err = s.DB.Exec(`INSERT INTO meta(key,value) VALUES(?,?),(?,1)
    ON CONFLICT(key) DO UPDATE SET value=CASE excluded.key WHEN ? THEN value+1 ELSE excluded.value END`, key, at.Unix(), counter, counter)
	case PollFailure:
		_, err = s.DB.Exec(`INSERT INTO meta(key,value) VALUES('last_poll_error',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, at.Unix())
	}
	return err
}
