//go:build sqlite_fts5

package store

import (
	"context"
	"testing"
)

func TestEraseMessageLocallyRemovesEverySearchEntry(t *testing.T) {
	f := newEraseFixture(t)
	if !f.db.HasFTS() {
		t.Fatal("expected FTS in sqlite_fts5 build")
	}
	if n := countRows(t, f.db.sql, `SELECT count(*) FROM messages_fts WHERE messages_fts MATCH ?`, eraseMarker); n == 0 {
		t.Fatal("fixture has no search entry for the marker")
	}
	f.erase(t, nil)
	if n := countRows(t, f.db.sql, `SELECT count(*) FROM messages_fts WHERE messages_fts MATCH ?`, eraseMarker); n != 0 {
		t.Fatalf("search entries for erased text = %d", n)
	}
	if n := countRows(t, f.db.sql, `SELECT count(*) FROM messages_fts WHERE rowid IN (SELECT rowid FROM messages WHERE msg_id = ?)`, f.msg); n != 0 {
		t.Fatalf("search rows of erased message = %d", n)
	}
	ms, err := f.db.SearchMessages(SearchMessagesParams{Query: "reply", Limit: 10})
	if err != nil || len(ms) != 1 || ms[0].MsgID != "reply" {
		t.Fatalf("reply no longer searchable by its own text: %+v, %v", ms, err)
	}
	if n, err := f.db.LocalEraseHolders(context.Background(), []string{f.pn, f.lid}, f.msg, nil); err != nil || n != 0 {
		t.Fatalf("holders = %d, %v", n, err)
	}
}
