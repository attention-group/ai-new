package tickets

import (
	"aibusiness/internal/db"
	"context"
	"database/sql"
	"strings"
)

type ListFilter struct {
	ConversationID                 string
	UserID, Keyword, Direction     string
	ResolutionState                string
	Statuses                       []string
	Page, Size                     int
	IncludeHandoffs, AwaitingReply bool
}

func (r *Repository) Page(ctx context.Context, filter ListFilter) ([]map[string]any, int, error) {
	where := " WHERE 1=1"
	var args []any
	if filter.UserID != "" {
		where += " AND user_id = ?"
		args = append(args, filter.UserID)
	}
	if filter.ConversationID != "" {
		where += " AND id IN (SELECT ticket_id FROM conversation_tickets WHERE conversation_id = ?)"
		args = append(args, filter.ConversationID)
	}
	if len(filter.Statuses) > 0 {
		where += " AND status IN (?" + strings.Repeat(", ?", len(filter.Statuses)-1) + ")"
		for _, status := range filter.Statuses {
			args = append(args, status)
		}
	}
	if filter.Keyword != "" {
		where += " AND (LOWER(id) LIKE LOWER(?) ESCAPE '/' OR LOWER(description) LIKE LOWER(?) ESCAPE '/' OR LOWER(user_name) LIKE LOWER(?) ESCAPE '/')"
		keyword := "%" + strings.NewReplacer("/", "//", "%", "/%", "_", "/_").Replace(filter.Keyword) + "%"
		args = append(args, keyword, keyword, keyword)
	}
	result := []map[string]any{}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()

	source, columns := "tickets", ticketColumns
	var queues []string
	if filter.ResolutionState == resolutionPending || filter.ResolutionState == "reopened" {
		queues = append(queues, r.resolutionQueue(where, filter.ResolutionState))
		source, where = "resolution_queue", " WHERE 1=1"
	}
	if filter.AwaitingReply {
		queues = append(queues, r.waitingQueue(source, where))
		source, where = "waiting", ""
		columns += ", waiting_since"
	}
	prefix := ""
	if len(queues) > 0 {
		prefix = "WITH " + strings.Join(queues, ", ") + " "
	}
	countQuery := prefix + "SELECT COUNT(*) FROM " + source + where
	listQuery := prefix + "SELECT " + columns + " FROM " + source + where
	var total int
	if err := tx.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if total == 0 || filter.Page-1 > (total-1)/filter.Size {
		return result, total, nil
	}
	direction := "DESC"
	if filter.Direction == "asc" {
		direction = "ASC"
	}
	order := "created_at " + direction + ", id ASC"
	switch source {
	case "waiting":
		order = "waiting_since ASC, id ASC"
	case "resolution_queue":
		order = "resolution_activity_at DESC, id ASC"
		if filter.ResolutionState == resolutionPending {
			order = "resolution_activity_at ASC, id ASC"
		}
	}
	if source == "tickets" && filter.Direction == "customer_reply_desc" {
		latest := `SELECT MAX(CASE WHEN reply.type = 'object' THEN
			CASE WHEN json_extract(reply.value, '$.source') = 'customer' THEN CAST(json_extract(reply.value, '$.at') AS REAL) END
			END) FROM json_each(CASE WHEN json_valid(tickets.replies) THEN tickets.replies ELSE '[]' END) AS reply`
		if db.IsMySQL(r.db) {
			latest = `SELECT MAX(reply_at) FROM JSON_TABLE(COALESCE(tickets.replies, JSON_ARRAY()), '$[*]'
				COLUMNS (reply_source VARCHAR(16) PATH '$.source' NULL ON EMPTY NULL ON ERROR,
				reply_at DOUBLE PATH '$.at' NULL ON EMPTY NULL ON ERROR)) AS replies_for_sort WHERE reply_source = 'customer'`
		}
		order = "COALESCE((" + latest + "), 0) DESC, " + order
	}
	rows, err := tx.QueryContext(ctx, listQuery+" ORDER BY "+order+" LIMIT ? OFFSET ?",
		append(args, filter.Size, (filter.Page-1)*filter.Size)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var waitingSince sql.NullFloat64
		var additional []any
		if filter.AwaitingReply {
			additional = append(additional, &waitingSince)
		}
		ticket, err := scanTicket(rows, additional...)
		if err != nil {
			return nil, 0, err
		}
		item := ticket.payload()
		if resolution := ticket.latestResolution(); resolution != nil {
			item["resolution"] = resolution
		}
		if waitingSince.Valid {
			item["waiting_since"] = waitingSince.Float64
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if err := rows.Close(); err != nil {
		return nil, 0, err
	}
	if filter.IncludeHandoffs && filter.ConversationID != "" && len(result) > 0 {
		if err := addHandoffMessages(ctx, tx, filter.ConversationID, result); err != nil {
			return nil, 0, err
		}
	}
	return result, total, nil
}

func (r *Repository) waitingQueue(source, where string) string {
	fields := `CAST(reply.key AS INTEGER) + 1 AS reply_position,
		json_extract(value, '$.source') AS source,
		COALESCE(json_extract(value, '$.replier'), json_extract(value, '$.author'), json_extract(value, '$.operator'),
			json_extract(value, '$.user_name'), json_extract(value, '$.name'), '') AS replier,
		CAST(COALESCE(json_extract(value, '$.at'), json_extract(value, '$.time'), json_extract(value, '$.created_at'),
			json_extract(value, '$.timestamp')) AS REAL) AS reply_at`
	// Non-object array entries are historical system notes. They do not count as replies.
	from := `candidates JOIN json_each(CASE WHEN json_valid(candidates.replies) THEN candidates.replies ELSE '[]' END) reply ON reply.type = 'object'`
	if db.IsMySQL(r.db) {
		fields = `reply.reply_position, reply.source, COALESCE(reply.replier,reply.author,reply.operator_name,reply.user_name,reply.name,'') AS replier,
			COALESCE(reply.reply_at,reply.reply_time,reply.created,reply.reply_timestamp) AS reply_at`
		from = `candidates JOIN JSON_TABLE(COALESCE(candidates.replies, JSON_ARRAY()), '$[*]' COLUMNS (
			reply_position FOR ORDINALITY, source VARCHAR(16) PATH '$.source' NULL ON ERROR,
			replier VARCHAR(255) PATH '$.replier' NULL ON ERROR, author VARCHAR(255) PATH '$.author' NULL ON ERROR,
			operator_name VARCHAR(255) PATH '$.operator' NULL ON ERROR, user_name VARCHAR(255) PATH '$.user_name' NULL ON ERROR,
			name VARCHAR(255) PATH '$.name' NULL ON ERROR, reply_at DOUBLE PATH '$.at' NULL ON ERROR,
			reply_time DOUBLE PATH '$.time' NULL ON ERROR, created DOUBLE PATH '$.created_at' NULL ON ERROR,
			reply_timestamp DOUBLE PATH '$.timestamp' NULL ON ERROR)) reply ON TRUE`
	}
	return `candidates AS (SELECT * FROM ` + source + where + ` AND status IN ('open','in_progress','transferred_human')),
		entries AS (SELECT candidates.id, ` + fields + ` FROM ` + from + `),
		staff AS (SELECT id, MAX(reply_position) AS last_position FROM entries
			WHERE source = 'human' OR (COALESCE(source, '') NOT IN ('human','customer','system')
			AND TRIM(replier) NOT IN ('', '` + systemReplier + `')) GROUP BY id),
		unanswered AS (SELECT entries.id, MIN(CASE WHEN reply_at > 0 THEN reply_at END) AS since FROM entries
			JOIN staff ON staff.id = entries.id AND entries.reply_position > staff.last_position
			WHERE source = 'customer' GROUP BY entries.id),
		waiting AS (SELECT candidates.*, COALESCE(unanswered.since, candidates.created_at) AS waiting_since FROM candidates
			LEFT JOIN staff ON staff.id = candidates.id LEFT JOIN unanswered ON unanswered.id = candidates.id
			WHERE staff.id IS NULL OR unanswered.id IS NOT NULL)`
}

func addHandoffMessages(ctx context.Context, tx *sql.Tx, conversationID string, items []map[string]any) error {
	args := []any{conversationID}
	byID := make(map[string]map[string]any, len(items))
	for _, ticket := range items {
		id := ticket["id"].(string)
		args = append(args, id)
		byID[id] = ticket
	}
	rows, err := tx.QueryContext(ctx, `SELECT ticket_id, message_id FROM chat_handoffs
		WHERE conversation_id = ? AND message_id IS NOT NULL AND ticket_id IN (?`+
		strings.Repeat(", ?", len(items)-1)+") ORDER BY created_at, request_key", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, messageID string
		if err := rows.Scan(&id, &messageID); err != nil {
			return err
		}
		if byID[id]["message_id"] == nil {
			byID[id]["message_id"] = messageID
		}
	}
	return rows.Err()
}
