package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openclaw/wacli/internal/app"
	"github.com/openclaw/wacli/internal/briefops"
	"github.com/openclaw/wacli/internal/store"
	"github.com/openclaw/wacli/internal/wa"
	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/binary/proto"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

const (
	reactOwnJID   = "14155550001@s.whatsapp.net"
	reactOwnLID   = "99887766@lid"
	reactPeerJID  = "14155550002@s.whatsapp.net"
	reactGroupJID = "120363000000000001@g.us"
)

var reactAckTime = time.Date(2026, 11, 18, 9, 30, 0, 0, time.UTC)

type reactionBuild struct {
	chat, sender types.JID
	id           types.MessageID
	emoji        string
}

// briefReactionWA is a synthetic WhatsApp client. Every method it does not
// define panics through the nil embedded interface, so a test fails if the
// reaction path reaches the legacy send, presence or any other call.
type briefReactionWA struct {
	app.WAClient
	next     int
	builds   []reactionBuild
	sends    int
	sendErr  error
	presence int
}

func (f *briefReactionWA) LinkedJID() string { return reactOwnJID }
func (f *briefReactionWA) LinkedLID() string { return reactOwnLID }
func (f *briefReactionWA) ReserveBriefMessageID() types.MessageID {
	f.next++
	return types.MessageID(fmt.Sprintf("r-%d", f.next))
}
func (f *briefReactionWA) BuildBriefReaction(chat, sender types.JID, id types.MessageID, emoji string) *waProto.Message {
	f.builds = append(f.builds, reactionBuild{chat: chat, sender: sender, id: id, emoji: emoji})
	return &waProto.Message{ReactionMessage: &waProto.ReactionMessage{Key: &waProto.MessageKey{ID: proto.String(string(id)), RemoteJID: proto.String(chat.String())}, Text: proto.String(emoji)}}
}
func (f *briefReactionWA) SendBriefMessage(_ context.Context, to types.JID, msg *waProto.Message, id types.MessageID) (whatsmeow.SendResponse, error) {
	f.sends++
	if f.sendErr != nil {
		return whatsmeow.SendResponse{}, f.sendErr
	}
	if msg.GetReactionMessage() == nil {
		return whatsmeow.SendResponse{}, errors.New("not a reaction")
	}
	return whatsmeow.SendResponse{ID: id, Chat: to, Sender: types.NewJID("14155550001", types.DefaultUserServer), Timestamp: reactAckTime}, nil
}
func (f *briefReactionWA) SendPresence(context.Context, types.Presence) error {
	f.presence++
	return nil
}
func (f *briefReactionWA) SendChatPresence(context.Context, types.JID, types.ChatPresence, types.ChatPresenceMedia) error {
	f.presence++
	return nil
}

type reactionFixture struct {
	dir    string
	path   string
	mirror *store.DB
	ledger *briefops.Ledger
	wa     *briefReactionWA
}

func newReactionFixture(t *testing.T) *reactionFixture {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "wacli.db")
	mirror, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mirror.Close() })
	earlier := reactAckTime.Add(-time.Hour)
	for _, chat := range []struct{ jid, kind, name string }{{reactPeerJID, "dm", "Ana"}, {reactGroupJID, "group", "Planning"}} {
		if err := mirror.UpsertChat(chat.jid, chat.kind, chat.name, earlier); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range []store.UpsertMessageParams{
		{ChatJID: reactPeerJID, MsgID: "dm-in", SenderJID: reactPeerJID, SenderName: "Ana", Timestamp: earlier, Text: "lunch?", DisplayText: "lunch?"},
		{ChatJID: reactPeerJID, MsgID: "dm-own", SenderJID: reactOwnJID, SenderName: "me", FromMe: true, Timestamp: earlier, Text: "sure", DisplayText: "sure"},
		{ChatJID: reactGroupJID, MsgID: "grp-in", SenderJID: reactPeerJID, SenderName: "Ana", Timestamp: earlier, Text: "agenda", DisplayText: "agenda"},
		{ChatJID: reactGroupJID, MsgID: "grp-own", SenderJID: reactOwnJID, SenderName: "me", FromMe: true, Timestamp: earlier, Text: "notes", DisplayText: "notes"},
		{ChatJID: reactGroupJID, MsgID: "grp-revoked", SenderJID: reactPeerJID, Timestamp: earlier, Revoked: true},
		{ChatJID: reactPeerJID, MsgID: "dm-react", SenderJID: reactPeerJID, Timestamp: earlier, ReactionToID: "dm-own", ReactionEmoji: "👍", DisplayText: "Reacted 👍 to sure"},
	} {
		if err := mirror.UpsertMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	ledger, err := briefops.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ledger.Close() })
	return &reactionFixture{dir: dir, path: path, mirror: mirror, ledger: ledger, wa: &briefReactionWA{}}
}

