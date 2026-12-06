package briefops

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestUnknownExtensionVersionFailsWithoutCreatingOperationTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wacli.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE brief_schema_migrations(version INTEGER PRIMARY KEY); INSERT INTO brief_schema_migrations VALUES(2)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if ledger, err := Open(path); err == nil {
		ledger.Close()
		t.Fatal("version 2 accepted")
	}
	db, err = sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='brief_operations'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("unknown schema was mutated")
	}
}

func TestLedgerOpensLiteralPercentEncodedPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mirror%23owned.db")
	ledger, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ledger.Close()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("literal path missing: %v", err)
	}
}

func TestLedgerUsesFullSynchronousModeOnItsOnlyConnection(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	if got := ledger.db.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("max connections = %d", got)
	}
	var mode int
	if err := ledger.db.QueryRow("PRAGMA synchronous").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != 2 {
		t.Fatalf("synchronous mode = %d", mode)
	}
}

func textRequest() Request {
	return Request{
		ProtocolVersion: 1,
		OperationID:     "op-1",
		AuthorizationID: "auth-1",
		AccountJID:      "14155550001@s.whatsapp.net",
		StoreBinding:    "store-epoch-1",
		Kind:            "text",
		TargetJID:       "14155550002@s.whatsapp.net",
		Text:            "Hello \u2028 world \u2029",
	}
}

func TestAcknowledgedOperationSurvivesRestartWithoutReauthorization(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wacli.db")
	ledger, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	req := textRequest()
	first, err := ledger.Begin(req, "native-1")
	if err != nil {
		t.Fatal(err)
	}
	if first.State != "started" || first.NativeID != "native-1" {
		t.Fatalf("begin = %+v", first)
	}
	if err := ledger.Acknowledge(req.OperationID, "native-1", []byte(`{"id":"native-1","text":"Hello"}`)); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Close(); err != nil {
		t.Fatal(err)
	}
	ledger, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	replayed, err := ledger.Begin(req, "native-2")
	if err != nil {
		t.Fatal(err)
	}
	if replayed.State != "acknowledged" || replayed.NativeID != "native-1" {
		t.Fatalf("replay = %+v", replayed)
	}
	if string(replayed.Envelope) != `{"id":"native-1","text":"Hello"}` {
		t.Fatalf("envelope = %s", replayed.Envelope)
	}
}

func TestOperationRejectsChangedPayloadAndReusedAuthorization(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	req := textRequest()
	if _, err := ledger.Begin(req, "native-1"); err != nil {
		t.Fatal(err)
	}
	changed := req
	changed.Text = "other text"
	if _, err := ledger.Begin(changed, "native-2"); err == nil {
		t.Fatal("changed payload accepted")
	}
	other := req
	other.OperationID = "op-2"
	if _, err := ledger.Begin(other, "native-2"); err == nil {
		t.Fatal("authorization reused for another operation")
	}
	other.AuthorizationID = "auth-2"
	other.AccountJID = "14155559999@s.whatsapp.net"
	if _, err := ledger.Begin(other, "native-2"); err == nil {
		t.Fatal("account mismatch accepted")
	}
	other.AccountJID = req.AccountJID
	other.StoreBinding = "store-epoch-2"
	if _, err := ledger.Begin(other, "native-2"); err == nil {
		t.Fatal("store mismatch accepted")
	}
}

func TestStartedOperationRemainsUncertainAfterInterruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wacli.db")
	ledger, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	req := textRequest()
	if _, err := ledger.Begin(req, "native-1"); err != nil {
		t.Fatal(err)
	}
	ledger.Close()
	ledger, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	status, err := ledger.Status(req.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if status.State != "uncertain" || status.NativeID != "native-1" {
		t.Fatalf("status = %+v", status)
	}
}

func TestActiveUploadCannotBeReportedAsSafeBeforeDispatch(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	req := textRequest()
	req.Kind, req.Text = "file", ""
	req.File = &File{Path: protocolTestPath("/owned/file"), SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Size: 4, Name: "a.txt", MIME: "text/plain", Presentation: "document", ExpectedDevice: testIdentity(1), ExpectedInode: testIdentity(2)}
	first, err := ledger.BeginUpload(req, "native-1")
	if err != nil {
		t.Fatal(err)
	}
	if first.State != "uploading" || !first.Fresh {
		t.Fatalf("new upload = %+v", first)
	}
	status, err := ledger.Status(req.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if status.State != "uploading" {
		t.Fatalf("active status = %+v", status)
	}
	replay, err := ledger.BeginUpload(req, "native-2")
	if err != nil {
		t.Fatal(err)
	}
	if replay.State != "uploading" || replay.Fresh {
		t.Fatalf("concurrent replay = %+v", replay)
	}
}

func TestReplayLookupRequiresOriginalAuthorization(t *testing.T) {
	ledger, err := Open(filepath.Join(t.TempDir(), "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	req := textRequest()
	if _, err := ledger.Begin(req, "native-1"); err != nil {
		t.Fatal(err)
	}
	req.AuthorizationID = "auth-2"
	if _, err := ledger.LookupRequest(req); err == nil {
		t.Fatal("different authorization disclosed a replay result")
	}
}
