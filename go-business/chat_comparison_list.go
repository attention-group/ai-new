package main

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
)

type comparisonCard struct {
	ID       string  `json:"id"`
	Question string  `json:"question"`
	Product  string  `json:"product"`
	Left     string  `json:"left"`
	Right    string  `json:"right"`
	Saved    int     `json:"saved"`
	Created  float64 `json:"created_at"`
}

type comparisonIndex struct {
	Editions []compareEdition `json:"editions"`
	Items    []comparisonCard `json:"items"`
	Before   string           `json:"next_before"`
}

func (s chatStore) listComparisons(ctx context.Context, user, before string) (comparisonIndex, error) {
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return comparisonIndex{}, err
	}
	defer tx.Rollback()
	editions, err := allowedComparisonEditions(ctx, tx, user)
	if err != nil {
		return comparisonIndex{}, err
	}
	result := comparisonIndex{Editions: editions, Items: []comparisonCard{}}
	args := []any{user}
	query := `
 SELECT p.id, SUBSTR(p.question,1,120),p.product,p.left_label,p.right_label,p.created_at,
   CASE WHEN a.response IS NULL THEN 0 ELSE 1 END + CASE WHEN b.response IS NULL THEN 0 ELSE 1 END
 FROM chat_edition_comparisons p
 LEFT JOIN chat_turn_requests a ON a.user_id=p.user_id AND a.request_id=p.left_request AND a.conversation_id=p.left_conversation
 LEFT JOIN chat_turn_requests b ON b.user_id=p.user_id AND b.request_id=p.right_request AND b.conversation_id=p.right_conversation
 WHERE p.user_id = ?`
	if before != "" {
		var cursor float64
		err = tx.QueryRowContext(ctx, "SELECT created_at FROM chat_edition_comparisons WHERE user_id=? AND id=?", user, before).Scan(&cursor)
		if err != nil {
			return result, err
		}
		query += " AND (p.created_at < ? OR (p.created_at = ? AND p.id < ?))"
		args = append(args, cursor, cursor, before)
	}
	const page = 12
	rows, err := tx.QueryContext(ctx, query+" ORDER BY p.created_at DESC,p.id DESC LIMIT ?", append(args, page+1)...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(result.Items) == page {
			result.Before = result.Items[page-1].ID
			break
		}
		var item comparisonCard
		if err := rows.Scan(&item.ID, &item.Question, &item.Product, &item.Left, &item.Right, &item.Created, &item.Saved); err != nil {
			return result, err
		}
		item.Question = strings.Join(strings.Fields(item.Question), " ")
		result.Items = append(result.Items, item)
	}
	return result, rows.Err()
}

func (c publicChat) handleComparisonList(w http.ResponseWriter, r *http.Request) {
	user := c.historyUser(w, r)
	if user == "" {
		return
	}
	before := r.URL.Query().Get("before")
	if before != "" && !comparisonIDPattern.MatchString(before) {
		chatFailure(w, 422, "对照记录分页位置不合法", nil)
		return
	}
	result, err := c.store.listComparisons(r.Context(), user, before)
	if err != nil {
		comparisonFailure(w, err)
		return
	}
	writeJSON(w, 200, result)
}
