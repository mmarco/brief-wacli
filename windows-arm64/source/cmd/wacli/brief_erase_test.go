package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openclaw/wacli/internal/app"
	"github.com/openclaw/wacli/internal/briefops"
	"github.com/openclaw/wacli/internal/pathutil"
	"github.com/openclaw/wacli/internal/store"
	"github.com/openclaw/wacli/internal/wa"
	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/binary/proto"
	"go.mau.fi/whatsmeow/types"
)

const (
	eraseTestMarker  = "zqxbriefmarker"
	eraseTestAccount = "14155550001@s.whatsapp.net"
	eraseTestBinding = "store-epoch-1"
	eraseTestChatPN  = "14155550002@s.whatsapp.net"
	eraseTestChatLID = "99887766@lid"
	eraseTestMessage = "native-1"
)

// briefEraseRecordingWA is the fake WhatsApp client of the erase tests. Only
// the local identity lookups are implemented; every network method records a
// call (and any other method panics on the nil embedded client).
type briefEraseRecordingWA struct {
	app.WAClient
	network  int
	resolves int
}

func (f *briefEraseRecordingWA) ResolvePNToLID(_ context.Context, jid types.JID) types.JID {
	f.resolves++
	if jid.String() == eraseTestChatPN {
		return types.NewJID("99887766", types.HiddenUserServer)
	}
	return jid
}
func (f *briefEraseRecordingWA) ResolveLIDToPN(_ context.Context, jid types.JID) types.JID {
	f.resolves++
	if jid.String() == eraseTestChatLID {
		return types.NewJID("14155550002", types.DefaultUserServer)
	}
	return jid
}
func (f *briefEraseRecordingWA) Connect(context.Context, wa.ConnectOptions) error {
	f.network++
	return errors.New("network")
}
func (f *briefEraseRecordingWA) SendBriefMessage(context.Context, types.JID, *waProto.Message, types.MessageID) (whatsmeow.SendResponse, error) {
	f.network++
	return whatsmeow.SendResponse{}, errors.New("network")
}
func (f *briefEraseRecordingWA) Upload(context.Context, []byte, whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	f.network++
	return whatsmeow.UploadResponse{}, errors.New("network")
}
func (f *briefEraseRecordingWA) IsOnWhatsApp(context.Context, []string) ([]types.IsOnWhatsAppResponse, error) {
	f.network++
	return nil, errors.New("network")
}
func (f *briefEraseRecordingWA) RevokeMessage(context.Context, types.JID, types.MessageID) error {
	f.network++
	return errors.New("network")
}

type briefEraseFixture struct {
	dir   string
	media string
}

func eraseRequestJSON(messageID, binding string) string {
	b, _ := json.Marshal(briefEraseRequest{ProtocolVersion: 1, AccountJID: eraseTestAccount, StoreBinding: binding, ChatJID: eraseTestChatPN, MessageID: messageID})
	return string(b)
}

