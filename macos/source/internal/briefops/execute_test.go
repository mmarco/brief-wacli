package briefops

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

type countingProvider struct {
	sends           int
	files           int
	groups          int
	fail            bool
	before          bool
	fileBeforeStart bool
	fileAfterStart  bool
}

func (p *countingProvider) ReserveMessageID() string { return "native-1" }
func (p *countingProvider) SendText(_ context.Context, r Request, id string) ([]byte, error) {
	p.sends++
	if p.fail {
		return nil, errors.New("connection ended after transmission")
	}
	if p.before {
		return nil, BeforeDispatch(errors.New("quoted message no longer exists"))
	}
	return []byte(`{"id":"native-1","chat":"14155550002@s.whatsapp.net","text":"Hello"}`), nil
}

func TestPreDispatchFailureIsDurableAndDoesNotRepeat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wacli.db")
	ledger, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	provider := &countingProvider{before: true}
	req := textRequest()
	first, err := Execute(context.Background(), ledger, req, provider)
	if err != nil {
		t.Fatal(err)
	}
	if first.State != "failed-before-dispatch" {
		t.Fatalf("first = %+v", first)
	}
	ledger.Close()
	ledger, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	second, err := Execute(context.Background(), ledger, req, provider)
	if err != nil {
		t.Fatal(err)
	}
	if second.State != "failed-before-dispatch" || provider.sends != 1 {
		t.Fatalf("replay = %+v; sends = %d", second, provider.sends)
	}
}
func (p *countingProvider) SendReaction(context.Context, Request, string) ([]byte, error) {
	return nil, errors.New("unexpected reaction dispatch")
}
func (p *countingProvider) CreateGroup(context.Context, Request) (string, []byte, error) {
	p.groups++
	return "100@g.us", []byte(`{"jid":"100@g.us","name":"Planning","members":[]}`), nil
}
func (p *countingProvider) SendFile(_ context.Context, _ Request, _ string, start func([]byte) error) ([]byte, error) {
	p.files++
	if p.fileBeforeStart {
		return nil, BeforeDispatch(errors.New("upload failed"))
	}
	if err := start([]byte(`{"uploaded":true}`)); err != nil {
		return nil, err
	}
	if p.fileAfterStart {
		return nil, errors.New("connection lost during send")
	}
	return []byte(`{"id":"native-1","chat":"14155550002@s.whatsapp.net","mediaType":"document"}`), nil
}

func TestExecuteAcknowledgedReplayDoesNotSendAgain(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	provider := &countingProvider{}
	req := textRequest()
	for i := 0; i < 2; i++ {
		result, err := Execute(context.Background(), ledger, req, provider)
		if err != nil {
			t.Fatal(err)
		}
		if result.State != "acknowledged" {
			t.Fatalf("result = %+v", result)
		}
	}
	if provider.sends != 1 {
		t.Fatalf("send seam count = %d, want 1", provider.sends)
	}
}

func TestInterruptedExecuteIsUncertainAndNeverRepeatsGroupCreation(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	provider := &countingProvider{fail: true}
	req := textRequest()
	first, err := Execute(context.Background(), ledger, req, provider)
	if err != nil {
		t.Fatal(err)
	}
	if first.State != "uncertain" {
		t.Fatalf("first = %+v", first)
	}
	second, err := Execute(context.Background(), ledger, req, provider)
	if err != nil {
		t.Fatal(err)
	}
	if second.State != "uncertain" || provider.sends != 1 {
		t.Fatalf("replay = %+v; send count = %d", second, provider.sends)
	}
}

func TestAcknowledgedFileAndGroupReplayDoNotRepeatProviderMutation(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	provider := &countingProvider{}
	file := textRequest()
	file.Kind, file.Text = "file", ""
	file.File = &File{Path: "/owned/file", SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Size: 4, Name: "a.txt", MIME: "text/plain", Presentation: "document", ExpectedDevice: testIdentity(1), ExpectedInode: testIdentity(2)}
	group := textRequest()
	group.OperationID, group.AuthorizationID = "group-1", "group-auth-1"
	group.Kind, group.TargetJID, group.Text = "create-group", "", ""
	group.Group = &Group{Name: "Planning", Members: []string{"14155550002@s.whatsapp.net"}}
	for _, req := range []Request{file, group, file, group} {
		result, err := Execute(context.Background(), ledger, req, provider)
		if err != nil {
			t.Fatal(err)
		}
		if result.State != "acknowledged" {
			t.Fatalf("result = %+v", result)
		}
	}
	if provider.files != 1 || provider.groups != 1 {
		t.Fatalf("file/group seams = %d/%d", provider.files, provider.groups)
	}
}

func TestFileUploadInterruptionBeforeDispatchIsSafeAndNotAutomaticallyRepeated(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	provider := &countingProvider{fileBeforeStart: true}
	req := textRequest()
	req.Kind, req.Text = "file", ""
	req.File = &File{Path: "/owned/file", SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Size: 4, Name: "a.txt", MIME: "text/plain", Presentation: "document", ExpectedDevice: testIdentity(1), ExpectedInode: testIdentity(2)}
	first, err := Execute(context.Background(), ledger, req, provider)
	if err != nil {
		t.Fatal(err)
	}
	if first.State != "failed-before-dispatch" {
		t.Fatalf("first = %+v", first)
	}
	second, err := Execute(context.Background(), ledger, req, provider)
	if err != nil {
		t.Fatal(err)
	}
	if second.State != "failed-before-dispatch" || provider.files != 1 {
		t.Fatalf("replay = %+v; uploads = %d", second, provider.files)
	}
}

func TestFileInterruptionAfterNativeDispatchMarkerIsUncertain(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	provider := &countingProvider{fileAfterStart: true}
	req := textRequest()
	req.Kind, req.Text = "file", ""
	req.File = &File{Path: "/owned/file", SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Size: 4, Name: "a.txt", MIME: "text/plain", Presentation: "document", ExpectedDevice: testIdentity(1), ExpectedInode: testIdentity(2)}
	first, err := Execute(context.Background(), ledger, req, provider)
	if err != nil {
		t.Fatal(err)
	}
	if first.State != "uncertain" {
		t.Fatalf("first = %+v", first)
	}
}
