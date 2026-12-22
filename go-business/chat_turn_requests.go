package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"aibusiness/internal/db"
)

var (
	errChatBusy           = errors.New("conversation already has a running turn")
	errChatRequestChanged = errors.New("request ID has a different payload")
	errChatLeaseLost      = errors.New("chat turn lease lost")
)

type chatTurn struct {
	userID, requestID, conversationID string
	fingerprint, owner                string
	keepResponse                      bool
}

func newChatTurn(userID, requestID, selected, edition, message string, document *consultationDocument) chatTurn {
	keepResponse := requestID != ""
	if !keepResponse {
		requestID = chatRecordID()
	}
	fields := []string{selected, edition, message}
	if document != nil {
		fields = append(fields, document.ID, document.Revision, strconv.Itoa(document.Start), strconv.Itoa(document.End))
	}
	data, _ := json.Marshal(fields)
	hash := sha256.Sum256(data)
	return chatTurn{userID: userID, requestID: requestID, fingerprint: hex.EncodeToString(hash[:]),
		owner: chatRecordID(), keepResponse: keepResponse}
}

func (s chatStore) startTurn(ctx context.Context, turn *chatTurn, selected string) (json.RawMessage, error) {
	// A retry without an explicit conversation still belongs to the original conversation.
	err := s.read.QueryRowContext(ctx, `SELECT conversation_id FROM chat_turn_requests
		WHERE user_id = ? AND request_id = ?`, turn.userID, turn.requestID).Scan(&turn.conversationID)
	if errors.Is(err, sql.ErrNoRows) {
		turn.conversationID, err = s.prepareConversation(ctx, turn.userID, selected)
	}
	if err != nil {
		return nil, err
	}
	tx, err := db.BeginWrite(ctx, s.write)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// The conversation row serializes claims across replicas without holding a connection during generation.
	var id string
	if err := tx.QueryRowContext(ctx, db.LockRows(s.write, `SELECT id FROM conversations WHERE id = ? AND user_id = ?`),
		turn.conversationID, turn.userID).Scan(&id); err != nil {
		return nil, err
	}
	var fingerprint, conversationID string
	var replay []byte
	err = tx.QueryRowContext(ctx, `SELECT fingerprint, conversation_id, response FROM chat_turn_requests
		WHERE user_id = ? AND request_id = ?`, turn.userID, turn.requestID).Scan(&fingerprint, &conversationID, &replay)
	existing := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if existing && (fingerprint != turn.fingerprint || conversationID != id) {
		return nil, errChatRequestChanged
	}
	if replay != nil {
		return replay, nil
	}
	now := chatNow()
	if err := tx.QueryRowContext(ctx, `SELECT request_id FROM chat_turn_requests WHERE conversation_id = ?
		AND lease_until > ? AND response IS NULL LIMIT 1`, id, now).Scan(&id); err == nil {
		return nil, errChatBusy
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	// The upstream HTTP client has a five-minute ceiling. Expired owners cannot save over a newer claim.
	leaseUntil := now + (6 * time.Minute).Seconds()
	if existing {
		_, err = tx.ExecContext(ctx, `UPDATE chat_turn_requests SET owner = ?, lease_until = ?
			WHERE user_id = ? AND request_id = ?`, turn.owner, leaseUntil, turn.userID, turn.requestID)
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO chat_turn_requests
			(user_id, request_id, conversation_id, fingerprint, owner, lease_until) VALUES (?, ?, ?, ?, ?, ?)`,
			turn.userID, turn.requestID, turn.conversationID, turn.fingerprint, turn.owner, leaseUntil)
		if db.IsDuplicate(err) {
			return nil, errChatRequestChanged
		}
	}
	if err != nil {
		return nil, err
	}
	return nil, tx.Commit()
}

func (s chatStore) releaseTurn(ctx context.Context, turn chatTurn) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	// Completion and its replay body are committed together. Failed attempts may be safely retried.
	_, _ = s.write.ExecContext(ctx, `DELETE FROM chat_turn_requests
		WHERE user_id = ? AND request_id = ? AND owner = ? AND response IS NULL`, turn.userID, turn.requestID, turn.owner)
}

func (c publicChat) handleTurnStatus(w http.ResponseWriter, r *http.Request) {
	userID := c.historyUser(w, r)
	if userID == "" {
		return
	}
	requestID := r.PathValue("request_id")
	if !chatRequestIDPattern.MatchString(requestID) {
		chatFailure(w, http.StatusUnprocessableEntity, "请求 ID 不合法", nil)
		return
	}
	var conversationID string
	var leaseUntil float64
	var replay []byte
	err := c.store.read.QueryRowContext(r.Context(), `
		SELECT t.conversation_id, t.lease_until, t.response
		FROM chat_turn_requests t JOIN conversations c ON c.id = t.conversation_id
		WHERE t.user_id = ? AND c.user_id = ? AND t.request_id = ?`, userID, userID, requestID).
		Scan(&conversationID, &leaseUntil, &replay)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeJSON(w, http.StatusOK, map[string]string{"state": "unconfirmed"})
	case err != nil:
		chatFailure(w, http.StatusInternalServerError, "读取提问结果失败", err)
	case replay != nil:
		var result struct {
			MessageID string `json:"message_id"`
		}
		if err := json.Unmarshal(replay, &result); err != nil || result.MessageID == "" {
			chatFailure(w, http.StatusInternalServerError, "读取已保存回答失败", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"state": "saved", "conversation_id": conversationID, "message_id": result.MessageID,
		})
	case leaseUntil > chatNow():
		writeJSON(w, http.StatusOK, map[string]string{"state": "running"})
	default:
		writeJSON(w, http.StatusOK, map[string]string{"state": "unconfirmed"})
	}
}

func (turn chatTurn) complete(ctx context.Context, tx *sql.Tx, payload map[string]any) error {
	var result sql.Result
	var err error
	if turn.keepResponse {
		body, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		result, err = tx.ExecContext(ctx, `UPDATE chat_turn_requests SET response = ?, lease_until = 0
			WHERE user_id = ? AND request_id = ? AND owner = ? AND lease_until > ?`,
			string(body), turn.userID, turn.requestID, turn.owner, chatNow())
		if err != nil {
			return err
		}
	} else {
		result, err = tx.ExecContext(ctx, `DELETE FROM chat_turn_requests
			WHERE user_id = ? AND request_id = ? AND owner = ? AND lease_until > ?`,
			turn.userID, turn.requestID, turn.owner, chatNow())
		if err != nil {
			return err
		}
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errChatLeaseLost
	}
	return nil
}
