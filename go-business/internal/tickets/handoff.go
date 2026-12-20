package tickets

import (
	"aibusiness/internal/attempts"
	"aibusiness/internal/db"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

type HandoffInput struct {
	ConversationID       string
	MessageID            string
	UserID               string
	UserName             string
	Description          string
	IncludeRecentContext bool
	Troubleshooting      *attempts.Share
}

type handoffTurn struct {
	messageID               string
	questionID              string
	question                string
	answer                  string
	sources                 string
	suggested               string
	previousCustomerReports []string
	attempts                []attempts.Attempt
}

// CreateHandoff links one confirmed request to one ticket, even across client retries.
func (w *Writer) CreateHandoff(ctx context.Context, input HandoffInput) (map[string]any, bool, error) {
	tx, err := db.BeginWrite(ctx, w.db)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()

	var conversationID string
	err = tx.QueryRowContext(ctx, db.LockRows(w.db, "SELECT id FROM conversations WHERE id = ? AND user_id = ?"),
		input.ConversationID, input.UserID).Scan(&conversationID)
	if err != nil {
		return nil, false, err
	}

	description := input.Description
	var turn handoffTurn
	var messageID sql.NullString
	var requestKey string
	if input.MessageID != "" || description == "" {
		turn, err = readHandoffTurn(ctx, tx, conversationID, input.MessageID)
		if err != nil {
			return nil, false, err
		}
		requestKey = hashHandoff("question:" + turn.questionID)
		messageID = sql.NullString{String: turn.messageID, Valid: turn.messageID != ""}
		if description == "" {
			description = strings.TrimSpace(truncateHandoff(turn.question, 500))
		}
	} else {
		requestKey = hashHandoff("manual:" + description)
	}
	if description == "" {
		return nil, false, ErrEmptyDescription
	}

	existing, err := scanTicket(tx.QueryRowContext(ctx, ticketSelect+`
		WHERE user_id = ? AND id = (SELECT ticket_id FROM chat_handoffs WHERE conversation_id = ? AND request_key = ?)`,
		input.UserID, conversationID, requestKey))
	if err == nil {
		return existing.payload(), false, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, false, err
	}
	if input.IncludeRecentContext && turn.messageID != "" {
		turn.previousCustomerReports, err = readRecentCustomerReports(ctx, tx, conversationID, turn.questionID)
		if err != nil {
			return nil, false, err
		}
	}
	if input.Troubleshooting != nil {
		turn.attempts, err = attempts.Snapshot(ctx, tx, turn.messageID, *input.Troubleshooting)
		if err != nil {
			return nil, false, err
		}
	}
	ticket, err := w.legacyHandoffTicket(ctx, tx, input, turn, description)
	created := errors.Is(err, sql.ErrNoRows)
	switch {
	case created:
		if db.IsMySQL(w.db) {
			if err := lockMySQLCounter(ctx, tx); err != nil {
				return nil, false, err
			}
		}
		newTicket, err := w.insertTicket(ctx, tx, Ticket{
			DedupKey: "handoff:" + hashHandoff(conversationID+":"+requestKey),
			UserID:   input.UserID, UserName: input.UserName, Description: description,
			Evidence: turn.evidence(description), Status: string(StatusOpen),
		}, conversationID)
		if err != nil {
			return nil, false, err
		}
		ticket = &newTicket
	case err != nil:
		return nil, false, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO chat_handoffs (conversation_id, request_key, message_id, ticket_id, created_at) VALUES (?, ?, ?, ?, ?)`,
		conversationID, requestKey, messageID, ticket.ID, nowSeconds()); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return ticket.payload(), created, nil
}

func (w *Writer) legacyHandoffTicket(ctx context.Context, tx *sql.Tx, input HandoffInput, turn handoffTurn, description string) (*Ticket, error) {
	original := strings.TrimSpace(turn.question)
	if original == "" {
		original = description
	}
	ticket, err := scanTicket(tx.QueryRowContext(ctx, db.LockRows(w.db, ticketSelect+`
		WHERE dedup_key = ? AND user_id = ?
		  AND status IN ('pending_confirm', 'open', 'in_progress', 'transferred_human')
		  AND id IN (SELECT ticket_id FROM conversation_tickets WHERE conversation_id = ?)
		  AND NOT EXISTS (SELECT 1 FROM chat_handoffs WHERE ticket_id = tickets.id)`),
		hashHandoff(input.UserID+"::"+original), input.UserID, input.ConversationID))
	if err != nil {
		return nil, err
	}

	evidence := turn.evidence(ticket.Description)
	if description != ticket.Description {
		evidence += "\n客户补充的问题描述：" + description
	}
	if ticket.Evidence != "" {
		evidence = ticket.Evidence + "\n" + evidence
	}
	if _, err := tx.ExecContext(ctx, "UPDATE tickets SET evidence = ? WHERE id = ?", evidence, ticket.ID); err != nil {
		return nil, err
	}
	ticket.Evidence = evidence
	if ticket.Status == string(StatusPendingConfirm) {
		if err := applyTransition(ctx, tx, ticket, StatusOpen, CleanOperator(input.UserName), nil); err != nil {
			return nil, err
		}
	}
	return ticket, nil
}

func readHandoffTurn(ctx context.Context, tx *sql.Tx, conversationID, messageID string) (handoffTurn, error) {
	var turn handoffTurn
	if messageID == "" {
		err := tx.QueryRowContext(ctx, `SELECT id FROM messages
			WHERE conversation_id = ? AND role = 'assistant' ORDER BY at DESC, id DESC LIMIT 1`, conversationID).Scan(&messageID)
		if errors.Is(err, sql.ErrNoRows) {
			err = tx.QueryRowContext(ctx, `SELECT id, content FROM messages
				WHERE conversation_id = ? AND role = 'user' ORDER BY at DESC, id DESC LIMIT 1`,
				conversationID).Scan(&turn.questionID, &turn.question)
			if errors.Is(err, sql.ErrNoRows) {
				return turn, ErrEmptyDescription
			}
			return turn, err
		}
		if err != nil {
			return turn, err
		}
	}
	err := tx.QueryRowContext(ctx, `
		SELECT m.id, COALESCE(q.id, m.id), COALESCE(q.content, ''), m.content,
		       COALESCE(a.sources, '[]'), COALESCE(a.tried_step, '')
		FROM messages AS m
		LEFT JOIN answer_context AS a ON a.message_id = m.id
		LEFT JOIN messages AS q ON q.conversation_id = m.conversation_id AND q.role = 'user'
		AND q.id = COALESCE(a.question_message_id, (
			SELECT prior.id FROM messages AS prior
			WHERE prior.conversation_id = m.conversation_id AND prior.role = 'user'
			  AND (prior.at < m.at OR (prior.at = m.at AND prior.id < m.id))
			ORDER BY prior.at DESC, prior.id DESC LIMIT 1
		))
		WHERE m.id = ? AND m.conversation_id = ? AND m.role = 'assistant'`,
		messageID, conversationID).Scan(&turn.messageID, &turn.questionID, &turn.question, &turn.answer, &turn.sources, &turn.suggested)
	return turn, err
}

func readRecentCustomerReports(ctx context.Context, tx *sql.Tx, conversationID, questionID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT prior.content FROM messages AS question JOIN messages AS prior
		    ON prior.conversation_id = question.conversation_id AND prior.role = 'user'
		WHERE question.id = ? AND question.conversation_id = ? AND question.role = 'user'
		  AND (prior.at < question.at OR (prior.at = question.at AND prior.id < question.id))
		ORDER BY prior.at DESC, prior.id DESC LIMIT 3`, questionID, conversationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var reports []string
	for rows.Next() {
		var report string
		if err := rows.Scan(&report); err != nil {
			return nil, err
		}
		reports = append(reports, strings.TrimSpace(report))
	}
	slices.Reverse(reports)
	return reports, rows.Err()
}

func (t handoffTurn) evidence(description string) string {
	parts := []string{"客户主动请求人工客服"}
	if t.question != "" && t.question != description {
		parts = append(parts, "原问题："+truncateHandoff(t.question, 500))
	}
	for _, report := range t.previousCustomerReports {
		if report != "" && report != description && report != t.question {
			parts = append(parts, "客户此前陈述："+truncateHandoff(report, 500))
		}
	}
	if len(t.attempts) > 0 {
		parts = append(parts, "客户选填的实际排查记录：\n"+attempts.Evidence(t.attempts))
	}
	if t.answer != "" {
		parts = append(parts, "AI 原回答："+truncateHandoff(t.answer, 2500))
	}
	if t.suggested != "" {
		parts = append(parts, "AI 建议的排查步骤："+t.suggested)
	}
	var sources []struct{ ID, Title string }
	if json.Unmarshal([]byte(t.sources), &sources) == nil {
		var titles []string
		for _, source := range sources {
			title := truncateHandoff(source.Title, 200)
			if source.ID != "" {
				title += " [" + truncateHandoff(source.ID, 64) + "]"
			}
			if title != "" {
				titles = append(titles, strings.TrimSpace(title))
			}
			if len(titles) == 10 {
				break
			}
		}
		if len(titles) > 0 {
			parts = append(parts, "AI 引用："+strings.Join(titles, "、"))
		}
	}
	return strings.Join(parts, "\n")
}

func truncateHandoff(text string, limit int) string {
	runes := []rune(text)
	if len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}
	return text
}

func hashHandoff(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
