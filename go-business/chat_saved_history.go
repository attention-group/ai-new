package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"aibusiness/internal/db"
)

const savedHistoryPageSize = 20

const savedHistorySelect = `
	SELECT c.id, COALESCE(c.title, ''), m.id, m.role, SUBSTR(m.content, 1, 1024), m.at,
	       COALESCE(a.edition_id, qa.edition_id, ''), s.note, s.saved_at
	FROM messages AS m
	JOIN conversations AS c ON c.id = m.conversation_id
	LEFT JOIN conversation_saved_messages AS s ON s.user_id = c.user_id AND s.message_id = m.id
	LEFT JOIN answer_context AS a ON a.message_id = m.id
	LEFT JOIN answer_context AS qa ON qa.question_message_id = m.id`

type savedHistoryItem struct {
	ConversationID    string  `json:"conversation_id"`
	ConversationTitle string  `json:"conversation_title"`
	MessageID         string  `json:"message_id"`
	Role              string  `json:"role"`
	Snippet           string  `json:"snippet"`
	At                float64 `json:"at"`
	EditionID         string  `json:"edition_id"`
	Note              string  `json:"note"`
	SavedAt           float64 `json:"saved_at"`
}

type savedHistoryCursor struct {
	SavedAt   float64 `json:"saved_at"`
	MessageID string  `json:"message_id"`
}

type savedHistoryPage struct {
	Items      []savedHistoryItem `json:"items"`
	NextCursor string             `json:"next_cursor"`
}

type savedHistoryItemResponse struct {
	Item *savedHistoryItem `json:"item"`
}

