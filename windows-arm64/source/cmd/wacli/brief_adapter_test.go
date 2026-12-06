package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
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
	"google.golang.org/protobuf/encoding/protojson"
)

type briefRecordingWA struct {
	app.WAClient
	ledger                 *briefops.Ledger
	sends, uploads, groups int
	sent                   []*waProto.Message
}

func testBriefIdentity(value int64) *briefops.FileIdentityNumber {
	identity := briefops.FileIdentityNumber(value)
	return &identity
}

func (f *briefRecordingWA) LinkedJID() string                      { return "14155550001@s.whatsapp.net" }
func (f *briefRecordingWA) ReserveBriefMessageID() types.MessageID { return "native-1" }
func (f *briefRecordingWA) SendBriefMessage(_ context.Context, to types.JID, msg *waProto.Message, id types.MessageID) (whatsmeow.SendResponse, error) {
	if f.ledger != nil {
		status, err := f.ledger.Status("op-1")
		if err != nil {
			return whatsmeow.SendResponse{}, err
		}
		if status.State != "uncertain" {
			return whatsmeow.SendResponse{}, os.ErrInvalid
		}
	}
	f.sends++
	f.sent = append(f.sent, msg)
	return whatsmeow.SendResponse{ID: id, Chat: to, Sender: types.NewJID("14155550001", types.DefaultUserServer), Timestamp: time.Now()}, nil
}
func (f *briefRecordingWA) Upload(_ context.Context, data []byte, _ whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	f.uploads++
	return whatsmeow.UploadResponse{URL: "https://fixture.invalid/upload", DirectPath: "/fixture", MediaKey: []byte{1}, FileLength: uint64(len(data))}, nil
}
func (f *briefRecordingWA) CreateGroup(_ context.Context, req wa.CreateGroupRequest) (*types.GroupInfo, error) {
	f.groups++
	return &types.GroupInfo{JID: types.NewJID("123", types.GroupServer), GroupName: types.GroupName{Name: req.Name}, Participants: []types.GroupParticipant{{JID: req.Participants[0], Error: 403}}}, nil
}

func briefAdapterRequest() briefops.Request {
	return briefops.Request{ProtocolVersion: 1, OperationID: "op-1", AuthorizationID: "auth-1", AccountJID: "14155550001@s.whatsapp.net", StoreBinding: "store-1", Kind: "text", TargetJID: "120363000000000001@g.us", Text: "Hello group", Mentions: []string{"14155550002@s.whatsapp.net"}}
}

func TestBriefCLIAdapterTextReceiptBeforeResponseAndReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wacli.db")
	ledger, err := briefops.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	fake := &briefRecordingWA{ledger: ledger}
	provider := &briefProvider{wa: fake}
	req := briefAdapterRequest()
	for i := 0; i < 2; i++ {
		var out bytes.Buffer
		if err := briefExecuteWithProvider(context.Background(), ledger, req, provider, &out); err != nil {
			t.Fatal(err)
		}
		var result briefops.Result
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		persisted, err := ledger.Status(req.OperationID)
		if err != nil || result.State != "acknowledged" || persisted.State != "acknowledged" || result.NativeID != "native-1" {
			t.Fatalf("response=%+v persisted=%+v err=%v", result, persisted, err)
		}
	}
	if fake.sends != 1 || len(fake.sent) != 1 {
		t.Fatalf("native sends=%d", fake.sends)
	}
	if got := fake.sent[0].GetExtendedTextMessage().GetContextInfo().GetMentionedJID(); len(got) != 1 || got[0] != "14155550002@s.whatsapp.net" {
		t.Fatalf("mentions=%v", got)
	}
	wire, err := protojson.Marshal(fake.sent[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), "canonicalUrl") || strings.Contains(string(wire), "jpegThumbnail") {
		t.Fatal("link preview added")
	}
}

