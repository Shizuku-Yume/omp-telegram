package store

import (
	"database/sql"
	"errors"
	"testing"
)

func TestReferenceAssistantProvenance(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, err = s.DB.Exec(`INSERT INTO outbox(id,chat,thread,text,header,kind,state,message_id,assistant_body,artifact_bot) VALUES
(1,7,11,'answer','secret','text','done',101,1,NULL),
(2,7,11,'secret','','text','done',102,0,NULL),
(3,7,11,'secret','','document','done',103,0,NULL),
(4,7,11,'secret','','text','uncertain',0,1,NULL),
(5,7,11,'sunset','','photo','done',105,0,21)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := int64(1); i <= 5; i++ {
		kind := "assistant_text"
		if i == 3 {
			kind = "assistant_file"
		} else if i == 5 {
			kind = "assistant_image"
		}
		if err := s.RecordReference(21, 7, 11, PersonalReference{MessageID: 100 + i, Kind: kind, CreatedAt: i}, 0, i, false); err != nil {
			t.Fatal(err)
		}
	}
	for query, want := range map[string]int{"answer": 1, "sunset": 1, "secret": 0, "": 2} {
		refs, err := s.FindReferences(t.Context(), 21, 7, 11, "", query)
		if err != nil || len(refs) != want {
			t.Fatalf("query %q got %+v, %v", query, refs, err)
		}
	}
}

func TestReferenceRetentionExpiresTokens(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, err = s.DB.Exec(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<513)
INSERT INTO personal_references(bot,chat,thread,message_id,created_at,kind,token)
SELECT 21,7,11,n,n,'owner_text','ref-'||n FROM seq`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResolveReference(21, 7, 11, "ref-1"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("old token remained usable: %v", err)
	}
	if id, err := s.ResolveReference(21, 7, 11, "ref-513"); err != nil || id != 513 {
		t.Fatalf("new token missing: id=%d, %v", id, err)
	}
}
