package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openclaw/wacli/internal/briefops"
	"github.com/openclaw/wacli/internal/lock"
	"github.com/spf13/cobra"
)

func TestBriefCommandKeepsWritesInsideDedicatedNamespace(t *testing.T) {
	cmd := newBriefCmd(&rootFlags{})
	if cmd.Use != "brief" {
		t.Fatalf("command = %q", cmd.Use)
	}
	for _, name := range []string{"recipient-check", "execute", "operation-status", "erase-message"} {
		if _, _, err := cmd.Find([]string{name}); err != nil {
			t.Fatalf("missing %s: %v", name, err)
		}
	}
}

func TestBriefErrorBoundaryNeverPrintsProviderOrPathDetails(t *testing.T) {
	sensitive := "counterpart 14155551234 /private/profile/staged-secret.bin"
	run := safeBriefRun(func(_ *cobra.Command, _ []string) error { return errors.New(sensitive) })
	err := run(&cobra.Command{}, nil)
	if err == nil || strings.Contains(err.Error(), sensitive) || strings.Contains(err.Error(), "14155551234") || strings.Contains(err.Error(), "/private/") {
		t.Fatalf("unsafe Brief error: %v", err)
	}
	if err.Error() != "brief-operation-failed" {
		t.Fatalf("unexpected error code: %q", err)
	}
}

func TestUploadStatusRequiresSettledHelperLock(t *testing.T) {
	store := t.TempDir()
	ledger, err := briefops.Open(filepath.Join(store, "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	req := briefops.Request{ProtocolVersion: 1, OperationID: "op", AuthorizationID: "auth", AccountJID: "1@s.whatsapp.net", StoreBinding: "store", Kind: "file", TargetJID: "2@s.whatsapp.net", File: &briefops.File{Path: filepath.Join(t.TempDir(), "file"), SHA256: strings.Repeat("a", 64), Size: 4, Name: "x.txt", MIME: "text/plain", Presentation: "document", ExpectedDevice: testBriefIdentity(1), ExpectedInode: testBriefIdentity(2)}}
	owner, err := lock.Acquire(store)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Release() })
	if _, err := ledger.BeginUpload(req, "native"); err != nil {
		t.Fatal(err)
	}
	lookup := briefLookup{ProtocolVersion: 1, OperationID: req.OperationID, AccountJID: req.AccountJID, StoreBinding: req.StoreBinding}
	active, err := settledBriefUpload(store, ledger, lookup)
	if err != nil {
		t.Fatal(err)
	}
	if active.State != "uploading" {
		t.Fatalf("active = %+v", active)
	}
	if err := owner.Release(); err != nil {
		t.Fatal(err)
	}
	settled, err := settledBriefUpload(store, ledger, lookup)
	if err != nil {
		t.Fatal(err)
	}
	if settled.State != "failed-before-dispatch" || settled.Reason != "upload-interrupted" {
		t.Fatalf("settled = %+v", settled)
	}
}

func TestBriefProtocolRejectsOversizedAndTrailingInput(t *testing.T) {
	if _, err := decodeBriefRequest(strings.NewReader(strings.Repeat("x", 1<<20+1))); err == nil {
		t.Fatal("oversized input accepted")
	}
	valid := `{"protocolVersion":1,"operationId":"op","authorizationId":"auth","accountJid":"1@s.whatsapp.net","storeBinding":"store","kind":"text","targetJid":"2@s.whatsapp.net","text":"hello"}`
	if _, err := decodeBriefRequest(strings.NewReader(valid + ` {}`)); err == nil {
		t.Fatal("trailing JSON accepted")
	}
}

func TestBriefResultIsOneJSONLineWithUnicodeSeparatorsEscaped(t *testing.T) {
	var out bytes.Buffer
	result := briefops.Result{OperationID: "op", State: "acknowledged", Envelope: []byte(`{"text":"A\u2028B\u2029C"}`)}
	if err := writeBriefResult(&out, result); err != nil {
		t.Fatal(err)
	}
	if bytes.Count(out.Bytes(), []byte("\n")) != 1 {
		t.Fatalf("framing = %q", out.String())
	}
	if bytes.Contains(out.Bytes(), []byte("\u2028")) || bytes.Contains(out.Bytes(), []byte("\u2029")) {
		t.Fatalf("raw separator in %q", out.String())
	}
}
