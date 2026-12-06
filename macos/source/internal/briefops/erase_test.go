package briefops

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func eraseLedger(t *testing.T) (*Ledger, Request) {
	t.Helper()
	ledger, err := Open(filepath.Join(t.TempDir(), "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ledger.Close() })
	req := textRequest()
	return ledger, req
}

func inEraseTx(t *testing.T, ledger *Ledger, fn func(*sql.Tx) error) error {
	t.Helper()
	tx, err := ledger.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func TestEraseRedactsSettledOperationAndKeepsReceipt(t *testing.T) {
	ledger, req := eraseLedger(t)
	if _, err := ledger.Begin(req, "native-1"); err != nil {
		t.Fatal(err)
	}
	envelope := []byte(`{"kind":"text","nativeId":"native-1","chatJid":"2@s.whatsapp.net","wireMessage":{"conversation":"secret zqxledgermarker"}}`)
	if err := ledger.Acknowledge(req.OperationID, "native-1", envelope); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.db.Exec(`UPDATE brief_operations SET upload_fact = ? WHERE operation_id = ?`, []byte(`{"mediaKey":"zqxledgermarker"}`), req.OperationID); err != nil {
		t.Fatal(err)
	}
	holders := func() int {
		var n int
		if err := inEraseTx(t, ledger, func(tx *sql.Tx) (err error) { n, err = EraseHolders(tx, "native-1"); return err }); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if holders() != 2 {
		t.Fatalf("holders before erase = %d", holders())
	}
	if err := inEraseTx(t, ledger, func(tx *sql.Tx) error { return EraseMessageInTx(tx, req.AccountJID, req.StoreBinding, "native-1") }); err != nil {
		t.Fatal(err)
	}
	if holders() != 0 {
		t.Fatalf("holders after erase = %d", holders())
	}
	status, err := ledger.StatusBound(req.OperationID, req.AccountJID, req.StoreBinding)
	if err != nil || status.State != "acknowledged" || status.NativeID != "native-1" {
		t.Fatalf("receipt changed: %+v, %v", status, err)
	}
	var env map[string]json.RawMessage
	if err := json.Unmarshal(status.Envelope, &env); err != nil {
		t.Fatal(err)
	}
	if _, ok := env["wireMessage"]; ok || string(env["nativeId"]) != `"native-1"` || strings.Contains(string(status.Envelope), "zqxledgermarker") {
		t.Fatalf("envelope = %s", status.Envelope)
	}
	var fact []byte
	if err := ledger.db.QueryRow(`SELECT upload_fact FROM brief_operations WHERE operation_id = ?`, req.OperationID).Scan(&fact); err != nil || fact != nil {
		t.Fatalf("upload fact = %q, %v", fact, err)
	}
	if replay, err := ledger.LookupRequest(req); err != nil || replay.State != "acknowledged" {
		t.Fatalf("replay = %+v, %v", replay, err)
	}
}

func TestEraseRefusesUnsettledSendAndWrongBinding(t *testing.T) {
	for _, state := range []string{"started", "uploading"} {
		ledger, req := eraseLedger(t)
		if _, err := ledger.Begin(req, "native-1"); err != nil {
			t.Fatal(err)
		}
		if _, err := ledger.db.Exec(`UPDATE brief_operations SET state = ?`, state); err != nil {
			t.Fatal(err)
		}
		err := inEraseTx(t, ledger, func(tx *sql.Tx) error { return EraseMessageInTx(tx, req.AccountJID, req.StoreBinding, "native-1") })
		if !errors.Is(err, ErrSendUnsettled) {
			t.Fatalf("%s: err = %v", state, err)
		}
		err = inEraseTx(t, ledger, func(tx *sql.Tx) error { return EraseMessageInTx(tx, req.AccountJID, "other-store", "another-message") })
		if !errors.Is(err, ErrStoreBindingMismatch) {
			t.Fatalf("binding err = %v", err)
		}
		err = inEraseTx(t, ledger, func(tx *sql.Tx) error {
			return EraseMessageInTx(tx, req.AccountJID, req.StoreBinding, "another-message")
		})
		if err != nil {
			t.Fatalf("unrelated message refused: %v", err)
		}
	}
}

func TestEraseAcceptsStoreWithoutExtension(t *testing.T) {
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "wacli.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := EraseMessageInTx(tx, "1@s.whatsapp.net", "store", "m"); err != nil {
		t.Fatal(err)
	}
	if n, err := EraseHolders(tx, "m"); err != nil || n != 0 {
		t.Fatalf("holders = %d, %v", n, err)
	}
	var tables int
	if err := tx.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name LIKE 'brief_%'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("erase created extension tables: %d, %v", tables, err)
	}
}
