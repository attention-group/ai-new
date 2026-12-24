package tickets

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"aibusiness/internal/db"
)

var (
	ErrAssignmentChanged = errors.New("工单负责人已变化，请刷新后重试")
	ErrAssignmentDenied  = errors.New("当前负责人或工单状态不允许此操作")
	ErrAssignmentTarget  = errors.New("所选客服当前无法接手")
	ErrAssignmentReplay  = errors.New("请求已用于另一项操作")
	ErrAssignmentInput   = errors.New("交接资料不合法")
)

const activeAssignmentStatuses = "('open','in_progress','transferred_human')"

type AssignmentPerson struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Assignment struct {
	Revision int              `json:"revision"`
	Owner    AssignmentPerson `json:"owner"`
	Target   AssignmentPerson `json:"target"`
	Changed  float64          `json:"changed_at"`
}

type AssignmentEvent struct {
	Assignment
	Actor  AssignmentPerson `json:"actor"`
	Action string           `json:"action"`
	Note   string           `json:"note"`
}

type AssignmentDetail struct {
	Assignment
	Available []string          `json:"available"`
	Events    []AssignmentEvent `json:"events"`
	HasOlder  bool              `json:"has_older"`
}

type AssignmentInput struct {
	RequestID string
	Revision  int
	Action    string
	TargetID  string
	Note      string
}

type AssignmentResult struct {
	AppliedRevision int        `json:"applied_revision"`
	Replayed        bool       `json:"replayed"`
	Assignment      Assignment `json:"assignment"`
}

type assignmentReceipt struct {
	AssignmentEvent
	requestedTarget string
}

const assignmentFields = `revision, owner_id, owner_name, target_id, target_name, created_at`

const assignmentEventFields = assignmentFields + ", actor_id, actor_name, action, note, requested_target_id"

func scanAssignment(row interface{ Scan(...any) error }) (assignmentReceipt, error) {
	var e assignmentReceipt
	err := row.Scan(&e.Revision, &e.Owner.ID, &e.Owner.Name, &e.Target.ID, &e.Target.Name,
		&e.Changed, &e.Actor.ID, &e.Actor.Name, &e.Action, &e.Note, &e.requestedTarget)
	return e, err
}

func currentAssignment(ctx context.Context, tx *sql.Tx, ticketID string) (Assignment, error) {
	event, err := scanAssignment(tx.QueryRowContext(ctx, "SELECT "+assignmentEventFields+
		" FROM ticket_assignment_events WHERE ticket_id = ? ORDER BY revision DESC LIMIT 1", ticketID))
	if errors.Is(err, sql.ErrNoRows) {
		return Assignment{}, nil
	}
	return event.Assignment, err
}

func eligibleAssignee(ctx context.Context, tx *sql.Tx, id string) (AssignmentPerson, error) {
	if id == "" {
		return AssignmentPerson{}, nil
	}
	var p AssignmentPerson
	err := tx.QueryRowContext(ctx, `
		SELECT id, COALESCE(NULLIF(TRIM(name), ''), NULLIF(TRIM(username), ''), id)
		FROM users WHERE id = ? AND LOWER(TRIM(role)) = 'admin'`, id).Scan(&p.ID, &p.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return AssignmentPerson{}, nil
	}
	if err == nil {
		p.Name = CleanOperator(p.Name)
	}
	return p, err
}

func assignmentActions(status string, a Assignment, ownerIsStaff bool, actorID string) []string {
	if status != string(StatusOpen) && status != string(StatusInProgress) && status != string(StatusTransferredHuman) {
		return []string{}
	}
	if a.Owner.ID == "" || !ownerIsStaff {
		return []string{"claim"}
	}
	if a.Owner.ID == actorID {
		if a.Target.ID != "" {
			return []string{"reply", "cancel"}
		}
		return []string{"reply", "offer", "release"}
	}
	if a.Target.ID == actorID {
		return []string{"accept", "decline"}
	}
	return []string{}
}

func assignmentInputValid(input AssignmentInput) bool {
	if input.RequestID == "" || len(input.RequestID) > 64 || input.Revision < 0 ||
		len(input.TargetID) > 255 || utf8.RuneCountInString(input.Note) > 500 {
		return false
	}
	switch input.Action {
	case "offer":
		return input.TargetID != "" && input.Note != ""
	case "claim", "cancel", "accept":
		return input.TargetID == "" && input.Note == ""
	case "decline", "release":
		return input.TargetID == ""
	default:
		return false
	}
}

func assignmentTransition(ctx context.Context, tx *sql.Tx, ticket *Ticket, a Assignment,
	actor AssignmentPerson, input AssignmentInput) (Assignment, error) {
	owner, err := eligibleAssignee(ctx, tx, a.Owner.ID)
	if err != nil {
		return Assignment{}, err
	}
	if !slices.Contains(assignmentActions(ticket.Status, a, owner.ID != "", actor.ID), input.Action) {
		return Assignment{}, ErrAssignmentDenied
	}
	next := a
	switch input.Action {
	case "claim", "accept":
		next.Owner = actor
		next.Target = AssignmentPerson{}
	case "offer":
		recipient, err := eligibleAssignee(ctx, tx, input.TargetID)
		if err != nil {
			return Assignment{}, err
		}
		if recipient.ID == "" || recipient.ID == actor.ID {
			return Assignment{}, ErrAssignmentTarget
		}
		next.Target = recipient
	case "cancel", "decline":
		next.Target = AssignmentPerson{}
	case "release":
		next.Owner = AssignmentPerson{}
	}
	next.Revision++
	next.Changed = nowSeconds()
	return next, nil
}

