package briefops

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func testString(value string) *string { return &value }

func groupReactionRequest() Request {
	return Request{
		ProtocolVersion: 1,
		OperationID:     "op-react-1",
		AuthorizationID: "auth-react-1",
		AccountJID:      "14155550001@s.whatsapp.net",
		StoreBinding:    "store-epoch-1",
		Kind:            "reaction",
		TargetJID:       "120363000000000001@g.us",
		Reaction:        &Reaction{MessageID: "3EB0C0FFEE", SenderJID: testString("14155550002@s.whatsapp.net"), Emoji: testString("👍")},
	}
}

func directRemovalRequest() Request {
	req := groupReactionRequest()
	req.OperationID = "op-react-2"
	req.TargetJID = "14155550002@s.whatsapp.net"
	req.Reaction = &Reaction{MessageID: "3EB0C0FFEE", Emoji: testString("")}
	return req
}

// These vectors are the cross-language contract with Brief's send-protocol.ts.
func TestReactionCanonicalFormAndDigestVectors(t *testing.T) {
	for _, tc := range []struct {
		name      string
		req       Request
		canonical string
		digest    string
	}{
		{
			name:      "group add",
			req:       groupReactionRequest(),
			canonical: `{"protocolVersion":1,"operationId":"op-react-1","accountJid":"14155550001@s.whatsapp.net","storeBinding":"store-epoch-1","kind":"reaction","targetJid":"120363000000000001@g.us","reaction":{"messageId":"3EB0C0FFEE","senderJid":"14155550002@s.whatsapp.net","emoji":"👍"}}`,
			digest:    "04ecf1a9c45b4edef92fe5b748e07e2919e050dcafe3d25fe822bb3a3db8de70",
		},
		{
			name:      "direct removal",
			req:       directRemovalRequest(),
			canonical: `{"protocolVersion":1,"operationId":"op-react-2","accountJid":"14155550001@s.whatsapp.net","storeBinding":"store-epoch-1","kind":"reaction","targetJid":"14155550002@s.whatsapp.net","reaction":{"messageId":"3EB0C0FFEE","senderJid":null,"emoji":""}}`,
			digest:    "5153123f3dfbe4d0fae7e7cc41747063aa45f89869748b1db32e8a8d70eb3fe0",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			canonical, err := tc.req.Canonical()
			if err != nil {
				t.Fatal(err)
			}
			if string(canonical) != tc.canonical {
				t.Fatalf("canonical =\n%s\nwant\n%s", canonical, tc.canonical)
			}
			digest, err := tc.req.Digest()
			if err != nil {
				t.Fatal(err)
			}
			if digest != tc.digest {
				t.Fatalf("digest = %s, want %s", digest, tc.digest)
			}
			if err := tc.req.Validate(); err != nil {
				t.Fatalf("valid reaction refused: %v", err)
			}
			tc.req.RequestDigest = tc.digest
			if err := tc.req.Validate(); err != nil {
				t.Fatalf("matching digest refused: %v", err)
			}
		})
	}
}

func TestReactionDigestBindsEveryReactionField(t *testing.T) {
	base, err := groupReactionRequest().Digest()
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Request){
		"message": func(r *Request) { r.Reaction.MessageID = "other" },
		"sender":  func(r *Request) { r.Reaction.SenderJID = testString("14155550003@s.whatsapp.net") },
		"emoji":   func(r *Request) { r.Reaction.Emoji = testString("😂") },
		"remove":  func(r *Request) { r.Reaction.Emoji = testString("") },
		"chat":    func(r *Request) { r.TargetJID = "120363000000000002@g.us" },
	} {
		req := groupReactionRequest()
		change(&req)
		got, err := req.Digest()
		if err != nil {
			t.Fatal(err)
		}
		if got == base {
			t.Fatalf("%s change kept the digest", name)
		}
	}
}

