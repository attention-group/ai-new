package main

import (
	"aibusiness/internal/db"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"
)

type chatStore struct {
	read, write *sql.DB
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type storedMessage struct {
	ID string `json:"id"`
	chatMessage
	At                float64         `json:"at"`
	QuestionMessageID string          `json:"question_message_id,omitempty"`
	EditionID         string          `json:"edition_id,omitempty"`
	Sources           json.RawMessage `json:"sources,omitempty"`
	Feedback          *answerRating   `json:"feedback,omitempty"`
}

const latestConversation = `
	SELECT id FROM conversations WHERE user_id = ?
	ORDER BY updated_at DESC, created_at DESC, id DESC LIMIT 1`

func chatNow() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func chatRecordID() string {
	var id [16]byte
	rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

func (s chatStore) prepareConversation(ctx context.Context, userID, selected string) (string, error) {
	var id string
	err := findConversation(ctx, s.read, userID, selected, &id)
	if selected == "" && errors.Is(err, sql.ErrNoRows) {
		return s.createConversation(ctx, userID)
	}
	return id, err
}

func (s chatStore) createConversation(ctx context.Context, userID string) (string, error) {
	tx, err := db.BeginWrite(ctx, s.write)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if db.IsMySQL(s.write) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_creation_locks (user_id) VALUES (?)
			ON DUPLICATE KEY UPDATE user_id = conversation_creation_locks.user_id`, userID); err != nil {
			return "", err
		}
	}
	var id string
	err = tx.QueryRowContext(ctx, latestConversation, userID).Scan(&id)
	if !errors.Is(err, sql.ErrNoRows) {
		return id, err
	}
	id, err = insertConversation(ctx, tx, userID)
	if err != nil {
		return "", err
	}
	return id, tx.Commit()
}

type conversationQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func findConversation(ctx context.Context, q conversationQuery, userID, selected string, id *string) error {
	if selected == "" {
		return q.QueryRowContext(ctx, latestConversation, userID).Scan(id)
	}
	return q.QueryRowContext(ctx, "SELECT id FROM conversations WHERE user_id = ? AND id = ?", userID, selected).Scan(id)
}

type conversationInsert interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func insertConversation(ctx context.Context, conn conversationInsert, userID string) (string, error) {
	id, now := chatRecordID(), chatNow()
	_, err := conn.ExecContext(ctx, `
        INSERT INTO conversations (id, user_id, title, created_at, updated_at)
        VALUES (?, ?, '', ?, ?)`, id, userID, now, now)
	return id, err
}

type conversationSummary struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	ForkEditionID string `json:"fork_edition_id,omitempty"`
}

func (s chatStore) listConversations(ctx context.Context, userID string) ([]conversationSummary, error) {
	rows, err := s.read.QueryContext(ctx, `
        SELECT c.id, c.title, COALESCE(f.edition_id, '') FROM conversations AS c
        LEFT JOIN conversation_forks AS f ON f.conversation_id = c.id AND f.user_id = c.user_id
        WHERE c.user_id = ?
        ORDER BY c.updated_at DESC, c.created_at DESC, c.id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []conversationSummary{}
	for rows.Next() {
		var item conversationSummary
		if err := rows.Scan(&item.ID, &item.Title, &item.ForkEditionID); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s chatStore) saveTurn(ctx context.Context, turn chatTurn, message string, answer agentReply, execution *executionRecord, payload map[string]any) error {
	userID, id := turn.userID, turn.conversationID
	tx, err := db.BeginWrite(ctx, s.write)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var previous float64
	if err := tx.QueryRowContext(ctx, db.LockRows(s.write, `
		SELECT updated_at FROM conversations WHERE id = ? AND user_id = ?`), id, userID).Scan(&previous); err != nil {
		return err
	}
	userAt := max(chatNow(), math.Nextafter(previous, math.Inf(1)))
	replyAt := math.Nextafter(userAt, math.Inf(1))
	questionID, answerID := chatRecordID(), chatRecordID()
	step := answer.TriedStep
	if runes := []rune(step); len(runes) > 255 {
		step = string(runes[:255])
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO messages (id, conversation_id, role, content, at)
		VALUES (?, ?, 'user', ?, ?), (?, ?, 'assistant', ?, ?)`,
		questionID, id, message, userAt, answerID, id, *answer.Reply, replyAt); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO answer_context (message_id, question_message_id, sources, tried_step, edition_id)
		VALUES (?, ?, ?, ?, NULLIF(?, ''))`, answerID, questionID, string(answerSources(answer.Sources)), step, answer.EditionID); err != nil {
		return err
	}
	title := []rune(strings.Join(strings.Fields(message), " "))
	if len(title) > 40 {
		title = title[:40]
	}
	if _, err := tx.ExecContext(ctx, "UPDATE conversations SET updated_at = ?, title = CASE WHEN title = '' THEN ? ELSE title END WHERE id = ?", replyAt, string(title), id); err != nil {
		return err
	}
	if step != "" {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO tried_steps (id, user_id, step, at) VALUES (?, ?, ?, ?)`,
			chatRecordID(), userID, step, replyAt); err != nil {
			return err
		}
	}
	if execution != nil {
		sources, _ := json.Marshal(execution.Sources)
		events, _ := json.Marshal(execution.Events)
		if _, err := tx.ExecContext(ctx, `INSERT INTO agent_executions (id, message_id, status, error_code, conversation_id, user_id, mode, model, retrieval_mode, duration_ms, suggest_ticket, sources, events, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, chatRecordID(), answerID, execution.Status, execution.ErrorCode, id, userID, execution.Mode, execution.Model, execution.RetrievalMode, execution.DurationMS, execution.Suggest, string(sources), string(events), replyAt); err != nil {
			return err
		}
	}
	payload["message_id"] = answerID
	payload["conversation_id"] = id
	if err := turn.complete(ctx, tx, payload); err != nil {
		return err
	}
	return tx.Commit()
}

func (s chatStore) conversation(ctx context.Context, userID, selected string, offset, limit int, paged bool) (map[string]any, error) {
	messages := []storedMessage{}
	response := map[string]any{"messages": messages}
	if paged {
		response["total"] = 0
	}
	if userID == "" {
		return response, nil
	}
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var id string
	err = findConversation(ctx, tx, userID, selected, &id)
	if selected == "" && errors.Is(err, sql.ErrNoRows) {
		return response, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT m.id, m.role, m.content, m.at, a.question_message_id, a.sources, a.edition_id, r.action, r.reason, r.comment
		FROM messages AS m
		LEFT JOIN answer_context AS a ON a.message_id = m.id
		LEFT JOIN answer_ratings AS r ON r.message_id = m.id
		WHERE m.conversation_id = ?
		ORDER BY m.at ASC, m.id ASC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	digest := sha256.New()
	encoder := json.NewEncoder(digest)
	total := 0
	var precedingQuestionID string
	for rows.Next() {
		message, err := scanStoredMessage(rows, precedingQuestionID)
		if err != nil {
			return nil, err
		}
		if message.Role == "user" {
			precedingQuestionID = message.ID
		}
		if paged {
			if err := encoder.Encode(message); err != nil {
				return nil, err
			}
		}
		if !paged || (total >= offset && total-offset < limit) {
			messages = append(messages, message)
		}
		total++
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	response["messages"] = messages
	if paged {
		response["total"] = total
		response["conversation_id"] = id
		response["history_revision"] = hex.EncodeToString(digest.Sum(nil))
	}
	return response, nil
}

func scanStoredMessage(rows *sql.Rows, precedingQuestionID string) (storedMessage, error) {
	var message storedMessage
	var questionID, sources, editionID, action, reason, comment sql.NullString
	if err := rows.Scan(&message.ID, &message.Role, &message.Content, &message.At,
		&questionID, &sources, &editionID, &action, &reason, &comment); err != nil {
		return message, err
	}
	if message.Role == "assistant" {
		message.QuestionMessageID = precedingQuestionID
		message.EditionID = editionID.String
		if questionID.Valid {
			message.QuestionMessageID = questionID.String
		}
		if sources.Valid {
			message.Sources = answerSources(json.RawMessage(sources.String))
		}
		if action.Valid {
			message.Feedback = &answerRating{Action: action.String, Reason: reason.String, Comment: comment.String}
		}
	}
	return message, nil
}
