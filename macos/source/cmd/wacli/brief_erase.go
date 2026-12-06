package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/openclaw/wacli/internal/briefops"
	"github.com/openclaw/wacli/internal/pathutil"
	"github.com/openclaw/wacli/internal/sqliteutil"
	"github.com/openclaw/wacli/internal/store"
	"github.com/spf13/cobra"
	"go.mau.fi/whatsmeow/types"
)

// briefEraseRequest names one message of the linked account's own store.
type briefEraseRequest struct {
	ProtocolVersion int    `json:"protocolVersion"`
	AccountJID      string `json:"accountJid"`
	StoreBinding    string `json:"storeBinding"`
	ChatJID         string `json:"chatJid"`
	MessageID       string `json:"messageId"`
}

// briefEraseResult is the command's one output line. remaining is always 0 on
// success: any holder left is an error exit instead.
type briefEraseResult struct {
	Erased     bool   `json:"erased"`
	Remaining  int    `json:"remaining"`
	Checkpoint string `json:"checkpoint"`
}

// briefEraseResolver is the only session-derived input of an erase: the
// chat's other JID form (phone number or LID), read from local state.
type briefEraseResolver interface {
	ResolvePNToLID(context.Context, types.JID) types.JID
	ResolveLIDToPN(context.Context, types.JID) types.JID
}

type briefEraseEnv struct {
	storeDir  string
	db        *store.DB
	linkedJID string
	resolver  briefEraseResolver
}

func (r briefEraseRequest) validate() (types.JID, error) {
	if r.ProtocolVersion != 1 {
		return types.EmptyJID, fmt.Errorf("unsupported brief protocol version")
	}
	for _, v := range []string{r.AccountJID, r.StoreBinding, r.ChatJID, r.MessageID} {
		if strings.TrimSpace(v) == "" || v != strings.TrimSpace(v) || len(v) > 256 || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return types.EmptyJID, fmt.Errorf("invalid erase request")
		}
	}
	chat, err := types.ParseJID(r.ChatJID)
	if err != nil || chat.User == "" || chat.String() != r.ChatJID {
		return types.EmptyJID, fmt.Errorf("invalid erase chat")
	}
	return chat, nil
}

func newBriefEraseMessageCmd(flags *rootFlags) *cobra.Command {
	return &cobra.Command{Use: "erase-message", Args: cobra.NoArgs, RunE: safeBriefRun(func(cmd *cobra.Command, _ []string) error {
		if err := flags.requireWritable(); err != nil {
			return err
		}
		var req briefEraseRequest
		if err := decodeBriefJSON(cmd.InOrStdin(), &req); err != nil {
			return err
		}
		if _, err := req.validate(); err != nil {
			return err
		}
		ctx, cancel := withTimeout(cmd.Context(), flags)
		defer cancel()
		// Exclusive store lock: no sync, send or media download runs meanwhile.
		a, lk, err := newApp(ctx, flags, true, false)
		if err != nil {
			return err
		}
		defer closeApp(a, lk)
		// The linked account is read from session.db without constructing a
		// WhatsApp client; the erase never connects.
		authed, linked, _, err := readOnlyAuthStatus(a.StoreDir())
		if err != nil {
			return err
		}
		if !authed || linked != req.AccountJID {
			return briefops.ErrStoreBindingMismatch
		}
		resolver, err := a.ReadOnlyResolver()
		if err != nil {
			return err
		}
		result, err := runBriefErase(ctx, briefEraseEnv{storeDir: a.StoreDir(), db: a.DB(), linkedJID: linked, resolver: resolver}, req)
		if err != nil {
			return err
		}
		return writeBriefResult(cmd.OutOrStdout(), result)
	})}
}