func TestBriefLegacyFileReceiptReplaysWithoutFileOpenOrProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wacli.db")
	ledger, err := briefops.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	req := briefAdapterRequest()
	req.Kind, req.Text, req.Mentions = "file", "", nil
	req.File = &briefops.File{Path: filepath.Join(t.TempDir(), "removed.txt"), SHA256: strings.Repeat("a", 64), Size: 4, Name: "old.txt", MIME: "text/plain", Presentation: "document"}
	digest, err := req.Digest()
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO brief_store_binding(singleton,account_jid,store_binding) VALUES(1,?,?)`, req.AccountJID, req.StoreBinding); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO brief_operations(operation_id,authorization_id,account_jid,store_binding,request_digest,kind,state,native_id,envelope) VALUES(?,?,?,?,?,?,?,?,?)`, req.OperationID, req.AuthorizationID, req.AccountJID, req.StoreBinding, digest, "file", "acknowledged", "old-native", []byte(`{"receipt":"held"}`)); err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeBriefRequest(bytes.NewReader(wire))
	if err != nil {
		t.Fatalf("legacy replay rejected before lookup: %v", err)
	}
	fake := &briefRecordingWA{}
	var out bytes.Buffer
	if err := briefExecuteWithProvider(context.Background(), ledger, decoded, &briefProvider{wa: fake}, &out); err != nil {
		t.Fatal(err)
	}
	var result briefops.Result
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.State != "acknowledged" || result.NativeID != "old-native" || fake.uploads != 0 || fake.sends != 0 {
		t.Fatalf("replay=%+v uploads=%d sends=%d", result, fake.uploads, fake.sends)
	}
	if status, err := ledger.StatusBound(req.OperationID, req.AccountJID, req.StoreBinding); err != nil || status.State != "acknowledged" {
		t.Fatalf("status=%+v err=%v", status, err)
	}
	req.OperationID, req.AuthorizationID = "fresh-old-shape", "fresh-old-auth"
	if err := briefExecuteWithProvider(context.Background(), ledger, req, &briefProvider{wa: fake}, &out); err == nil {
		t.Fatal("fresh file without identity dispatched")
	}
	if fake.uploads != 0 || fake.sends != 0 {
		t.Fatalf("fresh legacy file reached provider: uploads=%d sends=%d", fake.uploads, fake.sends)
	}
}

func TestBriefFileIdentityWireRejectsPartialFractionalAndUnsafeNumbers(t *testing.T) {
	req := briefAdapterRequest()
	req.Kind, req.Text, req.Mentions = "file", "", nil
	req.File = &briefops.File{Path: filepath.Join(t.TempDir(), "file"), SHA256: strings.Repeat("a", 64), Size: 4, Name: "a.txt", MIME: "text/plain", Presentation: "document", ExpectedDevice: testBriefIdentity(42), ExpectedInode: testBriefIdentity(84)}
	valid, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	changes := []struct{ old, replacement string }{
		{`"expectedDevice":42,`, ""},
		{`,"expectedInode":84`, ""},
		{`"expectedDevice":42`, `"expectedDevice":1.5`},
		{`"expectedInode":84`, `"expectedInode":0`},
		{`"expectedInode":84`, `"expectedInode":18446744073709551616`},
		{`"expectedDevice":42`, `"expectedDevice":-1`},
	}
	if runtime.GOOS != "windows" {
		changes = append(changes, struct{ old, replacement string }{`"expectedDevice":42`, `"expectedDevice":9007199254740992`})
	}
	for _, change := range changes {
		wire := strings.Replace(string(valid), change.old, change.replacement, 1)
		if wire == string(valid) {
			t.Fatalf("wire fixture lacked %s", change.old)
		}
		if _, err := decodeBriefRequest(strings.NewReader(wire)); err == nil {
			t.Fatalf("invalid wire accepted: %s", wire)
		}
	}
}

