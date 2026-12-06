package briefops

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	_ "github.com/mattn/go-sqlite3"
	"github.com/openclaw/wacli/internal/sqliteutil"
)

type Ledger struct{ db *sql.DB }

// Open adds the Brief extension to the helper's noncredential mirror database.
// It never opens session.db. FULL synchronization makes a committed receipt
// durable before the command writes its success response.
func Open(path string) (*Ledger, error) {
	if strings.TrimSpace(path) == "" || strings.ContainsAny(path, "?#") {
		return nil, fmt.Errorf("invalid mirror path")
	}
	db, err := sql.Open("sqlite3", sqliteutil.FileURI(path, "_foreign_keys=on&_busy_timeout=5000"))
	if err != nil {
		return nil, err
	}
	// PRAGMA synchronous is per connection. Keep all ledger transactions on
	// the connection configured FULL before any operation is consumed.
	db.SetMaxOpenConns(1)
	var existing int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='brief_schema_migrations'`).Scan(&existing); err != nil {
		db.Close()
		return nil, err
	}
	if existing != 0 {
		var count, version int
		if err := db.QueryRow(`SELECT count(*),coalesce(max(version),0) FROM brief_schema_migrations`).Scan(&count, &version); err != nil || count != 1 || version != 1 {
			db.Close()
			return nil, fmt.Errorf("unsupported brief schema version")
		}
	} else {
		var other int
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name LIKE 'brief_%'`).Scan(&other); err != nil {
			db.Close()
			return nil, err
		}
		if other != 0 {
			db.Close()
			return nil, fmt.Errorf("unversioned brief extension")
		}
	}
	if _, err = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL;
		CREATE TABLE IF NOT EXISTS brief_schema_migrations(version INTEGER PRIMARY KEY);
		CREATE TABLE IF NOT EXISTS brief_store_binding(singleton INTEGER PRIMARY KEY CHECK(singleton=1), account_jid TEXT NOT NULL, store_binding TEXT NOT NULL);
		CREATE TABLE IF NOT EXISTS brief_operations(
			operation_id TEXT PRIMARY KEY, authorization_id TEXT NOT NULL UNIQUE,
			account_jid TEXT NOT NULL, store_binding TEXT NOT NULL,
			request_digest TEXT NOT NULL, kind TEXT NOT NULL, state TEXT NOT NULL,
			native_id TEXT NOT NULL, upload_fact BLOB, envelope BLOB, reason TEXT);
		INSERT OR IGNORE INTO brief_schema_migrations(version) VALUES(1);`); err != nil {
		db.Close()
		return nil, err
	}
	var version int
	if err = db.QueryRow(`SELECT max(version) FROM brief_schema_migrations`).Scan(&version); err != nil || version != 1 {
		db.Close()
		return nil, fmt.Errorf("unsupported brief schema version")
	}
	return &Ledger{db: db}, nil
}

// OpenReadOnly inspects an existing Brief extension without creating or
// migrating anything. A missing ledger is an unavailable result, not success.
func OpenReadOnly(path string) (*Ledger, error) {
	if strings.TrimSpace(path) == "" || strings.ContainsAny(path, "?#") {
		return nil, fmt.Errorf("invalid mirror path")
	}
	db, err := sql.Open("sqlite3", sqliteutil.FileURI(path, "mode=ro&_query_only=1&_busy_timeout=5000"))
	if err != nil {
		return nil, err
	}
	var version int
	if err = db.QueryRow(`SELECT max(version) FROM brief_schema_migrations`).Scan(&version); err != nil || version != 1 {
		db.Close()
		return nil, fmt.Errorf("brief ledger unavailable or incompatible")
	}
	return &Ledger{db: db}, nil
}

func (l *Ledger) Close() error { return l.db.Close() }

func (l *Ledger) Begin(req Request, nativeID string) (Result, error) {
	return l.begin(req, nativeID, "started")
}

// BeginUpload consumes the authorization while the file is uploaded. A crash
// in this phase proves that native message dispatch was not entered.
func (l *Ledger) BeginUpload(req Request, nativeID string) (Result, error) {
	if req.Kind != "file" {
		return Result{}, fmt.Errorf("upload phase is file-only")
	}
	return l.begin(req, nativeID, "uploading")
}

func (l *Ledger) begin(req Request, nativeID, initialState string) (Result, error) {
	if err := req.Validate(); err != nil {
		return Result{}, err
	}
	if req.Kind != "create-group" && nativeID == "" {
		return Result{}, fmt.Errorf("native message ID is required before dispatch")
	}
	digest, err := req.Digest()
	if err != nil {
		return Result{}, err
	}
	tx, err := l.db.Begin()
	if err != nil {
		return Result{}, err
	}
	defer tx.Rollback()
	var boundAccount, boundStore string
	err = tx.QueryRow(`SELECT account_jid, store_binding FROM brief_store_binding WHERE singleton=1`).Scan(&boundAccount, &boundStore)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Result{}, err
	}
	if err == nil && (boundAccount != req.AccountJID || boundStore != req.StoreBinding) {
		return Result{}, fmt.Errorf("account or store binding mismatch")
	}
	var result Result
	var savedAuth, savedAccount, savedStore string
	var envelope []byte
	err = tx.QueryRow(`SELECT authorization_id, account_jid, store_binding, request_digest, state, native_id, envelope, coalesce(reason,'')
		FROM brief_operations WHERE operation_id=?`, req.OperationID).Scan(&savedAuth, &savedAccount, &savedStore, &result.RequestDigest, &result.State, &result.NativeID, &envelope, &result.Reason)
	if err == nil {
		result.Envelope = json.RawMessage(envelope)
		if savedAuth != req.AuthorizationID || savedAccount != req.AccountJID || savedStore != req.StoreBinding || result.RequestDigest != digest {
			return Result{}, fmt.Errorf("operation identity reused with changed binding or payload")
		}
		result.OperationID = req.OperationID
		if result.State == "started" {
			result.State = "uncertain"
		}
		return result, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Result{}, err
	}
	if _, err = tx.Exec(`INSERT OR IGNORE INTO brief_store_binding(singleton, account_jid, store_binding) VALUES(1,?,?)`, req.AccountJID, req.StoreBinding); err != nil {
		return Result{}, err
	}
	if _, err = tx.Exec(`INSERT INTO brief_operations(operation_id, authorization_id, account_jid, store_binding, request_digest, kind, state, native_id)
		VALUES(?,?,?,?,?,?,?,?)`, req.OperationID, req.AuthorizationID, req.AccountJID, req.StoreBinding, digest, req.Kind, initialState, nativeID); err != nil {
		return Result{}, fmt.Errorf("authorization already consumed or operation invalid: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return Result{}, err
	}
	return Result{OperationID: req.OperationID, State: initialState, RequestDigest: digest, NativeID: nativeID, Fresh: true}, nil
}

// MarkStarted commits the upload fact and the boundary immediately before a
// native message dispatch. The callback must be the last step before SendMessage.
func (l *Ledger) MarkStarted(operationID string, uploadFact []byte) error {
	if !json.Valid(uploadFact) || len(uploadFact) > 64*1024 {
		return fmt.Errorf("invalid upload fact")
	}
	result, err := l.db.Exec(`UPDATE brief_operations SET state='started',upload_fact=? WHERE operation_id=? AND state='uploading'`, uploadFact, operationID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("upload phase not active")
	}
	return nil
}

func (l *Ledger) Acknowledge(operationID, nativeID string, envelope []byte) error {
	if nativeID == "" || !json.Valid(envelope) {
		return fmt.Errorf("verified native ID and JSON envelope required")
	}
	tx, err := l.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var state, savedNative string
	var savedEnvelope []byte
	if err = tx.QueryRow(`SELECT state,native_id,envelope FROM brief_operations WHERE operation_id=?`, operationID).Scan(&state, &savedNative, &savedEnvelope); err != nil {
		return err
	}
	if state == "acknowledged" {
		if savedNative != nativeID || string(savedEnvelope) != string(envelope) {
			return fmt.Errorf("conflicting acknowledgement")
		}
		return nil
	}
	if state != "started" || (savedNative != "" && savedNative != nativeID) {
		return fmt.Errorf("acknowledgement does not match started operation")
	}
	if _, err = tx.Exec(`UPDATE brief_operations SET state='acknowledged',native_id=?,envelope=? WHERE operation_id=?`, nativeID, envelope, operationID); err != nil {
		return err
	}
	return tx.Commit()
}

// Reason codes a failed-before-dispatch receipt may carry. They hold no
// identifiers, so they may cross the protocol boundary as they are.
const (
	ReasonPreDispatchFailed = "pre-dispatch-failed"
	ReasonTargetUnavailable = "target-unavailable"
)

var allowedFailureReasons = map[string]bool{ReasonPreDispatchFailed: true, ReasonTargetUnavailable: true}

func (l *Ledger) FailBeforeDispatchReason(operationID, reason string) error {
	if !allowedFailureReasons[reason] {
		return fmt.Errorf("unsupported failure reason")
	}
	result, err := l.db.Exec(`UPDATE brief_operations SET state='failed-before-dispatch', reason=? WHERE operation_id=? AND state IN ('started','uploading')`, reason, operationID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("operation is not awaiting dispatch")
	}
	return nil
}

func (l *Ledger) Status(operationID string) (Result, error) {
	var r Result
	var envelope []byte
	err := l.db.QueryRow(`SELECT operation_id,request_digest,state,native_id,envelope,coalesce(reason,'') FROM brief_operations WHERE operation_id=?`, operationID).
		Scan(&r.OperationID, &r.RequestDigest, &r.State, &r.NativeID, &envelope, &r.Reason)
	if err != nil {
		return Result{}, err
	}
	r.Envelope = json.RawMessage(envelope)
	if r.State == "started" {
		r.State = "uncertain"
	}
	return r, nil
}

func (l *Ledger) StatusBound(operationID, accountJID, storeBinding string) (Result, error) {
	var actualAccount, actualStore string
	if err := l.db.QueryRow(`SELECT account_jid, store_binding FROM brief_store_binding WHERE singleton=1`).Scan(&actualAccount, &actualStore); err != nil {
		return Result{}, err
	}
	if actualAccount != accountJID || actualStore != storeBinding {
		return Result{}, fmt.Errorf("account or store binding mismatch")
	}
	return l.Status(operationID)
}

// LookupRequest is for an offline replay of an existing operation. Unlike a
// bare status lookup it requires the original consumed authorization too.
func (l *Ledger) LookupRequest(req Request) (Result, error) {
	if err := req.ValidateReplay(); err != nil {
		return Result{}, err
	}
	digest, err := req.Digest()
	if err != nil {
		return Result{}, err
	}
	var auth, account, store, savedDigest string
	err = l.db.QueryRow(`SELECT authorization_id,account_jid,store_binding,request_digest FROM brief_operations WHERE operation_id=?`, req.OperationID).
		Scan(&auth, &account, &store, &savedDigest)
	if err != nil {
		return Result{}, err
	}
	if auth != req.AuthorizationID || account != req.AccountJID || store != req.StoreBinding || savedDigest != digest {
		return Result{}, fmt.Errorf("operation replay binding mismatch")
	}
	return l.StatusBound(req.OperationID, req.AccountJID, req.StoreBinding)
}