// runBriefErase erases one message from the store offline, then re-reads
// every holder. The caller holds the store lock.
func runBriefErase(ctx context.Context, env briefEraseEnv, req briefEraseRequest) (briefEraseResult, error) {
	chat, err := req.validate()
	if err != nil {
		return briefEraseResult{}, err
	}
	if env.linkedJID == "" || env.linkedJID != req.AccountJID {
		return briefEraseResult{}, briefops.ErrStoreBindingMismatch
	}
	keys := briefEraseChatKeys(ctx, chat, env.resolver)
	msgID := req.MessageID
	res, err := env.db.EraseMessageLocally(ctx, store.LocalEraseParams{
		ChatJIDs: keys,
		MsgID:    msgID,
		InTx: func(tx *sql.Tx) error {
			return briefops.EraseMessageInTx(tx, req.AccountJID, req.StoreBinding, msgID)
		},
	})
	if err != nil {
		return briefEraseResult{}, err
	}
	// Files and session.db go after commit: a crash leaves an orphan file or
	// retry row that a rerun removes, never a row pointing at a deleted file.
	targets := briefEraseMediaTargets(env.storeDir, keys, msgID, res.MediaPaths)
	walkBriefEraseMedia(targets, true)
	if err := eraseBriefRetryBuffer(ctx, env.storeDir, keys, msgID); err != nil {
		return briefEraseResult{}, err
	}
	busy, err := env.db.CheckpointTruncate(ctx)
	if err != nil {
		return briefEraseResult{}, err
	}
	remaining, err := env.db.LocalEraseHolders(ctx, keys, msgID, func(tx *sql.Tx) (int, error) {
		return briefops.EraseHolders(tx, msgID)
	})
	if err != nil {
		return briefEraseResult{}, err
	}
	remaining += walkBriefEraseMedia(targets, false)
	retry, err := briefRetryBufferHolders(ctx, env.storeDir, keys, msgID)
	if err != nil {
		return briefEraseResult{}, err
	}
	remaining += retry
	if remaining != 0 {
		return briefEraseResult{}, fmt.Errorf("erase incomplete")
	}
	checkpoint := "truncated"
	if busy {
		checkpoint = "busy"
	}
	return briefEraseResult{Erased: res.Erased, Remaining: 0, Checkpoint: checkpoint}, nil
}

// briefEraseChatKeys returns the canonical chat JID first, then its
// phone-number or LID alias when the local session knows one.
func briefEraseChatKeys(ctx context.Context, chat types.JID, resolver briefEraseResolver) []string {
	keys := []string{chat.String()}
	if resolver == nil {
		return keys
	}
	var alias types.JID
	switch chat.Server {
	case types.DefaultUserServer:
		alias = resolver.ResolvePNToLID(ctx, chat)
	case types.HiddenUserServer:
		alias = resolver.ResolveLIDToPN(ctx, chat)
	default:
		return keys
	}
	if !alias.IsEmpty() && alias.User != "" {
		if s := alias.ToNonAD().String(); s != keys[0] {
			keys = append(keys, s)
		}
	}
	return keys
}

// briefEraseMediaTarget is a path relative to <store>/media.
type briefEraseMediaTarget struct {
	root string
	rel  []string
}

// briefEraseMediaTargets collects the message's media directory under every
// chat key (where wacli downloads to) and each recorded path inside
// <store>/media. Recorded paths outside the store are not the helper's files
// and are left alone.
func briefEraseMediaTargets(storeDir string, keys []string, msgID string, recorded []string) []briefEraseMediaTarget {
	root := filepath.Join(storeDir, "media")
	roots := []string{root}
	if real, err := filepath.EvalSymlinks(storeDir); err == nil && filepath.Join(real, "media") != root {
		roots = append(roots, filepath.Join(real, "media"))
	}
	var targets []briefEraseMediaTarget
	for _, key := range keys {
		targets = append(targets, briefEraseMediaTarget{root: root, rel: []string{pathutil.SanitizeSegment(key), pathutil.SanitizeSegment(msgID)}})
	}
	for _, p := range recorded {
		for _, r := range roots {
			rel, err := filepath.Rel(r, filepath.Clean(p))
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
				continue
			}
			targets = append(targets, briefEraseMediaTarget{root: root, rel: strings.Split(rel, string(filepath.Separator))})
			break
		}
	}
	return targets
}

