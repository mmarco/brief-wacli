package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
)

// LocalEraseParams names one message by its natural key. ChatJIDs holds the
// canonical chat JID and any alias (phone-number or LID form) of the same chat.
type LocalEraseParams struct {
	ChatJIDs []string
	MsgID    string
	// InTx runs first inside the erase transaction; an error rolls back the
	// whole erase. Brief's extension tables use it to refuse or redact in the
	// same transaction.
	InTx func(*sql.Tx) error
}

type LocalEraseResult struct {
	// Erased is true when a stored, not yet purged copy was erased by this call.
	Erased bool
	// MediaPaths are the recorded local media paths read before the purge
	// cleared them. The caller deletes the files after commit.
	MediaPaths []string
}

const (
	erasedQuotePlaceholder    = "message"
	erasedMessagePlaceholder  = "(message)"
	erasedReactionDisplaySQL  = `CASE WHEN TRIM(COALESCE(reaction_emoji, '')) = '' THEN 'Reacted to message' ELSE 'Reacted ' || TRIM(reaction_emoji) || ' to message' END`
	erasedReplyPrefix         = "> " + erasedQuotePlaceholder + "\n"
	staleReplyDisplayWhereSQL = `display_text LIKE '> %' AND substr(display_text, 1, 10) != ('> message' || char(10))`
)

// EraseMessageLocally erases one message from this store without contacting
// WhatsApp: it tombstones the row (keeping WhatsApp's own deletion evidence),
// purges its payload, records a suppression row for every chat key (also when
// no row exists) so later sync, history sync and backfill store nothing, and
// replaces the copies of its text that replies and reactions carry. Freed
// SQLite pages and FTS entries are overwritten (secure delete).
func (d *DB) EraseMessageLocally(ctx context.Context, p LocalEraseParams) (LocalEraseResult, error) {
	keys, msgID, err := normalizeEraseKey(p.ChatJIDs, p.MsgID)
	if err != nil {
		return LocalEraseResult{}, err
	}
	conn, err := d.sql.Conn(ctx)
	if err != nil {
		return LocalEraseResult{}, err
	}
	defer conn.Close()
	// secure_delete is per connection and cannot change inside a transaction.
	if _, err := conn.ExecContext(ctx, `PRAGMA secure_delete=ON`); err != nil {
		return LocalEraseResult{}, err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return LocalEraseResult{}, err
	}
	defer tx.Rollback()
	if p.InTx != nil {
		if err := p.InTx(tx); err != nil {
			return LocalEraseResult{}, err
		}
	}
	if d.ftsEnabled {
		// Persistent per index: deletes remove entries in place instead of
		// leaving the old terms behind delete markers.
		if _, err := tx.ExecContext(ctx, `INSERT INTO messages_fts(messages_fts, rank) VALUES('secure-delete', 1)`); err != nil {
			return LocalEraseResult{}, err
		}
	}
	var result LocalEraseResult
	if result.MediaPaths, err = localMediaPathsTx(ctx, tx, keys, msgID); err != nil {
		return LocalEraseResult{}, err
	}
	now := nowUTC().Unix()
	for _, chat := range keys {
		var deletedAt, purgedAt sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT deleted_at, payload_purged_at FROM messages WHERE chat_jid = ? AND msg_id = ?`, chat, msgID).Scan(&deletedAt, &purgedAt)
		switch {
		case err == sql.ErrNoRows:
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO message_payload_purges(chat_jid, msg_id, purged_at, deleted_at, deletion_reason)
				VALUES(?, ?, ?, ?, ?)
				ON CONFLICT(chat_jid, msg_id) DO UPDATE SET
					purged_at = min(message_payload_purges.purged_at, excluded.purged_at),
					deleted_at = min(message_payload_purges.deleted_at, excluded.deleted_at),
					deletion_reason = COALESCE(NULLIF(message_payload_purges.deletion_reason, ''), excluded.deletion_reason)
			`, chat, msgID, now, now, MessageDeletionReasonBriefLocalErase); err != nil {
				return LocalEraseResult{}, err
			}
			continue
		case err != nil:
			return LocalEraseResult{}, err
		}
		if !purgedAt.Valid {
			result.Erased = true
		}
		if !deletedAt.Valid {
			// A local tombstone only; WhatsApp's own revoke or delete-for-me
			// reason is kept when the message already carries one.
			if _, err := tx.ExecContext(ctx, `UPDATE messages SET deleted_at = ?, deletion_reason = ? WHERE chat_jid = ? AND msg_id = ?`, now, MessageDeletionReasonBriefLocalErase, chat, msgID); err != nil {
				return LocalEraseResult{}, err
			}
		}
		if err := purgeMessageTx(tx, chat, msgID); err != nil {
			return LocalEraseResult{}, err
		}
	}
	if err := redactDerivedCopiesTx(ctx, tx, keys, msgID); err != nil {
		return LocalEraseResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return LocalEraseResult{}, err
	}
	return result, nil
}