func assignmentReplyPermission(ctx context.Context, tx *sql.Tx, ticketID, actorID string, revision *int) error {
	assignment, err := currentAssignment(ctx, tx, ticketID)
	if err != nil {
		return err
	}
	if revision != nil && *revision != assignment.Revision {
		return ErrAssignmentChanged
	}
	if assignment.Owner.ID != actorID && (revision != nil || assignment.Owner.ID != "") {
		return ErrAssignmentDenied
	}
	return nil
}

func (w *Writer) UpdateAssignedStatus(ctx context.Context, id, status string, actor AssignmentPerson, revision int) (map[string]any, error) {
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
	if err := assignmentReplyPermission(ctx, tx, id, actor.ID, &revision); err != nil {
		return nil, err
	}
	if err := applyTransition(ctx, tx, ticket, Status(status), CleanOperator(actor.Name), nil); err != nil {
		return nil, err
	}
	return ticket.payload(), tx.Commit()
}

func (w *Writer) ChangeAssignment(ctx context.Context, ticketID string, actor AssignmentPerson, input AssignmentInput) (AssignmentResult, error) {
	input.Note = strings.TrimSpace(input.Note)
	if !assignmentInputValid(input) {
		return AssignmentResult{}, ErrAssignmentInput
	}
	tx, err := db.BeginWrite(ctx, w.db)
	if err != nil {
		return AssignmentResult{}, err
	}
	defer tx.Rollback()
	ticket, err := w.loadForWrite(ctx, tx, ticketID)
	if err != nil {
		return AssignmentResult{}, err
	}
	current, err := currentAssignment(ctx, tx, ticketID)
	if err != nil {
		return AssignmentResult{}, err
	}

	receipt, err := scanAssignment(tx.QueryRowContext(ctx, "SELECT "+assignmentEventFields+
		" FROM ticket_assignment_events WHERE ticket_id = ? AND request_id = ?", ticketID, input.RequestID))
	if err == nil {
		if receipt.Actor.ID != actor.ID || receipt.Action != input.Action || receipt.requestedTarget != input.TargetID ||
			receipt.Note != input.Note || receipt.Revision != input.Revision+1 {
			return AssignmentResult{}, ErrAssignmentReplay
		}
		return AssignmentResult{AppliedRevision: receipt.Revision, Replayed: true, Assignment: current}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return AssignmentResult{}, err
	}
	if current.Revision != input.Revision {
		return AssignmentResult{}, ErrAssignmentChanged
	}
	next, err := assignmentTransition(ctx, tx, ticket, current, actor, input)
	if err != nil {
		return AssignmentResult{}, err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO ticket_assignment_events (
			ticket_id, revision, request_id, action, actor_id, actor_name, requested_target_id,
			owner_id, owner_name, target_id, target_name, note, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, ticketID, next.Revision, input.RequestID,
		input.Action, actor.ID, actor.Name, input.TargetID, next.Owner.ID, next.Owner.Name,
		next.Target.ID, next.Target.Name, input.Note, next.Changed)
	if err != nil {
		return AssignmentResult{}, err
	}
	return AssignmentResult{AppliedRevision: next.Revision, Assignment: next}, tx.Commit()
}

func (r *Repository) ReadAssignment(ctx context.Context, ticketID, actorID string, before int) (AssignmentDetail, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return AssignmentDetail{}, err
	}
	defer tx.Rollback()
	var status string
	if err := tx.QueryRowContext(ctx, "SELECT status FROM tickets WHERE id = ?", ticketID).Scan(&status); err != nil {
		return AssignmentDetail{}, err
	}
	a, err := currentAssignment(ctx, tx, ticketID)
	if err != nil {
		return AssignmentDetail{}, err
	}
	owner, err := eligibleAssignee(ctx, tx, a.Owner.ID)
	if err != nil {
		return AssignmentDetail{}, err
	}
	result := AssignmentDetail{Assignment: a, Available: assignmentActions(status, a, owner.ID != "", actorID),
		Events: []AssignmentEvent{}}
	const pageSize = 20
	query := "SELECT " + assignmentEventFields + " FROM ticket_assignment_events WHERE ticket_id = ?"
	args := []any{ticketID}
	if before > 0 {
		query += " AND revision < ?"
		args = append(args, before)
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY revision DESC LIMIT ?", append(args, pageSize+1)...)
	if err != nil {
		return AssignmentDetail{}, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(result.Events) == pageSize {
			result.HasOlder = true
			break
		}
		event, err := scanAssignment(rows)
		if err != nil {
			return AssignmentDetail{}, err
		}
		result.Events = append(result.Events, event.AssignmentEvent)
	}
	return result, rows.Err()
}