func reactionRequest(op, chat, messageID string, sender *string, emoji string) briefops.Request {
	return briefops.Request{ProtocolVersion: 1, OperationID: op, AuthorizationID: "auth-" + op, AccountJID: reactOwnJID, StoreBinding: "store-1", Kind: "reaction", TargetJID: chat, Reaction: &briefops.Reaction{MessageID: messageID, SenderJID: sender, Emoji: &emoji}}
}

func ptr(s string) *string { return &s }

type reactionEnvelope struct {
	Kind     string `json:"kind"`
	NativeID string `json:"nativeId"`
	ChatJID  string `json:"chatJid"`
	Stored   bool   `json:"stored"`
	Reaction struct {
		TargetMessageID string  `json:"targetMessageId"`
		SenderJID       *string `json:"senderJid"`
		Emoji           string  `json:"emoji"`
	} `json:"reaction"`
}

func (fx *reactionFixture) execute(t *testing.T, req briefops.Request) (briefops.Result, error) {
	t.Helper()
	wire, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeBriefRequest(bytes.NewReader(wire))
	if err != nil {
		return briefops.Result{}, err
	}
	var out bytes.Buffer
	if err := briefExecuteWithProvider(context.Background(), fx.ledger, decoded, &briefProvider{wa: fx.wa, db: fx.mirror}, &out); err != nil {
		return briefops.Result{}, err
	}
	var result briefops.Result
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result, nil
}

func (fx *reactionFixture) latestOwnReaction(t *testing.T, chat, target string) (emoji string, rows int) {
	t.Helper()
	db, err := sql.Open("sqlite3", fx.path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow(`SELECT count(*) FROM messages WHERE chat_jid=? AND reaction_to_id=? AND from_me=1`, chat, target).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	err = db.QueryRow(`SELECT COALESCE(reaction_emoji,'') FROM messages WHERE chat_jid=? AND reaction_to_id=? AND from_me=1 ORDER BY ts DESC, rowid DESC LIMIT 1`, chat, target).Scan(&emoji)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	return emoji, rows
}

func decodeReactionEnvelope(t *testing.T, raw json.RawMessage) reactionEnvelope {
	t.Helper()
	var env reactionEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("envelope %s: %v", raw, err)
	}
	return env
}