// LocalEraseHolders re-reads every place EraseMessageLocally clears and
// returns how many still hold the message. extra adds holders outside the
// store schema (Brief's extension tables) in the same read.
func (d *DB) LocalEraseHolders(ctx context.Context, chatJIDs []string, msgID string, extra func(*sql.Tx) (int, error)) (int, error) {
	keys, msgID, err := normalizeEraseKey(chatJIDs, msgID)
	if err != nil {
		return 0, err
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	total := 0
	count := func(query string, args ...any) error {
		var n int
		if err := tx.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
			return err
		}
		total += n
		return nil
	}
	for _, chat := range keys {
		checks := []struct {
			query string
			args  []any
		}{
			{`SELECT count(*) FROM messages WHERE chat_jid = ? AND msg_id = ? AND (
				payload_purged_at IS NULL OR deleted_at IS NULL
				OR COALESCE(text, '') != '' OR COALESCE(display_text, '') != '' OR COALESCE(media_caption, '') != ''
				OR COALESCE(filename, '') != '' OR COALESCE(chat_name, '') != '' OR COALESCE(sender_name, '') != ''
				OR COALESCE(mime_type, '') != '' OR COALESCE(direct_path, '') != '' OR media_key IS NOT NULL
				OR COALESCE(local_path, '') != '' OR buttons IS NOT NULL OR COALESCE(quoted_msg_id, '') != ''
				OR COALESCE(reaction_emoji, '') != '')`, []any{chat, msgID}},
			{`SELECT CASE WHEN EXISTS (SELECT 1 FROM message_payload_purges WHERE chat_jid = ? AND msg_id = ?) THEN 0 ELSE 1 END`, []any{chat, msgID}},
			{`SELECT count(*) FROM poll_votes WHERE chat_jid = ? AND (poll_msg_id = ? OR vote_msg_id = ?)`, []any{chat, msgID, msgID}},
			{`SELECT count(*) FROM polls WHERE chat_jid = ? AND msg_id = ?`, []any{chat, msgID}},
			{`SELECT count(*) FROM starred WHERE chat_jid = ? AND msg_id = ?`, []any{chat, msgID}},
			{`SELECT count(*) FROM message_local_media_aliases WHERE chat_jid = ? AND msg_id = ?`, []any{chat, msgID}},
			{`SELECT count(*) FROM message_locations WHERE chat_jid = ? AND msg_id = ?`, []any{chat, msgID}},
			{`SELECT count(*) FROM messages WHERE chat_jid = ? AND quoted_msg_id = ? AND ` + staleReplyDisplayWhereSQL, []any{chat, msgID}},
			{`SELECT count(*) FROM messages WHERE chat_jid = ? AND reaction_to_id = ? AND display_text IS NOT NULL AND display_text != ` + erasedReactionDisplaySQL, []any{chat, msgID}},
		}
		if d.ftsEnabled {
			checks = append(checks, struct {
				query string
				args  []any
			}{`SELECT count(*) FROM messages_fts WHERE rowid IN (SELECT rowid FROM messages WHERE chat_jid = ? AND msg_id = ?)`, []any{chat, msgID}})
		}
		for _, c := range checks {
			if err := count(c.query, c.args...); err != nil {
				return 0, err
			}
		}
	}
	if extra != nil {
		n, err := extra(tx)
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// CheckpointTruncate tries one WAL checkpoint that also empties the WAL file.
// busy reports that a reader kept part of the WAL in use.
func (d *DB) CheckpointTruncate(ctx context.Context) (bool, error) {
	var busy, logFrames, checkpointed int
	if err := d.sql.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &checkpointed); err != nil {
		return false, err
	}
	return busy != 0, nil
}

func normalizeEraseKey(chatJIDs []string, msgID string) ([]string, string, error) {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return nil, "", fmt.Errorf("message ID is required")
	}
	seen := map[string]bool{}
	var keys []string
	for _, chat := range chatJIDs {
		chat = strings.TrimSpace(chat)
		if chat == "" || seen[chat] {
			continue
		}
		seen[chat] = true
		keys = append(keys, chat)
	}
	if len(keys) == 0 {
		return nil, "", fmt.Errorf("chat JID is required")
	}
	return keys, msgID, nil
}

