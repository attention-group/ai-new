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
)

const historySearchPageSize = 20

type historySearchRequest struct {
	Query  string `json:"query"`
	Role   string `json:"role"`
	Cursor string `json:"cursor"`
}

type historySearchItem struct {
	ConversationID    string  `json:"conversation_id"`
	ConversationTitle string  `json:"conversation_title"`
	MessageID         string  `json:"message_id"`
	Role              string  `json:"role"`
	Snippet           string  `json:"snippet"`
	At                float64 `json:"at"`
	EditionID         string  `json:"edition_id"`
}

type historySearchPage struct {
	Items      []historySearchItem `json:"items"`
	NextCursor string              `json:"next_cursor"`
}

type historySearchCursor struct {
	At        *float64 `json:"at"`
	MessageID string   `json:"message_id"`
}

type historyContext struct {
	ConversationID    string          `json:"conversation_id"`
	ConversationTitle string          `json:"conversation_title"`
	MessageID         string          `json:"message_id"`
	Messages          []storedMessage `json:"messages"`
}

func (c publicChat) historyUser(w http.ResponseWriter, r *http.Request) string {
	w.Header().Set("Cache-Control", "private, no-store")
	userID, err := c.userID(r)
	if err != nil {
		chatFailure(w, http.StatusInternalServerError, "读取登录状态失败", err)
		return ""
	}
	if userID == "" {
		chatFailure(w, http.StatusUnauthorized, "请先登录", nil)
	}
	return userID
}