func TestReactionValidationRefusesInvalidShapes(t *testing.T) {
	for name, change := range map[string]func(*Request){
		"group without sender":    func(r *Request) { r.Reaction.SenderJID = nil },
		"group with empty sender": func(r *Request) { r.Reaction.SenderJID = testString("") },
		"direct with sender":      func(r *Request) { r.TargetJID = "14155550002@s.whatsapp.net" },
		"missing target":          func(r *Request) { r.TargetJID = "" },
		"missing reaction":        func(r *Request) { r.Reaction = nil },
		"missing message":         func(r *Request) { r.Reaction.MessageID = "" },
		"oversized message":       func(r *Request) { r.Reaction.MessageID = strings.Repeat("a", 257) },
		"missing emoji":           func(r *Request) { r.Reaction.Emoji = nil },
		"ascii emoji":             func(r *Request) { r.Reaction.Emoji = testString("ok") },
		"emoji with newline":      func(r *Request) { r.Reaction.Emoji = testString("👍\n") },
		"emoji with space":        func(r *Request) { r.Reaction.Emoji = testString("👍 👍") },
		"oversized emoji":         func(r *Request) { r.Reaction.Emoji = testString(strings.Repeat("👍", 17)) },
		"invalid utf8 emoji":      func(r *Request) { r.Reaction.Emoji = testString("\xff") },
		"text":                    func(r *Request) { r.Text = "hello" },
		"mentions":                func(r *Request) { r.Mentions = []string{"14155550002@s.whatsapp.net"} },
		"quote":                   func(r *Request) { r.Quote = &Quote{MessageID: "q", SenderJID: "s", ChatJID: r.TargetJID} },
		"file":                    func(r *Request) { r.File = &File{} },
		"group":                   func(r *Request) { r.Group = &Group{Name: "x", Members: []string{"1@s.whatsapp.net"}} },
		"digest mismatch":         func(r *Request) { r.RequestDigest = strings.Repeat("a", 64) },
		"reaction on text kind":   func(r *Request) { r.Kind, r.Text = "text", "hello" },
		"reaction on group kind": func(r *Request) {
			r.Kind, r.TargetJID, r.Group = "create-group", "", &Group{Name: "x", Members: []string{"1@s.whatsapp.net"}}
		},
		"newsletter target":         func(r *Request) { r.TargetJID, r.Reaction.SenderJID = "1203630000@newsletter", nil },
		"status broadcast target":   func(r *Request) { r.TargetJID, r.Reaction.SenderJID = "status@broadcast", nil },
		"unparseable direct target": func(r *Request) { r.TargetJID, r.Reaction.SenderJID = "no-server", nil },
	} {
		req := groupReactionRequest()
		change(&req)
		if err := req.Validate(); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

type reactionProvider struct {
	countingProvider
	reactions int
	before    error
}

func (p *reactionProvider) SendReaction(_ context.Context, r Request, id string) ([]byte, error) {
	p.reactions++
	if p.before != nil {
		return nil, p.before
	}
	return []byte(`{"kind":"reaction","nativeId":"native-1","reaction":{"targetMessageId":"3EB0C0FFEE","emoji":"👍"}}`), nil
}

func TestReactionExecuteRecordsKindAndNeverRepeats(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wacli.db")
	ledger, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	provider := &reactionProvider{}
	req := groupReactionRequest()
	first, err := Execute(context.Background(), ledger, req, provider)
	if err != nil {
		t.Fatal(err)
	}
	if first.State != "acknowledged" || first.NativeID != "native-1" || provider.reactions != 1 || provider.sends != 0 {
		t.Fatalf("first=%+v reactions=%d sends=%d", first, provider.reactions, provider.sends)
	}
	var kind string
	if err := ledger.db.QueryRow(`SELECT kind FROM brief_operations WHERE operation_id=?`, req.OperationID).Scan(&kind); err != nil || kind != "reaction" {
		t.Fatalf("ledger kind=%q err=%v", kind, err)
	}
	again, err := Execute(context.Background(), ledger, req, provider)
	if err != nil || again.State != "acknowledged" || provider.reactions != 1 {
		t.Fatalf("replay=%+v err=%v reactions=%d", again, err, provider.reactions)
	}
	changed := groupReactionRequest()
	changed.Reaction.Emoji = testString("😂")
	if _, err := Execute(context.Background(), ledger, changed, provider); err == nil {
		t.Fatal("replayed authorization with changed emoji accepted")
	}
	reused := groupReactionRequest()
	reused.OperationID = "op-react-other"
	if _, err := Execute(context.Background(), ledger, reused, provider); err == nil {
		t.Fatal("consumed authorization accepted for another operation")
	}
	if provider.reactions != 1 {
		t.Fatalf("reactions=%d", provider.reactions)
	}
}

func TestReactionDigestMismatchIsRefusedWithoutLedgerOrProvider(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	provider := &reactionProvider{}
	req := groupReactionRequest()
	req.RequestDigest = strings.Repeat("b", 64)
	if _, err := Execute(context.Background(), ledger, req, provider); err == nil {
		t.Fatal("digest mismatch accepted")
	}
	if _, err := ledger.Status(req.OperationID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("mismatched request recorded: %v", err)
	}
	if provider.reactions != 0 {
		t.Fatalf("reactions=%d", provider.reactions)
	}
}

func TestReactionBeforeDispatchCarriesReasonCode(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	provider := &reactionProvider{before: BeforeDispatchReason(ReasonTargetUnavailable, errors.New("target gone"))}
	result, err := Execute(context.Background(), ledger, groupReactionRequest(), provider)
	if err != nil {
		t.Fatal(err)
	}
	if result.State != "failed-before-dispatch" || result.Reason != "target-unavailable" {
		t.Fatalf("result=%+v", result)
	}
	plain := &reactionProvider{before: BeforeDispatch(errors.New("not connected"))}
	other := groupReactionRequest()
	other.OperationID, other.AuthorizationID = "op-react-3", "auth-react-3"
	result, err = Execute(context.Background(), ledger, other, plain)
	if err != nil {
		t.Fatal(err)
	}
	if result.State != "failed-before-dispatch" || result.Reason != "pre-dispatch-failed" {
		t.Fatalf("result=%+v", result)
	}
	if err := ledger.FailBeforeDispatchReason("missing", "free text with 14155550002"); err == nil {
		t.Fatal("unlisted reason accepted")
	}
}
