package app

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openclaw/wacli/internal/store"
	waProto "go.mau.fi/whatsmeow/binary/proto"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

const erasedResyncText = "zqxresyncmarker"

func newErasedChatApp(t *testing.T) (*App, types.JID, time.Time) {
	t.Helper()
	a := newTestApp(t)
	a.wa = newFakeWA()
	chat := types.JID{User: "14155550002", Server: types.DefaultUserServer}
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := a.db.UpsertChat(chat.String(), "dm", "Alice", base); err != nil {
		t.Fatal(err)
	}
	if err := a.db.UpsertMessage(storeUpsertMessage(chat.String(), "erased-live", base.Add(2*time.Second), erasedResyncText)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"erased-live", "erased-absent"} {
		if _, err := a.db.EraseMessageLocally(context.Background(), store.LocalEraseParams{ChatJIDs: []string{chat.String()}, MsgID: id}); err != nil {
			t.Fatal(err)
		}
	}
	return a, chat, base
}

func assertErasedNotRestored(t *testing.T, a *App, chat types.JID) {
	t.Helper()
	msg, err := a.db.GetMessage(chat.String(), "erased-live")
	if err != nil {
		t.Fatal(err)
	}
	if msg.Text != "" || msg.DisplayText != "" || msg.PayloadPurgedAt == nil || msg.DeletionReason != store.MessageDeletionReasonBriefLocalErase {
		t.Fatalf("erased message restored: %+v", msg)
	}
	if _, err := a.db.GetMessage(chat.String(), "erased-absent"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("erased absent message stored: %v", err)
	}
	if n, err := a.db.LocalEraseHolders(context.Background(), []string{chat.String()}, "erased-live", nil); err != nil || n != 0 {
		t.Fatalf("holders = %d, %v", n, err)
	}
}

func erasedWebMessage(chat types.JID, id string, ts time.Time) *waWeb.WebMessageInfo {
	return &waWeb.WebMessageInfo{
		Key:              &waCommon.MessageKey{RemoteJID: proto.String(chat.String()), FromMe: proto.Bool(false), ID: proto.String(id)},
		MessageTimestamp: proto.Uint64(uint64(ts.Unix())),
		Message:          &waProto.Message{Conversation: proto.String(erasedResyncText + " again")},
	}
}

func TestLiveSyncDoesNotRestoreLocallyErasedMessage(t *testing.T) {
	a, chat, base := newErasedChatApp(t)
	for _, id := range []string{"erased-live", "erased-absent"} {
		evt := &events.Message{
			Info: types.MessageInfo{
				MessageSource: types.MessageSource{Chat: chat, Sender: chat},
				ID:            id,
				Timestamp:     base.Add(time.Hour),
				PushName:      "Alice",
			},
			Message: &waProto.Message{Conversation: proto.String(erasedResyncText + " live")},
		}
		var stored atomic.Int64
		a.handleLiveSyncMessage(context.Background(), SyncOptions{}, evt, &stored, func(string, string) {}, nil)
	}
	assertErasedNotRestored(t, a, chat)
}

func TestHistorySyncDoesNotRestoreLocallyErasedMessage(t *testing.T) {
	a, chat, base := newErasedChatApp(t)
	history := &events.HistorySync{Data: &waHistorySync.HistorySync{
		SyncType: waHistorySync.HistorySync_FULL.Enum(),
		Conversations: []*waHistorySync.Conversation{{
			ID: proto.String(chat.String()),
			Messages: []*waHistorySync.HistorySyncMsg{
				{Message: erasedWebMessage(chat, "erased-live", base.Add(2*time.Second))},
				{Message: erasedWebMessage(chat, "erased-absent", base.Add(time.Second))},
			},
		}},
	}}
	var stored, last atomic.Int64
	a.handleHistorySync(context.Background(), SyncOptions{}, history, &stored, &last, func(string, string) {})
	assertErasedNotRestored(t, a, chat)
}

func TestHistoryBackfillDoesNotRestoreLocallyErasedMessage(t *testing.T) {
	a, chat, base := newErasedChatApp(t)
	f := a.wa.(*fakeWA)
	if err := a.db.UpsertMessage(storeUpsertMessage(chat.String(), "kept", base.Add(3*time.Second), "kept text")); err != nil {
		t.Fatal(err)
	}
	f.onDemandHistory = func(types.MessageInfo, int) *events.HistorySync {
		return &events.HistorySync{Data: &waHistorySync.HistorySync{
			SyncType: waHistorySync.HistorySync_ON_DEMAND.Enum(),
			Conversations: []*waHistorySync.Conversation{{
				ID:                       proto.String(chat.String()),
				EndOfHistoryTransfer:     proto.Bool(true),
				EndOfHistoryTransferType: waHistorySync.Conversation_COMPLETE_AND_NO_MORE_MESSAGE_REMAIN_ON_PRIMARY.Enum(),
				Messages: []*waHistorySync.HistorySyncMsg{
					{Message: erasedWebMessage(chat, "erased-live", base.Add(2*time.Second))},
					{Message: erasedWebMessage(chat, "erased-absent", base.Add(time.Second))},
				},
			}},
		}}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := a.BackfillHistory(ctx, BackfillOptions{ChatJID: chat.String(), Count: 50, Requests: 1, WaitPerRequest: time.Second, IdleExit: 200 * time.Millisecond}); err != nil {
		t.Fatalf("BackfillHistory: %v", err)
	}
	assertErasedNotRestored(t, a, chat)
}
