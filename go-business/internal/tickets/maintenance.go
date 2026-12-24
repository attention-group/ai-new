package tickets

import (
	"aibusiness/internal/db"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
)

var (
	ErrCustomerReplyClosed   = errors.New("当前工单状态下无法留言")
	ErrCustomerReopenState   = errors.New("仅已解决的工单可以重新打开，请刷新工单")
	ErrCustomerReplyConflict = errors.New("这条留言已提交，请刷新工单")
)

func (w *Writer) CustomerReply(ctx context.Context, id, owner, requestID, content string, reopen bool) error {
	tx, err := db.BeginWrite(ctx, w.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ticket, err := w.loadForWrite(ctx, tx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if ticket.UserID != owner {
		return &OwnershipError{OwnerID: ticket.UserID}
	}
	for _, item := range ticket.Replies {
		reply, ok := item.(map[string]any)
		if ok && reply["source"] == "customer" && reply["request_id"] == requestID {
			if reply["content"] == content && (reply["reopen"] == true) == reopen {
				return nil
			}
			return ErrCustomerReplyConflict
		}
	}
	reply := map[string]any{"replier": ticket.UserName, "content": content, "at": nowSeconds(), "source": "customer", "request_id": requestID}
	status := Status(ticket.Status)
	if reopen {
		if status != StatusResolved {
			return ErrCustomerReopenState
		}
		reply["reopen"] = true
		if err := writeTransition(ctx, tx, ticket, StatusOpen, CleanOperator(ticket.UserName), reply); err != nil {
			return err
		}
		return tx.Commit()
	}
	switch status {
	case StatusOpen, StatusInProgress, StatusTransferredHuman:
	default:
		return ErrCustomerReplyClosed
	}
	if err := appendReply(ctx, tx, ticket, reply); err != nil {
		return err
	}
	return tx.Commit()
}

func appendReply(ctx context.Context, tx *sql.Tx, ticket *Ticket, reply map[string]any) error {
	ticket.Replies = append(ticket.Replies, reply)
	encoded, err := encodeReplies(ticket.Replies)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE tickets SET replies = ? WHERE id = ?", encoded, ticket.ID)
	return err
}

type StaffReplyGuard struct {
	ActorID, RequestID string
	Revision           *int
}

func (w *Writer) Reply(ctx context.Context, id, replier, content string) (map[string]any, error) {
	return w.reply(ctx, id, replier, content, nil)
}

func (w *Writer) ReplyForAssignment(ctx context.Context, id, replier, content string, guard StaffReplyGuard) (map[string]any, error) {
	return w.reply(ctx, id, replier, content, &guard)
}

func (w *Writer) reply(ctx context.Context, id, replier, content string, guard *StaffReplyGuard) (map[string]any, error) {
	tx, err := db.BeginWrite(ctx, w.db)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	ticket, err := w.loadForWrite(ctx, tx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	reply := map[string]any{"replier": replier, "content": content, "at": nowSeconds(), "source": "human"}
	if guard != nil {
		if guard.RequestID != "" {
			token := sha256.Sum256([]byte(guard.ActorID + "\x00" + guard.RequestID))
			requestID := hex.EncodeToString(token[:])
			for _, raw := range ticket.Replies {
				previous, valid := raw.(map[string]any)
				if !valid || previous["source"] != "human" || previous["request_id"] != requestID {
					continue
				}
				if previous["content"] != content {
					return nil, ErrAssignmentReplay
				}
				return ticket.payload(), nil
			}
			reply["request_id"] = requestID
		}
		if err := assignmentReplyPermission(ctx, tx, id, guard.ActorID, guard.Revision); err != nil {
			return nil, err
		}
	}
	if ticket.Status == string(StatusInProgress) {
		if err := appendReply(ctx, tx, ticket, reply); err != nil {
			return nil, err
		}
	} else if err := applyTransition(ctx, tx, ticket, StatusInProgress, replier, reply); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ticket.payload(), nil
}

type ExpirationResult struct {
	TimeoutSeconds int      `json:"timeout_seconds"`
	Deadline       float64  `json:"deadline"`
	Scanned        int      `json:"scanned"`
	Closed         int      `json:"closed"`
	ClosedIDs      []string `json:"closed_ids"`
	Remaining      int      `json:"remaining"`
}

func (w *Writer) ExpirePending(ctx context.Context, timeout, limit int) (ExpirationResult, error) {
	now := nowSeconds()
	result := ExpirationResult{TimeoutSeconds: timeout, Deadline: now - float64(timeout), ClosedIDs: []string{}}
	tx, err := db.BeginWrite(ctx, w.db)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()

	const filter = " FROM tickets WHERE status = ? AND created_at <= ?"
	rows, err := tx.QueryContext(ctx, db.LockRows(w.db, "SELECT id"+filter+" ORDER BY created_at, id LIMIT ?"),
		StatusPendingConfirm, result.Deadline, limit)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return result, err
		}
		result.ClosedIDs = append(result.ClosedIDs, id)
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	if err := rows.Close(); err != nil {
		return result, err
	}
	for _, id := range result.ClosedIDs {
		ticket, err := w.loadForWrite(ctx, tx, id)
		if err != nil {
			return result, err
		}
		reply := map[string]any{
			"replier": systemReplier,
			"content": fmt.Sprintf("待确认超时（阈值 %d 秒）自动关闭", timeout),
			"at":      now,
		}
		if err := applyTransition(ctx, tx, ticket, StatusClosed, DefaultOperator, reply); err != nil {
			return result, err
		}
	}
	result.Scanned = len(result.ClosedIDs)
	result.Closed = result.Scanned
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*)"+filter, StatusPendingConfirm, result.Deadline).Scan(&result.Remaining); err != nil {
		return result, err
	}
	return result, tx.Commit()
}
