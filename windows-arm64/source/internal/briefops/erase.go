package briefops

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// Fixed refusal codes of `brief erase-message`. They carry no identifiers.
var (
	ErrSendUnsettled        = errors.New("send-unsettled")
	ErrStoreBindingMismatch = errors.New("store-binding-mismatch")
)

// EraseMessageInTx runs inside the store's local erase transaction. It never
// creates the extension: a store without it has nothing to check or redact.
// A bound store must match the request's account and binding. A send of this
// message whose outcome is unsettled is refused, so its recovery evidence is
// kept. A settled operation keeps its identity, state, native ID and reason;
// only the copy of the sent message (envelope.wireMessage) and the uploaded
// file's media keys (upload_fact) are cleared.
func EraseMessageInTx(tx *sql.Tx, accountJID, storeBinding, nativeID string) error {
	present, err := extensionPresent(tx)
	if err != nil || !present {
		return err
	}
	var boundAccount, boundStore string
	err = tx.QueryRow(`SELECT account_jid, store_binding FROM brief_store_binding WHERE singleton=1`).Scan(&boundAccount, &boundStore)
	switch {
	case err == nil:
		if boundAccount != accountJID || boundStore != storeBinding {
			return ErrStoreBindingMismatch
		}
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	var unsettled int
	if err := tx.QueryRow(`SELECT count(*) FROM brief_operations WHERE native_id = ? AND state IN ('uploading','started')`, nativeID).Scan(&unsettled); err != nil {
		return err
	}
	if unsettled != 0 {
		return ErrSendUnsettled
	}
	rows, err := tx.Query(`SELECT operation_id, envelope FROM brief_operations WHERE native_id = ? AND (upload_fact IS NOT NULL OR envelope IS NOT NULL)`, nativeID)
	if err != nil {
		return err
	}
	type redaction struct {
		id       string
		envelope []byte
	}
	var redactions []redaction
	for rows.Next() {
		var r redaction
		if err := rows.Scan(&r.id, &r.envelope); err != nil {
			rows.Close()
			return err
		}
		if r.envelope, err = withoutWireMessage(r.envelope); err != nil {
			rows.Close()
			return err
		}
		redactions = append(redactions, r)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, r := range redactions {
		if _, err := tx.Exec(`UPDATE brief_operations SET envelope = ?, upload_fact = NULL WHERE operation_id = ?`, r.envelope, r.id); err != nil {
			return err
		}
	}
	return nil
}

// EraseHolders counts Brief operation rows that still hold a copy of the
// message's content.
func EraseHolders(tx *sql.Tx, nativeID string) (int, error) {
	present, err := extensionPresent(tx)
	if err != nil || !present {
		return 0, err
	}
	rows, err := tx.Query(`SELECT envelope, upload_fact IS NOT NULL FROM brief_operations WHERE native_id = ?`, nativeID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	holders := 0
	for rows.Next() {
		var envelope []byte
		var hasFact bool
		if err := rows.Scan(&envelope, &hasFact); err != nil {
			return 0, err
		}
		if hasFact {
			holders++
		}
		if envelope != nil {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(envelope, &fields); err != nil {
				return 0, err
			}
			if _, ok := fields["wireMessage"]; ok {
				holders++
			}
		}
	}
	return holders, rows.Err()
}

func withoutWireMessage(envelope []byte) ([]byte, error) {
	if envelope == nil {
		return nil, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(envelope, &fields); err != nil || fields == nil {
		return nil, fmt.Errorf("unreadable operation envelope")
	}
	if _, ok := fields["wireMessage"]; !ok {
		return envelope, nil
	}
	delete(fields, "wireMessage")
	return json.Marshal(fields)
}

// extensionPresent applies Open's version rule without creating anything.
func extensionPresent(tx *sql.Tx) (bool, error) {
	var versioned, other int
	if err := tx.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='brief_schema_migrations'`).Scan(&versioned); err != nil {
		return false, err
	}
	if versioned == 0 {
		if err := tx.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name LIKE 'brief_%'`).Scan(&other); err != nil {
			return false, err
		}
		if other != 0 {
			return false, fmt.Errorf("unversioned brief extension")
		}
		return false, nil
	}
	var count, version int
	if err := tx.QueryRow(`SELECT count(*), coalesce(max(version),0) FROM brief_schema_migrations`).Scan(&count, &version); err != nil || count != 1 || version != 1 {
		return false, fmt.Errorf("unsupported brief schema version")
	}
	return true, nil
}
