package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const eraseMarker = "zqxerasemarker"

type eraseFixture struct {
	db   *DB
	pn   string
	lid  string
	msg  string
	path string
}

func newEraseFixture(t *testing.T) eraseFixture {
	t.Helper()
	db := openTestDB(t)
	f := eraseFixture{db: db, pn: "14155550002@s.whatsapp.net", lid: "99887766@lid", msg: "mid"}
	now := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, chat := range []string{f.pn, f.lid} {
		if err := db.UpsertChat(chat, "dm", "Alice", now); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.UpsertMessage(UpsertMessageParams{
		ChatJID: f.pn, ChatName: "Alice", MsgID: f.msg, SenderJID: f.pn, SenderName: "Alice", Timestamp: now,
		Text: "secret " + eraseMarker, DisplayText: "secret " + eraseMarker,
		MediaType: "image", MediaCaption: "caption " + eraseMarker, Filename: eraseMarker + ".jpg", MimeType: "image/jpeg",
		DirectPath: "/v/t62/" + eraseMarker, MediaKey: []byte(eraseMarker), FileSHA256: []byte{1}, FileEncSHA256: []byte{2}, FileLength: 9,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertMessage(UpsertMessageParams{
		ChatJID: f.pn, MsgID: "reply", SenderJID: f.pn, Timestamp: now.Add(time.Minute), Text: "my own reply",
		DisplayText: "> secret " + eraseMarker + "\nsecond quoted line " + eraseMarker + "\nmy own reply", QuotedMsgID: f.msg, QuotedSenderJID: f.pn,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertMessage(UpsertMessageParams{
		ChatJID: f.pn, MsgID: "media-reply", SenderJID: f.pn, Timestamp: now.Add(2 * time.Minute), MediaType: "video",
		DisplayText: "> secret " + eraseMarker + "\nSent video", QuotedMsgID: f.msg,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertMessage(UpsertMessageParams{
		ChatJID: f.pn, MsgID: "reaction", SenderJID: f.pn, Timestamp: now.Add(3 * time.Minute),
		ReactionToID: f.msg, ReactionEmoji: "👍", DisplayText: "Reacted 👍 to secret " + eraseMarker,
	}); err != nil {
		t.Fatal(err)
	}
	f.path = filepath.Join(t.TempDir(), "media", "file.jpg")
	if err := db.MarkMediaDownloaded(f.pn, f.msg, f.path, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`INSERT INTO message_local_media_aliases(chat_jid, msg_id, local_path, downloaded_at) VALUES(?, ?, ?, ?)`, f.pn, f.msg, f.path+".alias", now.Unix()); err != nil {
		t.Fatal(err)
	}
	if err := db.SetStarred(SetStarredParams{ChatJID: f.pn, MsgID: f.msg, Starred: true, StarredAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertMessageLocation(MessageLocation{ChatJID: f.pn, MsgID: f.msg, Latitude: 1, Longitude: 2, Name: eraseMarker}); err != nil {
		t.Fatal(err)
	}
	// The same message under the chat's LID form, as an unmapped LID chat would store it.
	if err := db.UpsertMessage(UpsertMessageParams{ChatJID: f.lid, MsgID: f.msg, Timestamp: now, Text: "alias " + eraseMarker}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f eraseFixture) erase(t *testing.T, hook func(*sql.Tx) error) LocalEraseResult {
	t.Helper()
	res, err := f.db.EraseMessageLocally(context.Background(), LocalEraseParams{ChatJIDs: []string{f.pn, f.lid}, MsgID: f.msg, InTx: hook})
	if err != nil {
		t.Fatalf("EraseMessageLocally: %v", err)
	}
	return res
}

func TestEraseMessageLocallyRemovesMessageAndDerivedCopies(t *testing.T) {
	f := newEraseFixture(t)
	hookRan := false
	res := f.erase(t, func(tx *sql.Tx) error {
		hookRan = true
		return nil
	})
	if !hookRan || !res.Erased {
		t.Fatalf("result=%+v hook=%v", res, hookRan)
	}
	if len(res.MediaPaths) != 2 || res.MediaPaths[0] != f.path || res.MediaPaths[1] != f.path+".alias" {
		t.Fatalf("media paths = %#v", res.MediaPaths)
	}
	for _, chat := range []string{f.pn, f.lid} {
		msg, err := f.db.GetMessage(chat, f.msg)
		if err != nil {
			t.Fatal(err)
		}
		if msg.PayloadPurgedAt == nil || msg.DeletedAt == nil || msg.DeletionReason != MessageDeletionReasonBriefLocalErase || msg.Revoked {
			t.Fatalf("tombstone = %+v", msg)
		}
		if msg.Text != "" || msg.DisplayText != "" || msg.MediaCaption != "" || msg.Filename != "" || msg.LocalPath != "" || msg.DirectPath != "" {
			t.Fatalf("payload kept: %+v", msg)
		}
		var reason string
		if err := f.db.sql.QueryRow(`SELECT deletion_reason FROM message_payload_purges WHERE chat_jid = ? AND msg_id = ?`, chat, f.msg).Scan(&reason); err != nil || reason != MessageDeletionReasonBriefLocalErase {
			t.Fatalf("ledger %s = %q, %v", chat, reason, err)
		}
	}
	for _, q := range []string{
		`SELECT count(*) FROM starred WHERE msg_id = 'mid'`,
		`SELECT count(*) FROM message_local_media_aliases WHERE msg_id = 'mid'`,
		`SELECT count(*) FROM message_locations WHERE msg_id = 'mid'`,
		`SELECT count(*) FROM messages WHERE instr(COALESCE(text,'') || COALESCE(display_text,'') || COALESCE(media_caption,'') || COALESCE(filename,'') || COALESCE(direct_path,''), 'zqxerasemarker') > 0`,
	} {
		if n := countRows(t, f.db.sql, q); n != 0 {
			t.Fatalf("%s = %d", q, n)
		}
	}
	for id, want := range map[string]string{
		"reply":       "> message\nmy own reply",
		"media-reply": "> message\nSent video",
		"reaction":    "Reacted 👍 to message",
	} {
		msg, err := f.db.GetMessage(f.pn, id)
		if err != nil {
			t.Fatal(err)
		}
		if msg.DisplayText != want || msg.PayloadPurgedAt != nil {
			t.Fatalf("%s display = %q (%+v)", id, msg.DisplayText, msg)
		}
	}
	reply, _ := f.db.GetMessage(f.pn, "reply")
	if reply.Text != "my own reply" || reply.QuotedMsgID != f.msg {
		t.Fatalf("reply own content changed: %+v", reply)
	}
	if n, err := f.db.LocalEraseHolders(context.Background(), []string{f.pn, f.lid}, f.msg, nil); err != nil || n != 0 {
		t.Fatalf("holders = %d, %v", n, err)
	}
	again := f.erase(t, nil)
	if again.Erased {
		t.Fatalf("second erase = %+v", again)
	}
	if n, err := f.db.LocalEraseHolders(context.Background(), []string{f.pn, f.lid}, f.msg, nil); err != nil || n != 0 {
		t.Fatalf("holders after second erase = %d, %v", n, err)
	}
}

func TestEraseMessageLocallySuppressesLaterImports(t *testing.T) {
	f := newEraseFixture(t)
	f.erase(t, nil)
	later := time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)
	for _, chat := range []string{f.pn, f.lid} {
		if err := f.db.UpsertMessage(UpsertMessageParams{ChatJID: chat, MsgID: f.msg, Timestamp: later, Text: "restored " + eraseMarker, MediaType: "image", DirectPath: "/again", MediaKey: []byte{9}}); err != nil {
			t.Fatal(err)
		}
		msg, err := f.db.GetMessage(chat, f.msg)
		if err != nil {
			t.Fatal(err)
		}
		if msg.Text != "" || msg.DirectPath != "" || msg.PayloadPurgedAt == nil {
			t.Fatalf("import restored %s: %+v", chat, msg)
		}
	}
	if n, err := f.db.LocalEraseHolders(context.Background(), []string{f.pn, f.lid}, f.msg, nil); err != nil || n != 0 {
		t.Fatalf("holders = %d, %v", n, err)
	}
}

func TestEraseMessageLocallySuppressesAbsentMessage(t *testing.T) {
	db := openTestDB(t)
	keys := []string{"14155550003@s.whatsapp.net", "55443322@lid"}
	res, err := db.EraseMessageLocally(context.Background(), LocalEraseParams{ChatJIDs: keys, MsgID: "absent"})
	if err != nil || res.Erased || len(res.MediaPaths) != 0 {
		t.Fatalf("absent erase = %+v, %v", res, err)
	}
	for _, chat := range keys {
		var reason string
		if err := db.sql.QueryRow(`SELECT deletion_reason FROM message_payload_purges WHERE chat_jid = ? AND msg_id = 'absent'`, chat).Scan(&reason); err != nil || reason != MessageDeletionReasonBriefLocalErase {
			t.Fatalf("ledger %s = %q, %v", chat, reason, err)
		}
		if err := db.UpsertMessage(UpsertMessageParams{ChatJID: chat, MsgID: "absent", Timestamp: time.Now(), Text: "history " + eraseMarker}); err != nil {
			t.Fatal(err)
		}
	}
	if n := countRows(t, db.sql, `SELECT count(*) FROM messages WHERE msg_id = 'absent'`); n != 0 {
		t.Fatalf("history stored an erased absent message: %d", n)
	}
}

func TestEraseMessageLocallyKeepsWhatsAppDeletionEvidence(t *testing.T) {
	db := openTestDB(t)
	chat := "14155550004@s.whatsapp.net"
	if err := db.UpsertChat(chat, "dm", "Bob", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertMessage(UpsertMessageParams{ChatJID: chat, MsgID: "rev", Timestamp: time.Now(), Text: "revoked " + eraseMarker}); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkMessageRevoked(chat, "rev"); err != nil {
		t.Fatal(err)
	}
	res, err := db.EraseMessageLocally(context.Background(), LocalEraseParams{ChatJIDs: []string{chat}, MsgID: "rev"})
	if err != nil || !res.Erased {
		t.Fatalf("erase = %+v, %v", res, err)
	}
	msg, err := db.GetMessage(chat, "rev")
	if err != nil || msg.DeletionReason != MessageDeletionReasonWhatsAppRevoke || msg.Text != "" || msg.PayloadPurgedAt == nil {
		t.Fatalf("revoked tombstone = %+v, %v", msg, err)
	}
}

func TestEraseMessageLocallyRollsBackWhenHookRefuses(t *testing.T) {
	f := newEraseFixture(t)
	refusal := errors.New("refused")
	_, err := f.db.EraseMessageLocally(context.Background(), LocalEraseParams{ChatJIDs: []string{f.pn, f.lid}, MsgID: f.msg, InTx: func(*sql.Tx) error { return refusal }})
	if !errors.Is(err, refusal) {
		t.Fatalf("err = %v", err)
	}
	msg, err := f.db.GetMessage(f.pn, f.msg)
	if err != nil || msg.Text == "" || msg.DeletedAt != nil {
		t.Fatalf("refused erase changed the message: %+v, %v", msg, err)
	}
	if n := countRows(t, f.db.sql, `SELECT count(*) FROM message_payload_purges`); n != 0 {
		t.Fatalf("refused erase wrote %d ledger rows", n)
	}
	if n, err := f.db.LocalEraseHolders(context.Background(), []string{f.pn, f.lid}, f.msg, nil); err != nil || n == 0 {
		t.Fatalf("holders after refusal = %d, %v", n, err)
	}
}

func TestEraseMessageLocallyLeavesNoMarkerBytesAfterCheckpoint(t *testing.T) {
	f := newEraseFixture(t)
	f.erase(t, nil)
	busy, err := f.db.CheckpointTruncate(context.Background())
	if err != nil || busy {
		t.Fatalf("checkpoint busy=%v err=%v", busy, err)
	}
	for _, suffix := range []string{"", "-wal"} {
		data, err := os.ReadFile(f.db.path + suffix)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(eraseMarker)) {
			t.Fatalf("marker remains in wacli.db%s", suffix)
		}
	}
}

func TestSetStarredSkipsPurgedMessage(t *testing.T) {
	f := newEraseFixture(t)
	f.erase(t, nil)
	if err := f.db.SetStarred(SetStarredParams{ChatJID: f.pn, MsgID: f.msg, Starred: true, StarredAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, f.db.sql, `SELECT count(*) FROM starred WHERE msg_id = ?`, f.msg); n != 0 {
		t.Fatalf("star re-added to erased message: %d", n)
	}
}

func TestMarkMediaDownloadedSkipsPurgedMessage(t *testing.T) {
	f := newEraseFixture(t)
	f.erase(t, nil)
	if err := f.db.MarkMediaDownloaded(f.pn, f.msg, f.path, time.Now()); err != nil {
		t.Fatal(err)
	}
	paths, err := f.db.MessageLocalMediaPaths(f.pn, f.msg)
	if err != nil || len(paths) != 0 {
		t.Fatalf("download recorded on erased message: %v, %v", paths, err)
	}
}
