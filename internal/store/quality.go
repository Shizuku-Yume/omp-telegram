package store

// Quality is optional, private-chat-only telemetry. Keep it independent of the
// inbox/outbox schema and never join aggregates to conversations or messages.
func (s *Store) InitQuality() error {
	_, err := s.DB.Exec(`CREATE TABLE IF NOT EXISTS quality_daily (
		day TEXT PRIMARY KEY, summary TEXT NOT NULL CHECK(length(summary)<=65536)
	) WITHOUT ROWID`)
	return err
}

func (s *Store) QualityDay(day, oldest string) ([]byte, error) {
	if _, err := s.DB.Exec(`DELETE FROM quality_daily WHERE day < ?`, oldest); err != nil {
		return nil, err
	}
	var data []byte
	err := s.DB.QueryRow(`SELECT COALESCE((SELECT summary FROM quality_daily WHERE day=?),'{}')`, day).Scan(&data)
	return data, err
}

func (s *Store) SaveQualityDay(day string, data []byte) error {
	_, err := s.DB.Exec(`INSERT INTO quality_daily(day,summary) VALUES(?,?)
		ON CONFLICT(day) DO UPDATE SET summary=excluded.summary`, day, string(data))
	return err
}
