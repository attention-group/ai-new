package attempts

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"math"
	"strings"
)

const pageSize = 15

type Summary struct {
	ConversationID    string  `json:"conversation_id"`
	ConversationTitle string  `json:"conversation_title"`
	MessageID         string  `json:"message_id"`
	EditionID         string  `json:"edition_id"`
	Snippet           string  `json:"snippet"`
	SnippetIsQuestion bool    `json:"snippet_is_question"`
	At                float64 `json:"at"`
	Total             int     `json:"total"`
	Worked            int     `json:"worked"`
	Blocked           int     `json:"blocked"`
	Failed            int     `json:"failed"`
	LastAction        string  `json:"last_action"`
}

type Cursor struct {
	At        float64 `json:"at"`
	MessageID string  `json:"message_id"`
}

type Page struct {
	Items      []Summary `json:"items"`
	NextCursor string    `json:"next_cursor"`
}

func DecodeCursor(value string) (Cursor, error) {
	var cursor Cursor
	if value == "" {
		return cursor, nil
	}
	if len(value) > 512 {
		return cursor, ErrInvalid
	}
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || json.Unmarshal(data, &cursor) != nil ||
		cursor.At <= 0 || math.IsNaN(cursor.At) || math.IsInf(cursor.At, 0) ||
		cursor.MessageID == "" || len(cursor.MessageID) > 64 {
		return Cursor{}, ErrInvalid
	}
	return cursor, nil
}

func List(ctx context.Context, conn *sql.DB, userID string, cursor Cursor) (Page, error) {
	page := Page{Items: make([]Summary, 0, pageSize)}
	query := `
		SELECT c.id, COALESCE(c.title, ''), m.id, COALESCE(a.edition_id, ''),
		       SUBSTR(COALESCE(NULLIF(q.content, ''), m.content), 1, 540),
		       CASE WHEN q.content <> '' THEN 1 ELSE 0 END, j.updated_at, j.entries
		FROM conversations c
		JOIN messages m ON m.conversation_id = c.id
		JOIN troubleshooting_journals j ON j.message_id = m.id
		LEFT JOIN answer_context a ON a.message_id = m.id
		LEFT JOIN messages q ON q.id = a.question_message_id AND q.conversation_id = c.id AND q.role = 'user'
		WHERE c.user_id = ? AND m.role = 'assistant' AND j.entry_count > 0`
	args := []any{userID}
	if cursor.MessageID != "" {
		query += " AND (j.updated_at < ? OR (j.updated_at = ? AND j.message_id < ?))"
		args = append(args, cursor.At, cursor.At, cursor.MessageID)
	}
	query += " ORDER BY j.updated_at DESC, j.message_id DESC LIMIT ?"
	rows, err := conn.QueryContext(ctx, query, append(args, pageSize+1)...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(page.Items) == pageSize {
			last := page.Items[pageSize-1]
			raw, err := json.Marshal(Cursor{At: last.At, MessageID: last.MessageID})
			if err != nil {
				return page, err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
			break
		}
		item, err := scanSummary(rows)
		if err != nil {
			return page, err
		}
		page.Items = append(page.Items, item)
	}
	return page, rows.Err()
}

func scanSummary(row interface{ Scan(...any) error }) (Summary, error) {
	var item Summary
	var source, payload string
	if err := row.Scan(&item.ConversationID, &item.ConversationTitle, &item.MessageID, &item.EditionID,
		&source, &item.SnippetIsQuestion, &item.At, &payload); err != nil {
		return item, err
	}
	snippet := []rune(strings.Join(strings.Fields(source), " "))
	if len(snippet) > 180 {
		snippet = append(snippet[:179], '…')
	}
	item.Snippet = string(snippet)
	var entries []Attempt
	if err := json.Unmarshal([]byte(payload), &entries); err != nil {
		return item, err
	}
	item.Total = len(entries)
	for _, entry := range entries {
		switch entry.Outcome {
		case "worked":
			item.Worked++
		case "blocked":
			item.Blocked++
		case "failed":
			item.Failed++
		}
	}
	if len(entries) != 0 {
		item.LastAction = entries[len(entries)-1].Action
	}
	return item, nil
}