func TestBriefReactionAddReplaceRemoveWritesOwnRowsWithoutPresence(t *testing.T) {
	fx := newReactionFixture(t)
	added, err := fx.execute(t, reactionRequest("op-1", reactPeerJID, "dm-in", nil, "👍"))
	if err != nil {
		t.Fatal(err)
	}
	if added.State != "acknowledged" || added.NativeID != "r-1" {
		t.Fatalf("add=%+v", added)
	}
	env := decodeReactionEnvelope(t, added.Envelope)
	if env.Kind != "reaction" || env.NativeID != "r-1" || env.ChatJID != reactPeerJID || !env.Stored || env.Reaction.TargetMessageID != "dm-in" || env.Reaction.Emoji != "👍" || env.Reaction.SenderJID != nil {
		t.Fatalf("envelope=%+v", env)
	}
	// A direct message from the peer is keyed with the peer as sender, so
	// WhatsApp does not read it as the user's own message.
	if len(fx.wa.builds) != 1 || fx.wa.builds[0].sender.String() != reactPeerJID || fx.wa.builds[0].chat.String() != reactPeerJID || fx.wa.builds[0].id != "dm-in" || fx.wa.builds[0].emoji != "👍" {
		t.Fatalf("build=%+v", fx.wa.builds)
	}
	row, err := fx.mirror.GetMessage(reactPeerJID, "r-1")
	if err != nil {
		t.Fatal(err)
	}
	if !row.FromMe || row.ReactionToID != "dm-in" || row.ReactionEmoji != "👍" || row.SenderJID != reactOwnJID || row.SenderName != "me" || !row.Timestamp.Equal(reactAckTime) || row.DisplayText != "Reacted 👍 to lunch?" {
		t.Fatalf("own reaction row=%+v", row)
	}
	if chat, err := fx.mirror.GetChat(reactPeerJID); err != nil || chat.Name != "Ana" || !chat.LastMessageTS.Equal(reactAckTime) {
		t.Fatalf("chat=%+v err=%v", chat, err)
	}

	if _, err := fx.execute(t, reactionRequest("op-2", reactPeerJID, "dm-in", nil, "😂")); err != nil {
		t.Fatal(err)
	}
	if emoji, rows := fx.latestOwnReaction(t, reactPeerJID, "dm-in"); emoji != "😂" || rows != 2 {
		t.Fatalf("after replace latest=%q rows=%d", emoji, rows)
	}

	removed, err := fx.execute(t, reactionRequest("op-3", reactPeerJID, "dm-in", nil, ""))
	if err != nil {
		t.Fatal(err)
	}
	if env := decodeReactionEnvelope(t, removed.Envelope); removed.State != "acknowledged" || env.Reaction.Emoji != "" {
		t.Fatalf("remove=%+v env=%+v", removed, env)
	}
	if emoji, rows := fx.latestOwnReaction(t, reactPeerJID, "dm-in"); emoji != "" || rows != 3 {
		t.Fatalf("after remove latest=%q rows=%d", emoji, rows)
	}
	if row, err := fx.mirror.GetMessage(reactPeerJID, "r-3"); err != nil || row.DisplayText != "Reacted to lunch?" {
		t.Fatalf("removal row=%+v err=%v", row, err)
	}
	if fx.wa.sends != 3 || fx.wa.presence != 0 {
		t.Fatalf("sends=%d presence=%d", fx.wa.sends, fx.wa.presence)
	}
}

func TestBriefReactionOnOwnDirectMessageUsesOwnKey(t *testing.T) {
	fx := newReactionFixture(t)
	result, err := fx.execute(t, reactionRequest("op-own", reactPeerJID, "dm-own", nil, "❤️"))
	if err != nil || result.State != "acknowledged" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if len(fx.wa.builds) != 1 || !fx.wa.builds[0].sender.IsEmpty() {
		t.Fatalf("own message must keep the own key: %+v", fx.wa.builds)
	}
}

func TestBriefGroupReactionNamesHeldSender(t *testing.T) {
	fx := newReactionFixture(t)
	peer, err := fx.execute(t, reactionRequest("op-g1", reactGroupJID, "grp-in", ptr(reactPeerJID), "🔥"))
	if err != nil || peer.State != "acknowledged" {
		t.Fatalf("peer=%+v err=%v", peer, err)
	}
	if env := decodeReactionEnvelope(t, peer.Envelope); env.Reaction.SenderJID == nil || *env.Reaction.SenderJID != reactPeerJID {
		t.Fatalf("envelope=%+v", env)
	}
	own, err := fx.execute(t, reactionRequest("op-g2", reactGroupJID, "grp-own", ptr(reactOwnJID), "👍"))
	if err != nil || own.State != "acknowledged" {
		t.Fatalf("own=%+v err=%v", own, err)
	}
	if len(fx.wa.builds) != 2 || fx.wa.builds[0].sender.String() != reactPeerJID || fx.wa.builds[1].sender.String() != reactOwnJID {
		t.Fatalf("builds=%+v", fx.wa.builds)
	}
	if emoji, rows := fx.latestOwnReaction(t, reactGroupJID, "grp-in"); emoji != "🔥" || rows != 1 {
		t.Fatalf("group own row latest=%q rows=%d", emoji, rows)
	}
}