func localMediaPathsTx(ctx context.Context, tx *sql.Tx, keys []string, msgID string) ([]string, error) {
	seen := map[string]bool{}
	var paths []string
	for _, chat := range keys {
		rows, err := tx.QueryContext(ctx, `
			SELECT local_path FROM messages WHERE chat_jid = ? AND msg_id = ? AND COALESCE(local_path, '') != ''
			UNION
			SELECT local_path FROM message_local_media_aliases WHERE chat_jid = ? AND msg_id = ? AND COALESCE(local_path, '') != ''
		`, chat, msgID, chat, msgID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var path string
			if err := rows.Scan(&path); err != nil {
				rows.Close()
				return nil, err
			}
			if !seen[path] {
				seen[path] = true
				paths = append(paths, path)
			}
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	sort.Strings(paths)
	return paths, nil
}

// redactDerivedCopiesTx replaces the erased message's text where other rows
// copied it: a reply's display text begins "> <quoted text>\n" and a
// reaction's reads "Reacted <emoji> to <target text>". The rows' own content
// is kept; the FTS triggers re-index the new display text.
func redactDerivedCopiesTx(ctx context.Context, tx *sql.Tx, keys []string, msgID string) error {
	for _, chat := range keys {
		rows, err := tx.QueryContext(ctx, `SELECT rowid, COALESCE(text, ''), display_text, COALESCE(media_type, '') FROM messages WHERE chat_jid = ? AND quoted_msg_id = ? AND `+staleReplyDisplayWhereSQL, chat, msgID)
		if err != nil {
			return err
		}
		type replyRow struct {
			rowid   int64
			display string
		}
		var replies []replyRow
		for rows.Next() {
			var r replyRow
			var text, mediaType string
			if err := rows.Scan(&r.rowid, &text, &r.display, &mediaType); err != nil {
				rows.Close()
				return err
			}
			r.display = erasedReplyDisplay(r.display, text, mediaType)
			replies = append(replies, r)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, r := range replies {
			if _, err := tx.ExecContext(ctx, `UPDATE messages SET display_text = ? WHERE rowid = ?`, r.display, r.rowid); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE messages SET display_text = `+erasedReactionDisplaySQL+` WHERE chat_jid = ? AND reaction_to_id = ? AND display_text IS NOT NULL AND display_text != `+erasedReactionDisplaySQL, chat, msgID); err != nil {
			return err
		}
	}
	return nil
}

// erasedReplyDisplay keeps the reply's own part (its text, its media label, or
// the empty-message placeholder; see app.buildDisplayText) and replaces the
// quoted text, which may span several lines, with a fixed placeholder.
func erasedReplyDisplay(display, text, mediaType string) string {
	base := erasedMessagePlaceholder
	own := strings.TrimSpace(text)
	switch {
	case strings.TrimSpace(mediaType) != "":
		if i := strings.LastIndex(display, "\n"); i >= 0 && strings.HasPrefix(display[i+1:], "Sent ") {
			base = display[i+1:]
		}
	case own != "" && strings.HasSuffix(display, "\n"+own):
		base = own
	}
	return erasedReplyPrefix + base
}