// newBriefEraseStore builds a linked store holding one sent message and every
// copy of it: a reply quoting it, a reaction to it, its media file, FTS rows,
// a settled Brief operation and whatsmeow's retry-buffer plaintext.
func newBriefEraseStore(t *testing.T) briefEraseFixture {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := db.UpsertChat(eraseTestChatPN, "dm", "Alice", now); err != nil {
		t.Fatal(err)
	}
	upserts := []store.UpsertMessageParams{
		{ChatJID: eraseTestChatPN, MsgID: eraseTestMessage, SenderJID: eraseTestAccount, FromMe: true, Timestamp: now, Text: "sent " + eraseTestMarker, DisplayText: "sent " + eraseTestMarker, MediaType: "image", MediaCaption: eraseTestMarker, MimeType: "image/jpeg", DirectPath: "/v/" + eraseTestMarker, MediaKey: []byte(eraseTestMarker)},
		{ChatJID: eraseTestChatPN, MsgID: "reply-1", SenderJID: eraseTestChatPN, Timestamp: now.Add(time.Minute), Text: "their reply", DisplayText: "> sent " + eraseTestMarker + "\ntheir reply", QuotedMsgID: eraseTestMessage, QuotedSenderJID: eraseTestAccount},
		{ChatJID: eraseTestChatPN, MsgID: "reaction-1", SenderJID: eraseTestChatPN, Timestamp: now.Add(2 * time.Minute), ReactionToID: eraseTestMessage, ReactionEmoji: "❤️", DisplayText: "Reacted ❤️ to sent " + eraseTestMarker},
	}
	for _, p := range upserts {
		if err := db.UpsertMessage(p); err != nil {
			t.Fatal(err)
		}
	}
	mediaDir := filepath.Join(dir, "media", pathutil.SanitizeSegment(eraseTestChatPN), pathutil.SanitizeSegment(eraseTestMessage), "image")
	if err := os.MkdirAll(mediaDir, 0o700); err != nil {
		t.Fatal(err)
	}
	mediaFile := filepath.Join(mediaDir, "photo.jpg")
	if err := os.WriteFile(mediaFile, []byte("jpeg "+eraseTestMarker), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkMediaDownloaded(eraseTestChatPN, eraseTestMessage, mediaFile, now); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	ledger, err := briefops.Open(filepath.Join(dir, "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	req := briefops.Request{ProtocolVersion: 1, OperationID: "op-1", AuthorizationID: "auth-1", AccountJID: eraseTestAccount, StoreBinding: eraseTestBinding, Kind: "text", TargetJID: eraseTestChatPN, Text: "sent " + eraseTestMarker}
	if _, err := ledger.Begin(req, eraseTestMessage); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Acknowledge("op-1", eraseTestMessage, []byte(`{"kind":"text","nativeId":"native-1","chatJid":"14155550002@s.whatsapp.net","wireMessage":{"conversation":"sent `+eraseTestMarker+`"}}`)); err != nil {
		t.Fatal(err)
	}
	ledger.Close()
	raw, err := sql.Open("sqlite3", filepath.Join(dir, "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE brief_operations SET upload_fact = ? WHERE operation_id = 'op-1'`, []byte(`{"mediaKey":"`+eraseTestMarker+`"}`)); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	session, err := sql.Open("sqlite3", filepath.Join(dir, "session.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	for _, stmt := range []string{
		`PRAGMA journal_mode=WAL`,
		`CREATE TABLE whatsmeow_device (jid TEXT PRIMARY KEY, lid TEXT)`,
		`CREATE TABLE whatsmeow_lid_map (lid TEXT PRIMARY KEY, pn TEXT UNIQUE NOT NULL)`,
		`CREATE TABLE whatsmeow_retry_buffer (our_jid TEXT NOT NULL, chat_jid TEXT NOT NULL, message_id TEXT NOT NULL, format TEXT NOT NULL, plaintext bytea NOT NULL, timestamp BIGINT NOT NULL, PRIMARY KEY (our_jid, chat_jid, message_id))`,
		`INSERT INTO whatsmeow_device VALUES ('14155550001:7@s.whatsapp.net', '99000001@lid')`,
		`INSERT INTO whatsmeow_lid_map VALUES ('99887766', '14155550002')`,
		// whatsmeow keys the buffer on the chat JID it sent to, here the LID form.
		`INSERT INTO whatsmeow_retry_buffer VALUES ('14155550001:7@s.whatsapp.net', '99887766@lid', 'native-1', 'wa', CAST('plain ` + eraseTestMarker + `' AS BLOB), 1)`,
		`INSERT INTO whatsmeow_retry_buffer VALUES ('14155550001:7@s.whatsapp.net', '99887766@lid', 'other-message', 'wa', CAST('kept' AS BLOB), 1)`,
	} {
		if _, err := session.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	return briefEraseFixture{dir: dir, media: mediaFile}
}

func runBriefEraseCLI(t *testing.T, dir, stdin string) (string, error) {
	t.Helper()
	cmd := newBriefCmd(&rootFlags{storeDir: dir, timeout: time.Minute})
	var out bytes.Buffer
	cmd.SetArgs([]string{"erase-message"})
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	err := cmd.Execute()
	return out.String(), err
}

func assertNoEraseMarker(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{"wacli.db", "wacli.db-wal", "session.db", "session.db-wal"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(eraseTestMarker)) {
			t.Fatalf("marker remains in %s", name)
		}
	}
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if data, _ := os.ReadFile(path); bytes.Contains(data, []byte(eraseTestMarker)) {
				t.Fatalf("marker remains in %s", path)
			}
		}
		return nil
	})
}

func TestBriefEraseMessageUsesNoNetworkAndRemovesEveryHolder(t *testing.T) {
	f := newBriefEraseStore(t)
	db, err := store.Open(filepath.Join(f.dir, "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	fake := &briefEraseRecordingWA{}
	req := briefEraseRequest{ProtocolVersion: 1, AccountJID: eraseTestAccount, StoreBinding: eraseTestBinding, ChatJID: eraseTestChatPN, MessageID: eraseTestMessage}
	env := briefEraseEnv{storeDir: f.dir, db: db, linkedJID: eraseTestAccount, resolver: fake}
	result, err := runBriefErase(context.Background(), env, req)
	if err != nil {
		t.Fatal(err)
	}
	if result != (briefEraseResult{Erased: true, Remaining: 0, Checkpoint: "truncated"}) {
		t.Fatalf("result = %+v", result)
	}
	if fake.network != 0 || fake.resolves == 0 {
		t.Fatalf("network calls = %d, local resolves = %d", fake.network, fake.resolves)
	}
	for _, chat := range []string{eraseTestChatPN, eraseTestChatLID} {
		var reason string
		raw, err := sql.Open("sqlite3", filepath.Join(f.dir, "wacli.db"))
		if err != nil {
			t.Fatal(err)
		}
		err = raw.QueryRow(`SELECT deletion_reason FROM message_payload_purges WHERE chat_jid = ? AND msg_id = ?`, chat, eraseTestMessage).Scan(&reason)
		raw.Close()
		if err != nil || reason != store.MessageDeletionReasonBriefLocalErase {
			t.Fatalf("suppression %s = %q, %v", chat, reason, err)
		}
	}
	for id, want := range map[string]string{"reply-1": "> message\ntheir reply", "reaction-1": "Reacted ❤️ to message"} {
		msg, err := db.GetMessage(eraseTestChatPN, id)
		if err != nil || msg.DisplayText != want {
			t.Fatalf("%s = %q, %v", id, msg.DisplayText, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(f.dir, "media", pathutil.SanitizeSegment(eraseTestChatPN))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("media directory kept: %v", err)
	}
	ledger, err := briefops.OpenReadOnly(filepath.Join(f.dir, "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	status, err := ledger.StatusBound("op-1", eraseTestAccount, eraseTestBinding)
	ledger.Close()
	if err != nil || status.State != "acknowledged" || status.NativeID != eraseTestMessage || strings.Contains(string(status.Envelope), "wireMessage") {
		t.Fatalf("operation = %+v, %v", status, err)
	}
	session, err := sql.Open("sqlite3", filepath.Join(f.dir, "session.db"))
	if err != nil {
		t.Fatal(err)
	}
	var retry, kept int
	if err := session.QueryRow(`SELECT count(*) FROM whatsmeow_retry_buffer WHERE message_id = ?`, eraseTestMessage).Scan(&retry); err != nil {
		t.Fatal(err)
	}
	if err := session.QueryRow(`SELECT count(*) FROM whatsmeow_retry_buffer WHERE message_id = 'other-message'`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	session.Close()
	if retry != 0 || kept != 1 {
		t.Fatalf("retry rows erased=%d other=%d", retry, kept)
	}
	again, err := runBriefErase(context.Background(), env, req)
	if err != nil || again.Erased || again.Remaining != 0 {
		t.Fatalf("second erase = %+v, %v", again, err)
	}
	if fake.network != 0 {
		t.Fatalf("network calls = %d", fake.network)
	}
}

func TestBriefEraseMessageCLIPrintsOneLineAndLeavesNoMarkerBytes(t *testing.T) {
	f := newBriefEraseStore(t)
	out, err := runBriefEraseCLI(t, f.dir, eraseRequestJSON(eraseTestMessage, eraseTestBinding))
	if err != nil {
		t.Fatal(err)
	}
	if out != "{\"erased\":true,\"remaining\":0,\"checkpoint\":\"truncated\"}\n" {
		t.Fatalf("output = %q", out)
	}
	assertNoEraseMarker(t, f.dir)
	out, err = runBriefEraseCLI(t, f.dir, eraseRequestJSON(eraseTestMessage, eraseTestBinding))
	if err != nil || out != "{\"erased\":false,\"remaining\":0,\"checkpoint\":\"truncated\"}\n" {
		t.Fatalf("second output = %q, %v", out, err)
	}
	out, err = runBriefEraseCLI(t, f.dir, eraseRequestJSON("never-stored", eraseTestBinding))
	if err != nil || out != "{\"erased\":false,\"remaining\":0,\"checkpoint\":\"truncated\"}\n" {
		t.Fatalf("absent output = %q, %v", out, err)
	}
	db, err := store.Open(filepath.Join(f.dir, "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, chat := range []string{eraseTestChatPN, eraseTestChatLID} {
		if err := db.UpsertMessage(store.UpsertMessageParams{ChatJID: chat, MsgID: "never-stored", Timestamp: time.Now(), Text: "history"}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.GetMessage(chat, "never-stored"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("absent erased message stored under %s: %v", chat, err)
		}
	}
}

func TestBriefEraseMessageRefusals(t *testing.T) {
	f := newBriefEraseStore(t)
	if _, err := runBriefEraseCLI(t, f.dir, eraseRequestJSON(eraseTestMessage, "other-binding")); err == nil || err.Error() != "store-binding-mismatch" {
		t.Fatalf("wrong binding err = %v", err)
	}
	wrongAccount := strings.Replace(eraseRequestJSON(eraseTestMessage, eraseTestBinding), eraseTestAccount, "14155559999@s.whatsapp.net", 1)
	if _, err := runBriefEraseCLI(t, f.dir, wrongAccount); err == nil || err.Error() != "store-binding-mismatch" {
		t.Fatalf("wrong account err = %v", err)
	}
	if _, err := runBriefEraseCLI(t, f.dir, strings.Replace(eraseRequestJSON(eraseTestMessage, eraseTestBinding), "}", `,"extra":1}`, 1)); err == nil || err.Error() != "brief-operation-failed" {
		t.Fatalf("unknown field err = %v", err)
	}
	raw, err := sql.Open("sqlite3", filepath.Join(f.dir, "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for _, state := range []string{"started", "uploading"} {
		if _, err := raw.Exec(`UPDATE brief_operations SET state = ? WHERE operation_id = 'op-1'`, state); err != nil {
			t.Fatal(err)
		}
		if _, err := runBriefEraseCLI(t, f.dir, eraseRequestJSON(eraseTestMessage, eraseTestBinding)); err == nil || err.Error() != "send-unsettled" {
			t.Fatalf("%s err = %v", state, err)
		}
	}
	var text string
	if err := raw.QueryRow(`SELECT text FROM messages WHERE msg_id = ?`, eraseTestMessage).Scan(&text); err != nil || !strings.Contains(text, eraseTestMarker) {
		t.Fatalf("refused erase changed the message: %q, %v", text, err)
	}
	if _, err := os.Stat(f.media); err != nil {
		t.Fatalf("refused erase removed media: %v", err)
	}
}

func TestBriefEraseMessageRefusesSymlinkedMedia(t *testing.T) {
	f := newBriefEraseStore(t)
	outside := filepath.Join(t.TempDir(), "outside.jpg")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(filepath.Dir(f.media), "linked.jpg")
	if err := createBriefEraseLink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, err := runBriefEraseCLI(t, f.dir, eraseRequestJSON(eraseTestMessage, eraseTestBinding)); err == nil {
		t.Fatal("erase succeeded with a symlink left in the message's media directory")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("symlink target touched: %v", err)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("symlink removed: %v", err)
	}
}