func (c publicChat) handleHistorySearch(w http.ResponseWriter, r *http.Request) {
	userID := c.historyUser(w, r)
	if userID == "" {
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	var request historySearchRequest
	if decoder.Decode(&request) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		chatFailure(w, http.StatusUnprocessableEntity, "搜索参数不合法", nil)
		return
	}
	request.Query = strings.TrimSpace(request.Query)
	if length := utf8.RuneCountInString(request.Query); length < 1 || length > 120 || strings.ContainsRune(request.Query, 0) {
		chatFailure(w, http.StatusUnprocessableEntity, "请输入 1 到 120 个字的搜索词", nil)
		return
	}
	switch request.Role {
	case "", "all", "user", "assistant":
	default:
		chatFailure(w, http.StatusUnprocessableEntity, "消息类型不合法", nil)
		return
	}
	cursor, ok := parseHistorySearchCursor(request.Cursor)
	if !ok {
		chatFailure(w, http.StatusUnprocessableEntity, "分页位置不合法", nil)
		return
	}
	page, err := c.store.searchHistory(r.Context(), userID, request, cursor)
	if err != nil {
		// Databases can include parameter values in errors. Keep private search text out of logs.
		chatFailure(w, http.StatusInternalServerError, "搜索历史消息失败", nil)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func parseHistorySearchCursor(raw string) (historySearchCursor, bool) {
	var cursor historySearchCursor
	if raw == "" {
		return cursor, true
	}
	if len(raw) > 1024 {
		return cursor, false
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(data, &cursor) != nil {
		return cursor, false
	}
	return cursor, cursor.At != nil && validHistoryID(cursor.MessageID)
}

func validHistoryID(id string) bool {
	return id != "" && utf8.ValidString(id) && utf8.RuneCountInString(id) <= 64 && !strings.ContainsRune(id, 0)
}

func (s chatStore) searchHistory(ctx context.Context, userID string, request historySearchRequest, cursor historySearchCursor) (historySearchPage, error) {
	page := historySearchPage{Items: []historySearchItem{}}
	query := `
		WITH candidates AS (
			SELECT c.id AS conversation_id, COALESCE(c.title, '') AS conversation_title,
				m.id AS message_id, m.role, m.content, m.at, INSTR(LOWER(m.content), LOWER(?)) AS match_at
			FROM conversations AS c
			JOIN messages AS m ON m.conversation_id = c.id
			WHERE c.user_id = ? AND m.role IN ('user', 'assistant')`
	args := []any{request.Query, userID}
	if request.Role == "user" || request.Role == "assistant" {
		query += " AND m.role = ?"
		args = append(args, request.Role)
	}
	if cursor.At != nil {
		query += " AND (m.at < ? OR (m.at = ? AND m.id < ?))"
		args = append(args, *cursor.At, *cursor.At, cursor.MessageID)
	}
	query += `
		), results AS (
			SELECT conversation_id, conversation_title, message_id, role, content, at,
				CASE WHEN match_at > 60 THEN match_at - 60 ELSE 1 END AS snippet_at
			FROM candidates WHERE match_at > 0
			ORDER BY at DESC, message_id DESC LIMIT ?
		)
		SELECT r.conversation_id, r.conversation_title, r.message_id, r.role,
			SUBSTR(r.content, r.snippet_at, 201), r.snippet_at, r.at, COALESCE(a.edition_id, qa.edition_id, '')
		FROM results AS r
		LEFT JOIN answer_context AS a ON a.message_id = r.message_id
		LEFT JOIN answer_context AS qa ON qa.question_message_id = r.message_id
		ORDER BY r.at DESC, r.message_id DESC`
	rows, err := s.read.QueryContext(ctx, query, append(args, historySearchPageSize+1)...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var item historySearchItem
		var snippetAt int
		if err := rows.Scan(&item.ConversationID, &item.ConversationTitle, &item.MessageID, &item.Role,
			&item.Snippet, &snippetAt, &item.At, &item.EditionID); err != nil {
			return page, err
		}
		if len(page.Items) == historySearchPageSize {
			last := page.Items[len(page.Items)-1]
			data, err := json.Marshal(historySearchCursor{At: &last.At, MessageID: last.MessageID})
			if err != nil {
				return page, err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(data)
			break
		}
		item.Snippet = formatHistoryExcerpt(item.Snippet, snippetAt > 1)
		page.Items = append(page.Items, item)
	}
	return page, rows.Err()
}

func formatHistoryExcerpt(snippet string, cutStart bool) string {
	runes := []rune(snippet)
	cutEnd := len(runes) > 200
	if cutEnd {
		snippet = string(runes[:200])
	}
	snippet = strings.TrimSpace(snippet)
	if cutStart {
		snippet = "…" + snippet
	}
	if cutEnd {
		snippet += "…"
	}
	return snippet
}

func (c publicChat) handleHistoryContext(w http.ResponseWriter, r *http.Request) {
	userID := c.historyUser(w, r)
	if userID == "" {
		return
	}
	query := r.URL.Query()
	conversationID, messageID := query.Get("conversation_id"), query.Get("message_id")
	if !validHistoryID(conversationID) || !validHistoryID(messageID) {
		chatFailure(w, http.StatusUnprocessableEntity, "消息定位参数不合法", nil)
		return
	}
	result, err := c.store.historyContext(r.Context(), userID, conversationID, messageID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		chatFailure(w, http.StatusNotFound, "消息不存在", nil)
	case err != nil:
		chatFailure(w, http.StatusInternalServerError, "读取消息上下文失败", err)
	default:
		writeJSON(w, http.StatusOK, result)
	}
}

func (s chatStore) historyContext(ctx context.Context, userID, conversationID, messageID string) (historyContext, error) {
	result := historyContext{ConversationID: conversationID, MessageID: messageID, Messages: []storedMessage{}}
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return result, err
	}
	defer tx.Rollback()

	var at float64
	err = tx.QueryRowContext(ctx, `
		SELECT COALESCE(c.title, ''), m.at
		FROM conversations AS c
		JOIN messages AS m ON m.conversation_id = c.id
		WHERE c.user_id = ? AND c.id = ? AND m.id = ? AND m.role IN ('user', 'assistant')`, userID, conversationID, messageID).
		Scan(&result.ConversationTitle, &at)
	if err != nil {
		return result, err
	}
	rows, err := tx.QueryContext(ctx, `
		WITH earlier AS (
			SELECT id FROM messages WHERE conversation_id = ? AND role IN ('user', 'assistant')
				AND (at < ? OR (at = ? AND id < ?))
			ORDER BY at DESC, id DESC LIMIT 2
		), later AS (
			SELECT id FROM messages WHERE conversation_id = ? AND role IN ('user', 'assistant')
				AND (at > ? OR (at = ? AND id > ?))
			ORDER BY at ASC, id ASC LIMIT 2
		), window_ids AS (
			SELECT id FROM earlier UNION ALL SELECT id FROM later
			UNION ALL SELECT id FROM messages WHERE id = ?
		)
		SELECT m.id, m.role, m.content, m.at,
			COALESCE(a.question_message_id, CASE WHEN m.role = 'assistant' THEN (
				SELECT q.id FROM messages AS q WHERE q.conversation_id = m.conversation_id AND q.role = 'user'
					AND (q.at < m.at OR (q.at = m.at AND q.id < m.id))
				ORDER BY q.at DESC, q.id DESC LIMIT 1
			) END),
			a.sources, a.edition_id, r.action, r.reason, r.comment
		FROM window_ids AS w
		JOIN messages AS m ON m.id = w.id
		LEFT JOIN answer_context AS a ON a.message_id = m.id
		LEFT JOIN answer_ratings AS r ON r.message_id = m.id
		ORDER BY m.at ASC, m.id ASC
		`, conversationID, at, at, messageID, conversationID, at, at, messageID, messageID)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		message, err := scanStoredMessage(rows, "")
		if err != nil {
			return result, err
		}
		result.Messages = append(result.Messages, message)
	}
	return result, rows.Err()
}
