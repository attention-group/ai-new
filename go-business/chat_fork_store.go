package main

import (
	"aibusiness/internal/db"
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
)

const (
	forkTurnLimit = 32 // Match the scoped Agent's follow-up history window.
	forkByteLimit = 256 << 10
)

var (
	errForkUnsupported        = errors.New("answer has no usable branch context")
	errForkEditionUnavailable = errors.New("answer edition is not currently purchased")
	errForkRequestConflict    = errors.New("fork request ID was used for a different answer")
)

type forkPreview struct {
	OriginConversationID string `json:"origin_conversation_id"`
	OriginTitle          string `json:"origin_title"`
	OriginMessageID      string `json:"origin_message_id"`
	EditionID            string `json:"edition_id"`
	Question             string `json:"question"`
	Answer               string `json:"answer"`
	CopiedTurns          int    `json:"copied_turns"`
	ContextTruncated     bool   `json:"context_truncated"`
	CanCreate            bool   `json:"can_create"`
}

type forkDetails struct {
	ID                   string  `json:"id"`
	Title                string  `json:"title"`
	OriginConversationID string  `json:"origin_conversation_id"`
	OriginTitle          string  `json:"origin_title"`
	OriginMessageID      string  `json:"origin_message_id"`
	OriginAvailable      bool    `json:"origin_available"`
	EditionID            string  `json:"edition_id"`
	CopiedTurns          int     `json:"copied_turns"`
	ContextTruncated     bool    `json:"context_truncated"`
	CreatedAt            float64 `json:"created_at"`
}

type forkTurn struct {
	answerID, conversationID, role, answer string
	at                                     float64
	questionID, question, edition          sql.NullString
	questionAt                             sql.NullFloat64
	sources, triedStep                     string
}

const forkTurnsQuery = `
	SELECT m.id, m.conversation_id, m.role, m.content, m.at, q.id, q.content, q.at,
		a.edition_id, COALESCE(a.sources, '[]'), COALESCE(a.tried_step, '')
	FROM messages m
	LEFT JOIN answer_context a ON a.message_id = m.id
	LEFT JOIN messages q ON q.id = a.question_message_id AND q.conversation_id = m.conversation_id AND q.role = 'user'
`

type forkRowScanner interface {
	Scan(...any) error
}

func (turn *forkTurn) scan(row forkRowScanner) error {
	return row.Scan(&turn.answerID, &turn.conversationID, &turn.role, &turn.answer, &turn.at,
		&turn.questionID, &turn.question, &turn.questionAt, &turn.edition, &turn.sources, &turn.triedStep)
}

func (turn forkTurn) complete(originID string) bool {
	return turn.conversationID == originID && turn.role == "assistant" && turn.questionID.String != "" &&
		turn.questionAt.Valid && turn.questionAt.Float64 <= turn.at && strings.TrimSpace(turn.edition.String) != "" &&
		strings.TrimSpace(turn.question.String) != "" && strings.TrimSpace(turn.answer) != ""
}

func (turn forkTurn) byteSize() int {
	return len(turn.answer) + len(turn.question.String) + len(turn.sources) + len(turn.triedStep) + len(turn.edition.String)
}