func TestBriefAdapterForeignSameByteInodeFailsBeforeUpload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wacli.db")
	ledger, err := briefops.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	fake := &briefRecordingWA{}
	provider := &briefProvider{wa: fake}
	dir := t.TempDir()
	staged := filepath.Join(dir, "staged.txt")
	if err := os.WriteFile(staged, []byte("same bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	device, inode := fileIdentityForTest(t, staged)
	hash := sha256.Sum256([]byte("same bytes"))
	req := briefAdapterRequest()
	req.Kind, req.Text, req.Mentions = "file", "", nil
	req.File = &briefops.File{Path: staged, SHA256: hex.EncodeToString(hash[:]), Size: 10, Name: "staged.txt", MIME: "text/plain", Presentation: "document", ExpectedDevice: &device, ExpectedInode: &inode}
	foreign := filepath.Join(dir, "foreign.txt")
	if err := os.WriteFile(foreign, []byte("same bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(foreign, staged); err != nil {
		t.Fatal(err)
	}
	result, err := briefops.Execute(context.Background(), ledger, req, provider)
	if err != nil {
		t.Fatal(err)
	}
	if result.State != "failed-before-dispatch" || fake.uploads != 0 || fake.sends != 0 {
		t.Fatalf("foreign file result=%+v uploads=%d sends=%d", result, fake.uploads, fake.sends)
	}
}

func TestBriefAdapterFileUploadBoundaryAndPartialGroup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wacli.db")
	ledger, err := briefops.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	fake := &briefRecordingWA{ledger: ledger}
	provider := &briefProvider{wa: fake}
	filePath := filepath.Join(t.TempDir(), "note.txt")
	data := []byte("owned file")
	if err := os.WriteFile(filePath, data, 0600); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(data)
	device, inode := fileIdentityForTest(t, filePath)
	req := briefAdapterRequest()
	req.Kind, req.Text, req.Mentions = "file", "", nil
	req.File = &briefops.File{Path: filePath, SHA256: hex.EncodeToString(hash[:]), Size: int64(len(data)), Name: "note.txt", MIME: "text/plain", Presentation: "document", ExpectedDevice: &device, ExpectedInode: &inode}
	if _, err := briefops.Execute(context.Background(), ledger, req, provider); err != nil {
		t.Fatal(err)
	}
	if fake.uploads != 1 || fake.sends != 1 || fake.sent[0].GetDocumentMessage() == nil {
		t.Fatalf("file seams=%d/%d", fake.uploads, fake.sends)
	}
	group := briefAdapterRequest()
	group.OperationID, group.AuthorizationID = "group-1", "group-auth-1"
	group.Kind, group.TargetJID, group.Text, group.Mentions = "create-group", "", "", nil
	group.Group = &briefops.Group{Name: "Planning", Members: []string{"14155550002@s.whatsapp.net"}}
	result, err := briefops.Execute(context.Background(), ledger, group, provider)
	if err != nil {
		t.Fatal(err)
	}
	if fake.groups != 1 || result.State != "acknowledged" {
		t.Fatalf("group=%+v count=%d", result, fake.groups)
	}
	var envelope struct {
		Participants []struct {
			Error int `json:"error"`
		} `json:"participants"`
	}
	if err := json.Unmarshal(result.Envelope, &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Participants) != 1 || envelope.Participants[0].Error != 403 {
		t.Fatalf("partial=%+v", envelope)
	}
}

func TestBriefAdapterQuoteRequiresExactHeldSender(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wacli.db")
	mirror, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer mirror.Close()
	req := briefAdapterRequest()
	sender := "14155550002@s.whatsapp.net"
	if err := mirror.UpsertChat(req.TargetJID, "group", "Planning", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := mirror.UpsertMessage(store.UpsertMessageParams{ChatJID: req.TargetJID, MsgID: "quoted-1", SenderJID: sender, Timestamp: time.Now(), Text: "earlier"}); err != nil {
		t.Fatal(err)
	}
	ledger, err := briefops.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	fake := &briefRecordingWA{ledger: ledger}
	provider := &briefProvider{wa: fake, db: mirror}
	req.Quote = &briefops.Quote{MessageID: "quoted-1", SenderJID: "another@s.whatsapp.net", ChatJID: req.TargetJID}
	failed, err := briefops.Execute(context.Background(), ledger, req, provider)
	if err != nil {
		t.Fatal(err)
	}
	if failed.State != "failed-before-dispatch" || fake.sends != 0 {
		t.Fatalf("changed sender sent: %+v count=%d", failed, fake.sends)
	}
	req.OperationID, req.AuthorizationID = "op-2", "auth-2"
	req.Quote.SenderJID = sender
	// The synthetic sender checks the operation it is about to transmit.
	fake.ledger = nil
	if _, err := provider.SendText(context.Background(), req, "native-2"); err != nil {
		t.Fatal(err)
	}
	if fake.sends != 1 {
		t.Fatalf("quote send count=%d", fake.sends)
	}
	info := fake.sent[0].GetExtendedTextMessage().GetContextInfo()
	if info.GetStanzaID() != "quoted-1" || info.GetParticipant() != sender {
		t.Fatalf("quote context=%v", info)
	}
}

var _ app.WAClient = (*briefRecordingWA)(nil)
var _ briefNativeSender = (*briefRecordingWA)(nil)