// walkBriefEraseMedia removes (or, with remove false, only counts) the files
// under each target without following a symbolic link anywhere: a link, a
// non-regular file or a failed removal is a holder left in place.
func walkBriefEraseMedia(targets []briefEraseMediaTarget, remove bool) int {
	left := 0
	for _, t := range targets {
		left += walkBriefEraseTarget(t, remove)
	}
	return left
}

func walkBriefEraseTarget(t briefEraseMediaTarget, remove bool) int {
	info, err := os.Lstat(t.root)
	if errors.Is(err, fs.ErrNotExist) {
		return 0
	}
	if err != nil || !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
		return 1
	}
	cur := t.root
	parents := []string{}
	for i, part := range t.rel {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return 0
		}
		if err != nil || info.Mode()&fs.ModeSymlink != 0 {
			return 1
		}
		if i < len(t.rel)-1 {
			if !info.IsDir() {
				return 1
			}
			parents = append(parents, cur)
			continue
		}
		left := walkBriefEraseEntry(cur, info, remove)
		if remove {
			// Remove now-empty parents up to, not including, <store>/media.
			for j := len(parents) - 1; j >= 0; j-- {
				if os.Remove(parents[j]) != nil {
					break
				}
			}
		}
		return left
	}
	return 0
}

func walkBriefEraseEntry(path string, info fs.FileInfo, remove bool) int {
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		return 1
	case info.Mode().IsRegular():
		if !remove || os.Remove(path) != nil {
			return 1
		}
		return 0
	case info.IsDir():
		entries, err := os.ReadDir(path)
		if err != nil {
			return 1
		}
		left := 0
		for _, entry := range entries {
			child := filepath.Join(path, entry.Name())
			childInfo, err := os.Lstat(child)
			if err != nil {
				left++
				continue
			}
			left += walkBriefEraseEntry(child, childInfo, remove)
		}
		if remove && left == 0 {
			if os.Remove(path) != nil {
				return 1
			}
		}
		return left
	default:
		return 1
	}
}

// eraseBriefRetryBuffer deletes whatsmeow's plaintext copy of a message this
// device sent (kept 7 days to answer retry receipts). It touches no other
// session.db row; a store without the table has nothing to delete.
func eraseBriefRetryBuffer(ctx context.Context, storeDir string, keys []string, msgID string) error {
	path := filepath.Join(storeDir, "session.db")
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if strings.ContainsAny(path, "?#") {
		return fmt.Errorf("invalid session path")
	}
	db, err := sql.Open("sqlite3", sqliteutil.FileURI(path, "_busy_timeout=5000"))
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var tables int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='whatsmeow_retry_buffer'`).Scan(&tables); err != nil || tables == 0 {
		return err
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA secure_delete=ON`); err != nil {
		return err
	}
	query, args := briefRetryBufferWhere(keys, msgID)
	if _, err := conn.ExecContext(ctx, `DELETE FROM whatsmeow_retry_buffer WHERE `+query, args...); err != nil {
		return err
	}
	// Best effort: move the deleted pages out of session.db's WAL now.
	var busy, logFrames, checkpointed int
	_ = conn.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &checkpointed)
	return nil
}

func briefRetryBufferHolders(ctx context.Context, storeDir string, keys []string, msgID string) (int, error) {
	path := filepath.Join(storeDir, "session.db")
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if strings.ContainsAny(path, "?#") {
		return 0, fmt.Errorf("invalid session path")
	}
	db, err := sql.Open("sqlite3", sqliteutil.FileURI(path, "mode=ro&_query_only=1&_busy_timeout=5000"))
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var tables int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='whatsmeow_retry_buffer'`).Scan(&tables); err != nil || tables == 0 {
		return 0, err
	}
	query, args := briefRetryBufferWhere(keys, msgID)
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM whatsmeow_retry_buffer WHERE `+query, args...).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

func briefRetryBufferWhere(keys []string, msgID string) (string, []any) {
	args := []any{msgID}
	marks := make([]string, 0, len(keys))
	for _, key := range keys {
		marks = append(marks, "?")
		args = append(args, key)
	}
	return "message_id = ? AND chat_jid IN (" + strings.Join(marks, ",") + ")", args
}