// loadForkContext returns the anchor first, followed by its nearest eligible predecessors.
func loadForkContext(ctx context.Context, tx *sql.Tx, userID, originID, messageID string, mysqlLock bool) (forkPreview, []forkTurn, error) {
	var preview forkPreview
	var owner string
	query := `SELECT id, user_id, title FROM conversations WHERE id = ? AND user_id = ?`
	if mysqlLock {
		query += " FOR UPDATE"
	}
	if err := tx.QueryRowContext(ctx, query, originID, userID).Scan(&preview.OriginConversationID, &owner, &preview.OriginTitle); err != nil {
		return forkPreview{}, nil, err
	}
	if preview.OriginConversationID != originID || owner != userID {
		return forkPreview{}, nil, sql.ErrNoRows
	}
	var anchor forkTurn
	if err := anchor.scan(tx.QueryRowContext(ctx, forkTurnsQuery+`
		WHERE m.id = ? AND m.conversation_id = ? AND m.role = 'assistant'`, messageID, originID)); err != nil {
		return forkPreview{}, nil, err
	}
	if anchor.answerID != messageID || anchor.conversationID != originID || anchor.role != "assistant" {
		return forkPreview{}, nil, sql.ErrNoRows
	}
	size := anchor.byteSize()
	if !anchor.complete(originID) || size > forkByteLimit {
		return forkPreview{}, nil, errForkUnsupported
	}

	preview.OriginMessageID = anchor.answerID
	preview.EditionID = anchor.edition.String
	preview.Question = anchor.question.String
	preview.Answer = anchor.answer
	turns := []forkTurn{anchor}
	rows, err := tx.QueryContext(ctx, forkTurnsQuery+`
		WHERE m.conversation_id = ? AND m.role = 'assistant'
			AND (m.at < ? OR (m.at = ? AND m.id < ?))
		ORDER BY m.at DESC, m.id DESC LIMIT ?`, originID, anchor.at, anchor.at, anchor.answerID, forkTurnLimit)
	if err != nil {
		return forkPreview{}, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(turns) == forkTurnLimit {
			preview.ContextTruncated = true
			break
		}
		var prior forkTurn
		if err := prior.scan(rows); err != nil {
			return forkPreview{}, nil, err
		}
		size += prior.byteSize()
		if !prior.complete(originID) || prior.edition.String != preview.EditionID || size > forkByteLimit {
			preview.ContextTruncated = true
			break
		}
		turns = append(turns, prior)
	}
	preview.CopiedTurns = len(turns)
	return preview, turns, rows.Err()
}

func forkEditionAvailable(ctx context.Context, tx *sql.Tx, userID, editionID string, conn *sql.DB, lock bool) (bool, error) {
	query := `
		SELECT o.user_id, o.status, e.id, oe.edition_id
		FROM orders o JOIN order_editions oe ON oe.order_id = o.id
		JOIN catalog_editions e ON e.id = oe.edition_id
		JOIN catalog_products p ON p.id = e.product_id
		WHERE o.user_id = ? AND e.id = ? AND o.status = 'active' AND o.started_at <= ? AND o.expires_at > ?
		LIMIT 1`
	if lock {
		query = db.LockRows(conn, query)
	}
	now := chatNow()
	var owner, status, edition, purchasedEdition string
	err := tx.QueryRowContext(ctx, query, userID, editionID, now, now).Scan(&owner, &status, &edition, &purchasedEdition)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return owner == userID && status == "active" && edition == editionID && purchasedEdition == editionID, err
}

func (s chatStore) forkPreview(ctx context.Context, userID, originID, messageID string) (forkPreview, error) {
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return forkPreview{}, err
	}
	defer tx.Rollback()
	preview, _, err := loadForkContext(ctx, tx, userID, originID, messageID, false)
	if err != nil {
		return forkPreview{}, err
	}
	preview.CanCreate, err = forkEditionAvailable(ctx, tx, userID, preview.EditionID, s.read, false)
	return preview, err
}

const forkDetailsQuery = `
	SELECT b.id, b.title, b.user_id, f.user_id, f.request_id,
		f.origin_conversation_id, f.origin_message_id, f.edition_id, f.copied_turns, f.context_truncated, f.created_at,
		o.id, o.user_id, o.title, m.id, m.conversation_id, m.role
	FROM conversation_forks f
	JOIN conversations b ON b.id = f.conversation_id
	LEFT JOIN conversations o ON o.id = f.origin_conversation_id AND o.user_id = f.user_id
	LEFT JOIN messages m ON m.id = f.origin_message_id AND m.conversation_id = o.id AND m.role = 'assistant'
`

func findFork(ctx context.Context, q conversationQuery, selector, userID, key string) (forkDetails, string, error) {
	return scanForkDetails(q.QueryRowContext(ctx, forkDetailsQuery+selector, userID, key), userID)
}

func scanForkDetails(row forkRowScanner, userID string) (forkDetails, string, error) {
	var details forkDetails
	var owner, branchOwner, requestID string
	var originID, originOwner, originTitle, messageID, messageConversation, role sql.NullString
	err := row.Scan(
		&details.ID, &details.Title, &branchOwner, &owner, &requestID,
		&details.OriginConversationID, &details.OriginMessageID, &details.EditionID, &details.CopiedTurns, &details.ContextTruncated, &details.CreatedAt,
		&originID, &originOwner, &originTitle, &messageID, &messageConversation, &role,
	)
	if err != nil {
		return forkDetails{}, "", err
	}
	if owner != userID || branchOwner != userID {
		return forkDetails{}, "", sql.ErrNoRows
	}
	if originID.String == details.OriginConversationID && originOwner.String == userID {
		details.OriginTitle = originTitle.String
		details.OriginAvailable = messageID.String == details.OriginMessageID &&
			messageConversation.String == details.OriginConversationID && role.String == "assistant"
	}
	return details, requestID, nil
}

