package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	appPkg "github.com/openclaw/wacli/internal/app"
	"github.com/openclaw/wacli/internal/sqliteutil"
	"go.mau.fi/whatsmeow/types"
)

func readOnlyAuthStatus(storeDir string) (bool, string, string, error) {
	revoked, err := appPkg.SessionRevoked(storeDir)
	if err != nil {
		return false, "", "", err
	}
	if revoked {
		return false, "", "", nil
	}
	sessionPath := filepath.Join(storeDir, "session.db")
	if _, err := os.Stat(sessionPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, "", "", nil
		}
		return false, "", "", err
	}
	if strings.ContainsAny(sessionPath, "?#") {
		return false, "", "", fmt.Errorf("session path must not contain '?' or '#'")
	}
	db, err := sql.Open("sqlite3", readOnlySessionSQLiteURI(sessionPath))
	if err != nil {
		return false, "", "", fmt.Errorf("open session db: %w", err)
	}
	defer db.Close()
	tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, "", "", fmt.Errorf("read auth status: %w", err)
	}
	defer tx.Rollback()

	var jid string
	err = tx.QueryRow("SELECT jid FROM whatsmeow_device LIMIT 1").Scan(&jid)
	switch {
	case err == nil:
		jid = strings.TrimSpace(jid)
		if jid == "" {
			return false, "", "", nil
		}
		parsed, err := types.ParseJID(jid)
		if err != nil {
			return false, "", "", fmt.Errorf("parse auth JID: %w", err)
		}
		linkedLID := ""
		if parsed.Server == types.DefaultUserServer && parsed.User != "" {
			linkedLID = readOnlyOwnLID(tx, jid)
		}
		return true, parsed.ToNonAD().String(), linkedLID, nil
	case errors.Is(err, sql.ErrNoRows):
		return false, "", "", nil
	default:
		return false, "", "", fmt.Errorf("read auth status: %w", err)
	}
}

// readOnlyOwnLID accepts only one authenticated device row. An absent legacy lid
// column or any ambiguous row set leaves the optional identity unknown.
func readOnlyOwnLID(tx *sql.Tx, authJID string) string {
	rows, err := tx.Query("SELECT jid, lid FROM whatsmeow_device LIMIT 2")
	if err != nil {
		return ""
	}
	defer rows.Close()
	if !rows.Next() {
		return ""
	}
	var rowJID string
	var rowLID sql.NullString
	if err := rows.Scan(&rowJID, &rowLID); err != nil || strings.TrimSpace(rowJID) != authJID {
		return ""
	}
	if rows.Next() || rows.Err() != nil || !rowLID.Valid {
		return ""
	}
	lid := strings.TrimSpace(rowLID.String)
	parsed, err := types.ParseJID(lid)
	if err != nil || parsed.Server != types.HiddenUserServer || parsed.RawAgent != 0 || parsed.Integrator != 0 || parsed.User == "" || strings.Trim(parsed.User, "0123456789") != "" || parsed.String() != lid {
		return ""
	}
	return parsed.ToNonAD().String()
}

func readOnlySessionSQLiteURI(path string) string {
	params := "mode=ro&_query_only=1&_busy_timeout=5000"
	if !sqliteSessionSidecarsExist(path) {
		params += "&immutable=1"
	}
	return sqliteutil.FileURI(path, params)
}

func sqliteSessionSidecarsExist(path string) bool {
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		if _, err := os.Stat(path + suffix); err == nil {
			return true
		}
	}
	return false
}
