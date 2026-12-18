package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math"
)

const (
	forkPageLimit   = 10
	forkCursorBytes = 8 + 16 // Creation timestamp followed by the 16-byte branch ID.
)

var errForkCursor = errors.New("invalid fork cursor")

type forkPage struct {
	Items      []forkDetails `json:"items"`
	NextCursor string        `json:"next_cursor"`
}

func parseForkCursor(cursor string) (float64, string, error) {
	encoding := base64.RawURLEncoding.Strict()
	if len(cursor) != encoding.EncodedLen(forkCursorBytes) {
		return 0, "", errForkCursor
	}
	data, err := encoding.DecodeString(cursor)
	if err != nil || len(data) != forkCursorBytes {
		return 0, "", errForkCursor
	}
	at := math.Float64frombits(binary.BigEndian.Uint64(data[:8]))
	if at <= 0 || math.IsNaN(at) || math.IsInf(at, 0) {
		return 0, "", errForkCursor
	}
	return at, hex.EncodeToString(data[8:]), nil
}

func formatForkCursor(details forkDetails) (string, error) {
	var data [forkCursorBytes]byte
	if len(details.ID) != hex.EncodedLen(len(data)-8) {
		return "", errForkCursor
	}
	binary.BigEndian.PutUint64(data[:8], math.Float64bits(details.CreatedAt))
	if n, err := hex.Decode(data[8:], []byte(details.ID)); err != nil || n != len(data)-8 {
		return "", errForkCursor
	}
	return base64.RawURLEncoding.EncodeToString(data[:]), nil
}

func (s chatStore) listForks(ctx context.Context, userID, originID, messageID, cursor string) (forkPage, error) {
	query := forkDetailsQuery + ` WHERE f.user_id = ? AND f.origin_conversation_id = ? AND f.origin_message_id = ?`
	args := []any{userID, originID, messageID}
	if cursor != "" {
		at, id, err := parseForkCursor(cursor)
		if err != nil {
			return forkPage{}, err
		}
		query += ` AND (f.created_at < ? OR (f.created_at = ? AND f.conversation_id < ?))`
		args = append(args, at, at, id)
	}
	query += ` ORDER BY f.created_at DESC, f.conversation_id DESC LIMIT ?`
	args = append(args, forkPageLimit+1)

	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return forkPage{}, err
	}
	defer tx.Rollback()
	var owner, origin, message, messageOrigin, role string
	if err := tx.QueryRowContext(ctx, `
		SELECT o.user_id, o.id, m.id, m.conversation_id, m.role
		FROM conversations o JOIN messages m ON m.conversation_id = o.id
		WHERE o.user_id = ? AND o.id = ? AND m.id = ? AND m.role = 'assistant'`, userID, originID, messageID).Scan(
		&owner, &origin, &message, &messageOrigin, &role); err != nil {
		return forkPage{}, err
	}
	if owner != userID || origin != originID || message != messageID || messageOrigin != originID || role != "assistant" {
		return forkPage{}, sql.ErrNoRows
	}

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return forkPage{}, err
	}
	defer rows.Close()
	page := forkPage{Items: make([]forkDetails, 0, forkPageLimit)}
	for rows.Next() {
		if len(page.Items) == forkPageLimit {
			page.NextCursor, err = formatForkCursor(page.Items[forkPageLimit-1])
			if err != nil {
				return forkPage{}, err
			}
			break
		}
		details, _, err := scanForkDetails(rows, userID)
		if err != nil {
			return forkPage{}, err
		}
		if details.OriginConversationID != originID || details.OriginMessageID != messageID || !details.OriginAvailable {
			return forkPage{}, sql.ErrNoRows
		}
		page.Items = append(page.Items, details)
	}
	return page, rows.Err()
}
