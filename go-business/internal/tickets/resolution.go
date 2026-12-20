package tickets

import (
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

var (
	ErrInvalidResolution  = errors.New("解决方案或确认信息不完整")
	ErrResolutionStale    = errors.New("工单或解决方案已更新，请刷新后重试")
	ErrResolutionConflict = errors.New("请求编号已用于其他操作，请刷新后重试")
)

const (
	resolutionProposalKind = "resolution_proposal"
	resolutionDecisionKind = "resolution_decision"
	resolutionPending      = "awaiting_confirmation"
)

func (w *Writer) ProposeResolution(ctx context.Context, id, operator, requestID, revision, summary, verification string) (map[string]any, error) {
	operator = CleanOperator(operator)
	summary, verification = strings.TrimSpace(summary), strings.TrimSpace(verification)
	if strings.TrimSpace(requestID) == "" || strings.TrimSpace(revision) == "" || summary == "" {
		return nil, ErrInvalidResolution
	}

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

	for _, item := range ticket.Replies {
		reply, ok := item.(map[string]any)
		if !ok || reply["kind"] != resolutionProposalKind || reply["request_id"] != requestID {
			continue
		}
		if reply["revision"] != revision || reply["summary"] != summary || reply["verification"] != verification || reply["replier"] != operator {
			return nil, ErrResolutionConflict
		}
		return ticket.resolutionPayload(), nil
	}
	if revision != ticket.resolutionRevision() {
		return nil, ErrResolutionStale
	}
	if ticket.latestResolution()["state"] == resolutionPending {
		return nil, ErrResolutionStale
	}
	if err := ValidateTransition(ticket.Status, string(StatusResolved)); err != nil {
		return nil, err
	}

	content := "解决方案：" + summary
	if verification != "" {
		content += "\n\n验证方法：" + verification
	}
	reply := map[string]any{
		"kind": resolutionProposalKind, "source": "human", "replier": operator, "at": nowSeconds(), "content": content,
		"request_id": requestID, "resolution_id": requestID, "revision": revision, "summary": summary, "verification": verification,
	}
	if err := writeTransition(ctx, tx, ticket, StatusInProgress, operator, reply); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ticket.resolutionPayload(), nil
}

func (w *Writer) RespondResolution(ctx context.Context, id, owner, requestID, resolutionID, decision, note string) (map[string]any, error) {
	note = strings.TrimSpace(note)
	if strings.TrimSpace(owner) == "" || strings.TrimSpace(requestID) == "" || strings.TrimSpace(resolutionID) == "" {
		return nil, ErrInvalidResolution
	}
	var target Status
	var content string
	switch decision {
	case "confirm":
		target, content = StatusClosed, "客户确认解决方案有效"
	case "reopen":
		if note == "" {
			return nil, ErrInvalidResolution
		}
		target, content = StatusOpen, "客户重新打开工单"
	default:
		return nil, ErrInvalidResolution
	}
	if note != "" {
		content += "：" + note
	}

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
	if ticket.UserID != owner {
		return nil, &OwnershipError{OwnerID: ticket.UserID}
	}

	for _, item := range ticket.Replies {
		reply, ok := item.(map[string]any)
		if !ok || reply["source"] != "customer" || reply["request_id"] != requestID {
			continue
		}
		if reply["kind"] != resolutionDecisionKind || reply["resolution_id"] != resolutionID || reply["decision"] != decision || reply["note"] != note {
			return nil, ErrResolutionConflict
		}
		return ticket.resolutionPayload(), nil
	}
	resolution := ticket.latestResolution()
	if resolution == nil || resolution["id"] != resolutionID || resolution["state"] != resolutionPending {
		return nil, ErrResolutionStale
	}

	reply := map[string]any{
		"kind": resolutionDecisionKind, "source": "customer", "replier": ticket.UserName, "at": nowSeconds(), "content": content,
		"request_id": requestID, "resolution_id": resolutionID, "decision": decision, "note": note,
	}
	if decision == "reopen" {
		reply["reopen"] = true
	}
	if err := writeTransition(ctx, tx, ticket, target, CleanOperator(ticket.UserName), reply); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ticket.resolutionPayload(), nil
}

func (t *Ticket) resolutionPayload() map[string]any {
	result := t.payload()
	result["resolution"] = nil
	history := t.readResolutions(11)
	if len(history) > 0 {
		result["resolution"] = history[0]
		result["resolution_history"] = history[1:]
	}
	result["resolution_revision"] = t.resolutionRevision()
	return result
}

func (t *Ticket) resolutionRevision() string {
	// Replies are decoded JSON values or JSON-compatible replies built by ticket writers.
	raw, _ := json.Marshal([]any{t.ID, t.Status, t.Description, t.TriedSteps, t.Evidence, t.Replies})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (t *Ticket) latestResolution() map[string]any {
	items := t.readResolutions(1)
	if len(items) == 0 {
		return nil
	}
	return items[0]
}

func (t *Ticket) readResolutions(limit int) []map[string]any {
	var resolution map[string]any
	history := make([]map[string]any, 0, limit)
	for _, item := range t.Replies {
		reply, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if id, ok := reply["resolution_id"].(string); ok && id != "" && reply["kind"] == resolutionProposalKind && reply["source"] == "human" {
			if resolution != nil && resolution["state"] == resolutionPending {
				resolution["state"] = "superseded"
			}
			resolution = map[string]any{
				"id": id, "summary": reply["summary"], "verification": reply["verification"],
				"at": reply["at"], "replier": reply["replier"], "state": resolutionPending,
			}
			if len(history) == limit {
				copy(history, history[1:])
				history = history[:limit-1]
			}
			history = append(history, resolution)
			continue
		}
		if resolution == nil || resolution["state"] != resolutionPending || reply["source"] != "customer" {
			continue
		}
		if reply["kind"] == resolutionDecisionKind && reply["resolution_id"] == resolution["id"] && reply["decision"] == "confirm" {
			resolution["state"] = "confirmed"
			resolution["decision_note"] = reply["note"]
		} else if reply["reopen"] == true {
			resolution["state"] = "reopened"
			if reply["kind"] == resolutionDecisionKind {
				resolution["decision_note"] = reply["note"]
			} else {
				resolution["decision_note"] = reply["content"]
			}
		}
	}
	if resolution != nil && resolution["state"] == resolutionPending {
		switch Status(t.Status) {
		case StatusInProgress, StatusResolved:
		case StatusClosed:
			resolution["state"] = "closed"
		default:
			resolution["state"] = "reopened"
		}
	}
	slices.Reverse(history)
	return history
}