func TestBriefReactionTargetMustBeHeldLiveAndMatchSender(t *testing.T) {
	fx := newReactionFixture(t)
	for i, req := range []briefops.Request{
		reactionRequest("bad-sender", reactGroupJID, "grp-in", ptr("14155550009@s.whatsapp.net"), "👍"),
		reactionRequest("own-claimed-by-peer", reactGroupJID, "grp-own", ptr(reactPeerJID), "👍"),
		reactionRequest("revoked", reactGroupJID, "grp-revoked", ptr(reactPeerJID), "👍"),
		reactionRequest("missing", reactPeerJID, "not-held", nil, "👍"),
		reactionRequest("reaction-row", reactPeerJID, "dm-react", nil, "👍"),
		reactionRequest("wrong-chat", reactPeerJID, "grp-in", nil, "👍"),
	} {
		result, err := fx.execute(t, req)
		if err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		if result.State != "failed-before-dispatch" || result.Reason != "target-unavailable" {
			t.Fatalf("%s: %+v", req.OperationID, result)
		}
	}
	if fx.wa.sends != 0 || len(fx.wa.builds) != 0 {
		t.Fatalf("refused targets reached WhatsApp: sends=%d builds=%d", fx.wa.sends, len(fx.wa.builds))
	}
}

func TestBriefReactionRefusesForeignFieldsAndSenderRuleBeforeLedger(t *testing.T) {
	fx := newReactionFixture(t)
	valid, err := json.Marshal(reactionRequest("op-wire", reactPeerJID, "dm-in", nil, "👍"))
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct{ old, replacement string }{
		{`"kind":"reaction"`, `"kind":"reaction","text":"hello"`},
		{`"kind":"reaction"`, `"kind":"reaction","mentions":["14155550002@s.whatsapp.net"]`},
		{`"kind":"reaction"`, `"kind":"reaction","quote":{"messageId":"dm-in","senderJid":"14155550002@s.whatsapp.net","chatJid":"14155550002@s.whatsapp.net"}`},
		{`"kind":"reaction"`, `"kind":"reaction","group":{"name":"x","members":["1@s.whatsapp.net"]}`},
		{`"emoji":"👍"`, `"emoji":"👍","extra":true`},
		{`"senderJid":null`, `"senderJid":"14155550002@s.whatsapp.net"`},
		{`,"emoji":"👍"`, ``},
		{`"targetJid":"14155550002@s.whatsapp.net"`, `"targetJid":"120363000000000001@g.us"`},
	} {
		wire := strings.Replace(string(valid), change.old, change.replacement, 1)
		if wire == string(valid) {
			t.Fatalf("wire fixture lacked %s", change.old)
		}
		req, err := decodeBriefRequest(strings.NewReader(wire))
		if err == nil {
			var out bytes.Buffer
			err = briefExecuteWithProvider(context.Background(), fx.ledger, req, &briefProvider{wa: fx.wa, db: fx.mirror}, &out)
		}
		if err == nil {
			t.Fatalf("invalid reaction accepted: %s", wire)
		}
	}
	if _, err := fx.ledger.Status("op-wire"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("refused request was recorded: %v", err)
	}
	if fx.wa.sends != 0 || len(fx.wa.builds) != 0 {
		t.Fatalf("sends=%d builds=%d", fx.wa.sends, len(fx.wa.builds))
	}
}

func TestBriefReactionDigestMismatchAndReplayedAuthorizationNeverDispatch(t *testing.T) {
	fx := newReactionFixture(t)
	req := reactionRequest("op-d", reactPeerJID, "dm-in", nil, "👍")
	req.RequestDigest = strings.Repeat("c", 64)
	if _, err := fx.execute(t, req); err == nil {
		t.Fatal("digest mismatch accepted")
	}
	if fx.wa.sends != 0 {
		t.Fatalf("digest mismatch sends=%d", fx.wa.sends)
	}
	digest, err := req.Digest()
	req.RequestDigest = digest
	if err != nil {
		t.Fatal(err)
	}
	if result, err := fx.execute(t, req); err != nil || result.State != "acknowledged" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	replay, err := fx.execute(t, req)
	if err != nil || replay.State != "acknowledged" || fx.wa.sends != 1 {
		t.Fatalf("replay=%+v err=%v sends=%d", replay, err, fx.wa.sends)
	}
	changed := reactionRequest("op-d", reactPeerJID, "dm-in", nil, "😂")
	if _, err := fx.execute(t, changed); err == nil {
		t.Fatal("replayed authorization with changed emoji accepted")
	}
	other := reactionRequest("op-d2", reactPeerJID, "dm-in", nil, "😂")
	other.AuthorizationID = req.AuthorizationID
	if _, err := fx.execute(t, other); err == nil {
		t.Fatal("consumed authorization reused for a new operation")
	}
	if fx.wa.sends != 1 {
		t.Fatalf("sends=%d", fx.wa.sends)
	}
}

