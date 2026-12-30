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

func TestPersonalEditRequiresOwnSettledText(t *testing.T) {
	s := openTestStore(t, t.TempDir())
	ctx := t.Context()
	_, err := s.DB.Exec(`INSERT INTO inbox(id,raw,state) VALUES(10,'{}','submitted');
INSERT INTO outbox(id,inbox_id,chat,thread,text,kind,state,message_id,assistant_body,header_pending,actions_pending,final_actions) VALUES
(1,0,7,11,'link','link','done',101,0,0,0,''),
(2,0,7,11,'control','text','done',102,0,0,0,''),
(3,0,7,11,'other message','text','done',903,1,0,0,''),
(4,0,7,11,'buttons','text','done',104,1,0,0,'[{}]'),
(5,0,7,11,'header','text','done',105,1,1,0,''),
(6,0,7,11,'pending','text','done',106,1,0,1,''),
(7,0,7,11,'active','text','done',107,1,0,2,''),
(8,0,7,11,'sending','text','sending',108,1,0,0,''),
(9,10,7,11,'unfinished','text','done',109,1,0,0,'');
INSERT INTO personal_references(bot,chat,thread,message_id,kind,created_at,token,outbox_id)
SELECT 21,7,11,id+100,'assistant_text',1,text,id FROM outbox;
INSERT INTO personal_references(bot,chat,thread,message_id,kind,created_at,token) VALUES
(21,7,11,110,'owner_text',1,'owner'),(21,7,11,111,'assistant_image',1,'photo'),(21,7,11,112,'assistant_text',1,'direct');`)
	requireStoreOK(t, err)
	deny := func(bot, chat, thread int64, token string) {
		t.Helper()
		if id, err := s.BeginPersonalEdit(ctx, bot, chat, thread, token); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("unexpected claim for %q: %d, %v", token, id, err)
		}
	}
	for _, token := range []string{"link", "control", "other message", "buttons", "header", "pending", "active", "sending", "unfinished", "owner", "photo", "unknown"} {
		deny(21, 7, 11, token)
	}
	deny(22, 7, 11, "direct")
	deny(21, 8, 11, "direct")
	deny(21, 7, 12, "direct")
	for _, edited := range []bool{false, true} {
		id, err := s.BeginPersonalEdit(ctx, 21, 7, 11, "direct")
		requireStoreOK(t, err)
		if id != 112 {
			t.Fatalf("wrong direct target: %d", id)
		}
		deny(21, 7, 11, "direct")
		requireStoreOK(t, s.FinishPersonalEdit(ctx, 21, 7, 11, id, edited, nil))
	}
}

func TestPersonalEditFencesLateHeaders(t *testing.T) {
	for _, outcome := range []string{"confirmed", "rejected", "interrupted"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			s := openTestStore(t, dir)
			_, err := s.DB.Exec(`INSERT INTO outbox(id,chat,thread,text,state,message_id,assistant_body,header_editable)
VALUES(1,7,11,'original','done',101,1,1)`)
			requireStoreOK(t, err)
			requireStoreOK(t, s.RecordReference(21, 7, 11, PersonalReference{MessageID: 101, Kind: "assistant_text"}, 0, 1, false))
			refs, err := s.FindReferences(ctx, 21, 7, 11, "text", "original")
			requireStoreOK(t, err)
			if len(refs) != 1 {
				t.Fatalf("missing original reference: %+v", refs)
			}
			token := refs[0].Ref
			id, err := s.BeginPersonalEdit(ctx, 21, 7, 11, token)
			requireStoreOK(t, err)
			_, err = s.CleanupMessages(ctx, 1)
			requireStoreOK(t, err)
			requireStoreOK(t, s.SetAssistantHeader(ctx, 1, "late quota"))
			if _, err := s.NextAssistantHeader(); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("header raced manual edit: %v", err)
			}
			if outcome == "interrupted" {
				requireStoreOK(t, s.Close())
				s = openTestStore(t, dir)
			} else {
				updated := "edited version"
				requireStoreOK(t, s.FinishPersonalEdit(ctx, 21, 7, 11, id, outcome == "confirmed", &updated))
				matches, e := s.FindReferences(ctx, 21, 7, 11, "text", updated)
				requireStoreOK(t, e)
				if (len(matches) == 1) != (outcome == "confirmed") || len(matches) == 1 && matches[0].Ref != token {
					t.Fatalf("edit search mismatch: %v", matches)
				}
			}
			refs, err = s.FindReferences(ctx, 21, 7, 11, "text", "original")
			requireStoreOK(t, err)
			if outcome == "rejected" {
				out, err := s.NextAssistantHeader()
				requireStoreOK(t, err)
				if len(refs) != 1 || out.Header != "late quota" || out.MessageID != 101 {
					t.Fatalf("lost original or late edit: %+v, %+v", refs, out)
				}
				return
			}
			if len(refs) != 0 {
				t.Fatalf("stale body still searchable: %+v", refs)
			}
			if err := s.SetAssistantHeader(ctx, 1, "later quota"); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("stale body still editable: %v", err)
			}
			if _, err := s.NextAssistantHeader(); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("stale body replayed: %v", err)
			}
			if id, err := s.BeginPersonalEdit(ctx, 21, 7, 11, token); err != nil || id != 101 {
				t.Fatalf("repeat edit lost target: %d, %v", id, err)
			}
		})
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
