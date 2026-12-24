package tickets

import (
	"context"
	"database/sql"
	"strings"
)

func assignmentQueueScope(filter ListFilter, where string, args []any) (string, []any) {
	if filter.AssignmentScope == "" || filter.AssignmentScope == "all" {
		return where, args
	}
	where += " AND status IN " + activeAssignmentStatuses
	const queue = ` FROM ticket_assignment_events e WHERE e.ticket_id = tickets.id ORDER BY e.revision DESC LIMIT 1`
	switch filter.AssignmentScope {
	case "mine":
		where += " AND (SELECT e.owner_id" + queue + ") = ?"
		args = append(args, filter.AssignmentViewer)
	case "incoming":
		where += " AND (SELECT e.target_id" + queue + ") = ?"
		args = append(args, filter.AssignmentViewer)
	case "available":
		where += ` AND NOT EXISTS (SELECT 1 FROM users staff
			WHERE LOWER(TRIM(staff.role)) = 'admin' AND staff.id = (SELECT e.owner_id` + queue + "))"
	}
	return where, args
}

func addAssignmentCards(ctx context.Context, tx *sql.Tx, items []map[string]any) error {
	byID := make(map[string]map[string]any, len(items))
	args := make([]any, 0, len(items))
	for _, ticket := range items {
		id := ticket["id"].(string)
		ticket["assignment"] = Assignment{}
		byID[id] = ticket
		args = append(args, id)
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT e.ticket_id, e.revision, e.owner_id, e.owner_name, e.target_id, e.target_name, e.created_at
		FROM ticket_assignment_events e WHERE e.ticket_id IN (?`+strings.Repeat(", ?", len(items)-1)+`)
		  AND e.revision = (SELECT MAX(latest.revision) FROM ticket_assignment_events latest WHERE latest.ticket_id = e.ticket_id)`,
		args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var state Assignment
		if err := rows.Scan(&id, &state.Revision, &state.Owner.ID, &state.Owner.Name, &state.Target.ID, &state.Target.Name, &state.Changed); err != nil {
			return err
		}
		byID[id]["assignment"] = state
	}
	return rows.Err()
}
