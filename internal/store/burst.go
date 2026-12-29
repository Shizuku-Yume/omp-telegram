package store

import (
	"strings"
	"time"
)

// MergePending replaces the first pending update with the complete prompt and
// retires its fragments in the same transaction. Recovery sees either all
// originals or the single merged prompt, never a partially consumed burst.
func (s *Store) MergePending(first int64, raw []byte, fragments []int64) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	args := make([]any, 0, 5+len(fragments))
	args = append(args, first, raw, first, time.Now().Unix(), first)
	for _, id := range fragments {
		args = append(args, id)
	}
	result, err := tx.Exec(`UPDATE inbox SET raw=CASE WHEN id=? THEN ? ELSE raw END,
		state=CASE WHEN id=? THEN 'pending' ELSE 'done' END, updated_at=?
		WHERE state='pending' AND id IN (?`+strings.Repeat(",?", len(fragments))+`)`, args...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != int64(1+len(fragments)) {
		return ErrInboxStateTransition
	}
	return tx.Commit()
}