func (s chatStore) readFork(ctx context.Context, userID, branchID string) (forkDetails, error) {
	details, _, err := findFork(ctx, s.read, ` WHERE f.user_id = ? AND f.conversation_id = ?`, userID, branchID)
	if err == nil && details.ID != branchID {
		return forkDetails{}, sql.ErrNoRows
	}
	return details, err
}

func (s chatStore) createFork(ctx context.Context, userID, originID, messageID, requestID string) (forkDetails, bool, error) {
	tx, err := db.BeginWrite(ctx, s.write)
	if err != nil {
		return forkDetails{}, false, err
	}
	defer tx.Rollback()

	mysql := db.IsMySQL(s.write)
	if mysql {
		// Scope the request lock to the user so a reused ID is serialized even across origins.
		if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_creation_locks (user_id) VALUES (?)
			ON DUPLICATE KEY UPDATE user_id = conversation_creation_locks.user_id`, userID); err != nil {
			return forkDetails{}, false, err
		}
	}
	existing, savedRequestID, err := findFork(ctx, tx, ` WHERE f.user_id = ? AND f.request_id = ?`, userID, requestID)
	if err == nil {
		if savedRequestID != requestID || existing.OriginConversationID != originID || existing.OriginMessageID != messageID {
			return forkDetails{}, false, errForkRequestConflict
		}
		return existing, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return forkDetails{}, false, err
	}

	preview, turns, err := loadForkContext(ctx, tx, userID, originID, messageID, mysql)
	if err != nil {
		return forkDetails{}, false, err
	}
	available, err := forkEditionAvailable(ctx, tx, userID, preview.EditionID, s.write, true)
	if err != nil {
		return forkDetails{}, false, err
	}
	if !available {
		return forkDetails{}, false, errForkEditionUnavailable
	}

	now := chatNow()
	title := []rune("分支 · " + strings.Join(strings.Fields(preview.Question), " "))
	details := forkDetails{
		ID: chatRecordID(), Title: string(title[:min(len(title), 40)]),
		OriginConversationID: originID, OriginTitle: preview.OriginTitle, OriginMessageID: messageID, OriginAvailable: true,
		EditionID: preview.EditionID, CopiedTurns: preview.CopiedTurns, ContextTruncated: preview.ContextTruncated,
		CreatedAt: now,
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO conversations (id, user_id, title, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)`, details.ID, userID, details.Title, now, now); err != nil {
		return forkDetails{}, false, err
	}
	if err := copyForkTurns(ctx, tx, details.ID, now, turns); err != nil {
		return forkDetails{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO conversation_forks (user_id, request_id, conversation_id, origin_conversation_id,
			origin_message_id, edition_id, copied_turns, context_truncated, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		userID, requestID, details.ID, originID, messageID, details.EditionID, details.CopiedTurns, details.ContextTruncated, now); err != nil {
		return forkDetails{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return forkDetails{}, false, err
	}
	return details, true, nil
}

func copyForkTurns(ctx context.Context, tx *sql.Tx, conversationID string, at float64, turns []forkTurn) error {
	for i := len(turns) - 1; i >= 0; i-- {
		turn := turns[i]
		questionID, answerID := chatRecordID(), chatRecordID()
		questionAt := math.Nextafter(at, math.Inf(1))
		at = math.Nextafter(questionAt, math.Inf(1))
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO messages (id, conversation_id, role, content, at)
			VALUES (?, ?, 'user', ?, ?), (?, ?, 'assistant', ?, ?)`,
			questionID, conversationID, turn.question.String, questionAt, answerID, conversationID, turn.answer, at); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO answer_context (message_id, question_message_id, sources, tried_step, edition_id)
			VALUES (?, ?, ?, ?, ?)`, answerID, questionID, turn.sources, turn.triedStep, turn.edition.String); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE conversations SET updated_at = ? WHERE id = ?`, at, conversationID)
	return err
}