func decodeSavedHistoryCursor(raw string) (savedHistoryCursor, bool) {
	var cursor savedHistoryCursor
	if raw == "" {
		return cursor, true
	}
	if len(raw) > 640 {
		return cursor, false
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(data, &cursor) != nil {
		return cursor, false
	}
	return cursor, cursor.SavedAt > 0 && cursor.MessageID != "" && len(cursor.MessageID) <= 64
}

func readSavedHistoryNote(w http.ResponseWriter, r *http.Request) (string, bool) {
	var payload map[string]json.RawMessage
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	if decoder.Decode(&payload) != nil || payload == nil {
		return "", false
	}
	var extra json.RawMessage
	if decoder.Decode(&extra) != io.EOF {
		return "", false
	}
	var note string
	if raw, ok := payload["note"]; ok {
		var value *string
		if len(payload) != 1 || json.Unmarshal(raw, &value) != nil || value == nil {
			return "", false
		}
		note = strings.TrimSpace(*value)
	} else if len(payload) != 0 {
		return "", false
	}
	return note, utf8.RuneCountInString(note) <= 500
}

func (c publicChat) handleSavedHistoryCollection(w http.ResponseWriter, r *http.Request) {
	userID := c.historyUser(w, r)
	if userID == "" {
		return
	}
	cursor, ok := decodeSavedHistoryCursor(r.URL.Query().Get("cursor"))
	if !ok {
		chatFailure(w, http.StatusUnprocessableEntity, "分页位置不合法", nil)
		return
	}
	page, err := c.store.listSavedHistory(r.Context(), userID, cursor)
	if err != nil {
		chatFailure(w, http.StatusInternalServerError, "读取收藏列表失败", err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (c publicChat) handleSavedHistoryItem(w http.ResponseWriter, r *http.Request) {
	userID := c.historyUser(w, r)
	if userID == "" {
		return
	}
	messageID := r.PathValue("message_id")
	if messageID == "" || len(messageID) > 64 {
		chatFailure(w, http.StatusNotFound, "消息不存在", nil)
		return
	}
	var item *savedHistoryItem
	var err error
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		item, err = readSavedHistoryItem(r.Context(), c.store.read, userID, messageID)
	case http.MethodPut:
		note, ok := readSavedHistoryNote(w, r)
		if !ok {
			chatFailure(w, http.StatusUnprocessableEntity, "收藏备注不合法", nil)
			return
		}
		item, err = c.store.writeSavedHistory(r.Context(), userID, messageID, &note)
	case http.MethodDelete:
		_, err = c.store.writeSavedHistory(r.Context(), userID, messageID, nil)
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		chatFailure(w, http.StatusNotFound, "消息不存在", nil)
	case err != nil:
		chatFailure(w, http.StatusInternalServerError, "处理收藏失败", err)
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSON(w, http.StatusOK, savedHistoryItemResponse{Item: item})
	}
}

func scanSavedHistoryItem(row interface{ Scan(...any) error }) (*savedHistoryItem, error) {
	var item savedHistoryItem
	var content string
	var note sql.NullString
	var savedAt sql.NullFloat64
	err := row.Scan(&item.ConversationID, &item.ConversationTitle, &item.MessageID, &item.Role,
		&content, &item.At, &item.EditionID, &note, &savedAt)
	if err != nil || !savedAt.Valid {
		return nil, err
	}
	snippet := []rune(strings.Join(strings.Fields(content), " "))
	if len(snippet) > 180 {
		snippet = append(snippet[:179], '…')
	}
	item.Snippet = string(snippet)
	item.Note = note.String
	item.SavedAt = savedAt.Float64
	return &item, nil
}

func readSavedHistoryItem(ctx context.Context, conn interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, userID, messageID string) (*savedHistoryItem, error) {
	row := conn.QueryRowContext(ctx, savedHistorySelect+" WHERE c.user_id = ? AND m.id = ?", userID, messageID)
	return scanSavedHistoryItem(row)
}

func (s chatStore) listSavedHistory(ctx context.Context, userID string, cursor savedHistoryCursor) (savedHistoryPage, error) {
	page := savedHistoryPage{Items: make([]savedHistoryItem, 0, savedHistoryPageSize)}
	query := savedHistorySelect + " WHERE s.user_id = ?"
	args := []any{userID}
	if cursor.MessageID != "" {
		query += " AND (s.saved_at < ? OR (s.saved_at = ? AND s.message_id < ?))"
		args = append(args, cursor.SavedAt, cursor.SavedAt, cursor.MessageID)
	}
	query += " ORDER BY s.saved_at DESC, s.message_id DESC LIMIT ?"
	rows, err := s.read.QueryContext(ctx, query, append(args, savedHistoryPageSize+1)...)
	if err != nil {
		return page, err
	}
	defer rows.Close()

	for rows.Next() {
		if len(page.Items) == savedHistoryPageSize {
			last := page.Items[savedHistoryPageSize-1]
			data, err := json.Marshal(savedHistoryCursor{SavedAt: last.SavedAt, MessageID: last.MessageID})
			if err != nil {
				return page, err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(data)
			break
		}
		item, err := scanSavedHistoryItem(rows)
		if err != nil {
			return page, err
		}
		page.Items = append(page.Items, *item)
	}
	return page, rows.Err()
}

// A nil note removes the bookmark. A non-nil note creates or updates it inside the ownership lock.
func (s chatStore) writeSavedHistory(ctx context.Context, userID, messageID string, note *string) (*savedHistoryItem, error) {
	tx, err := db.BeginWrite(ctx, s.write)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var ownedMessageID string
	err = tx.QueryRowContext(ctx, db.LockRows(s.write, `
		SELECT m.id FROM messages AS m JOIN conversations AS c ON c.id = m.conversation_id
		WHERE c.user_id = ? AND m.id = ?`), userID, messageID).Scan(&ownedMessageID)
	if err != nil {
		return nil, err
	}

	if note == nil {
		_, err := tx.ExecContext(ctx, "DELETE FROM conversation_saved_messages WHERE user_id = ? AND message_id = ?", userID, ownedMessageID)
		if err != nil {
			return nil, err
		}
		return nil, tx.Commit()
	}

	query := `INSERT INTO conversation_saved_messages (user_id, message_id, note, saved_at) VALUES (?, ?, ?, ?)`
	if db.IsMySQL(s.write) {
		query += " ON DUPLICATE KEY UPDATE note = VALUES(note)"
	} else {
		query += " ON CONFLICT (user_id, message_id) DO UPDATE SET note = excluded.note"
	}
	if _, err := tx.ExecContext(ctx, query, userID, ownedMessageID, *note, chatNow()); err != nil {
		return nil, err
	}
	item, err := readSavedHistoryItem(ctx, tx, userID, ownedMessageID)
	if err != nil {
		return nil, err
	}
	return item, tx.Commit()
}