func TestBriefReactionLostResponseIsUncertainAndStatusReportsKind(t *testing.T) {
	fx := newReactionFixture(t)
	fx.wa.sendErr = errors.New("connection closed after write")
	lost, err := fx.execute(t, reactionRequest("op-lost", reactPeerJID, "dm-in", nil, "👍"))
	if err != nil || lost.State != "uncertain" {
		t.Fatalf("lost=%+v err=%v", lost, err)
	}
	if _, rows := fx.latestOwnReaction(t, reactPeerJID, "dm-in"); rows != 0 {
		t.Fatalf("unacknowledged reaction wrote %d rows", rows)
	}
	fx.wa.sendErr = nil
	if again, err := fx.execute(t, reactionRequest("op-lost", reactPeerJID, "dm-in", nil, "👍")); err != nil || again.State != "uncertain" || fx.wa.sends != 1 {
		t.Fatalf("again=%+v err=%v sends=%d", again, err, fx.wa.sends)
	}
	acked, err := fx.execute(t, reactionRequest("op-ok", reactPeerJID, "dm-in", nil, "👍"))
	if err != nil {
		t.Fatal(err)
	}
	readOnly, err := briefops.OpenReadOnly(fx.path)
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	for _, want := range []briefops.Result{lost, acked} {
		status, err := settledBriefUpload(fx.dir, readOnly, briefLookup{ProtocolVersion: 1, OperationID: want.OperationID, AccountJID: reactOwnJID, StoreBinding: "store-1"})
		if err != nil {
			t.Fatal(err)
		}
		if status.State != want.State || status.NativeID != want.NativeID || status.RequestDigest != want.RequestDigest || string(status.Envelope) != string(want.Envelope) {
			t.Fatalf("status=%+v want=%+v", status, want)
		}
	}
	if env := decodeReactionEnvelope(t, acked.Envelope); env.Kind != "reaction" || env.Reaction.TargetMessageID != "dm-in" {
		t.Fatalf("status envelope=%+v", env)
	}
}

func TestBriefReactionWireVectorMatchesCanonicalDigest(t *testing.T) {
	// The exact stdin Brief sends for the second protocol vector.
	wire := `{"protocolVersion":1,"operationId":"op-react-2","authorizationId":"auth-react-2","requestDigest":"5153123f3dfbe4d0fae7e7cc41747063aa45f89869748b1db32e8a8d70eb3fe0","accountJid":"14155550001@s.whatsapp.net","storeBinding":"store-epoch-1","kind":"reaction","targetJid":"14155550002@s.whatsapp.net","reaction":{"messageId":"3EB0C0FFEE","senderJid":null,"emoji":""}}`
	req, err := decodeBriefRequest(strings.NewReader(wire))
	if err != nil {
		t.Fatal(err)
	}
	if err := req.Validate(); err != nil {
		t.Fatalf("wire vector refused: %v", err)
	}
}

var _ briefReactionBuilder = (*wa.Client)(nil)
var _ briefNativeSender = (*wa.Client)(nil)
var _ briefReactionBuilder = (*briefReactionWA)(nil)

type recordingBriefConnector struct{ plain, quiet int }

func (c *recordingBriefConnector) Connect(context.Context, bool, func(string)) error {
	c.plain++
	return nil
}
func (c *recordingBriefConnector) ConnectWithoutAvailablePresence(context.Context) error {
	c.quiet++
	return nil
}

// Only the reaction kind connects without the initial available presence.
// Text, file and group sends keep the base connect, which sends it.
func TestBriefConnectKeepsPresenceForExistingKindsOnly(t *testing.T) {
	for _, tc := range []struct {
		kind         string
		plain, quiet int
	}{
		{"text", 1, 0},
		{"file", 1, 0},
		{"create-group", 1, 0},
		{"reaction", 0, 1},
	} {
		c := &recordingBriefConnector{}
		if err := briefConnect(context.Background(), c, tc.kind); err != nil {
			t.Fatal(err)
		}
		if c.plain != tc.plain || c.quiet != tc.quiet {
			t.Fatalf("%s: plain=%d quiet=%d", tc.kind, c.plain, c.quiet)
		}
	}
}

var _ briefConnector = (*app.App)(nil)
