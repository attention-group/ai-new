package tickets

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func assignmentFixture(t *testing.T) (*Writer, *Repository, *sql.DB) {
	t.Helper()
	writer, conn := newTestWriter(t)
	_, err := conn.Exec(`
		CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT, username TEXT, role TEXT);
		INSERT INTO users VALUES ('first','客服甲','first','admin'), ('second','客服乙','second','admin'),
		 ('third','客服丙','third','admin'), ('customer','客户','customer','customer');
		CREATE TABLE ticket_assignment_events (
			ticket_id TEXT NOT NULL, revision INTEGER NOT NULL, request_id TEXT NOT NULL, action TEXT NOT NULL,
			actor_id TEXT NOT NULL, actor_name TEXT NOT NULL, requested_target_id TEXT NOT NULL,
			owner_id TEXT NOT NULL, owner_name TEXT NOT NULL, target_id TEXT NOT NULL, target_name TEXT NOT NULL,
			note TEXT NOT NULL, created_at REAL NOT NULL, PRIMARY KEY(ticket_id, revision), UNIQUE(ticket_id, request_id)
		);
	`)
	if err != nil {
		t.Fatal(err)
	}
	return writer, NewRepository(conn), conn
}

func TestAssignmentClaimsAndAcknowledgedHandoff(t *testing.T) {
	writer, read, conn := assignmentFixture(t)
	ctx := t.Context()
	first := AssignmentPerson{ID: "first", Name: "客服甲"}
	second := AssignmentPerson{ID: "second", Name: "客服乙"}
	third := AssignmentPerson{ID: "third", Name: "客服丙"}
	seedTicket(t, conn, "active", string(StatusOpen), "[]")
	seedTicket(t, conn, "unassigned", string(StatusOpen), "[]")
	seedTicket(t, conn, "finished", string(StatusClosed), "[]")

	results := make(chan error, 2)
	for i, person := range []AssignmentPerson{first, second} {
		go func() {
			_, err := writer.ChangeAssignment(ctx, "active", person, AssignmentInput{RequestID: fmt.Sprint(i), Action: "claim"})
			results <- err
		}()
	}
	if a, b := <-results, <-results; !((a == nil && errors.Is(b, ErrAssignmentChanged)) ||
		(b == nil && errors.Is(a, ErrAssignmentChanged))) {
		t.Fatalf("simultaneous claims: %v / %v", a, b)
	}
	state, err := read.ReadAssignment(ctx, "active", first.ID, 0)
	if err != nil || state.Revision != 1 || len(state.Events) != 1 {
		t.Fatalf("claimed assignment: %+v %v", state, err)
	}
	if state.Owner.ID != first.ID {
		first, second = second, first
	}
	issue := func(person AssignmentPerson, input AssignmentInput) (AssignmentResult, error) {
		return writer.ChangeAssignment(ctx, "active", person, input)
	}
	offer := AssignmentInput{RequestID: "offer", Revision: 1, Action: "offer", TargetID: second.ID, Note: " 内部排查说明 "}
	if _, err := issue(first, AssignmentInput{RequestID: "bad", Revision: 1, Action: "offer", TargetID: "customer", Note: "无效接手人"}); !errors.Is(err, ErrAssignmentTarget) {
		t.Fatalf("customer target: %v", err)
	}
	sent, err := issue(first, offer)
	if err != nil || sent.Assignment.Owner.ID != first.ID || sent.Assignment.Target.ID != second.ID || sent.AppliedRevision != 2 {
		t.Fatalf("sent offer: %+v %v", sent, err)
	}
	if _, err := issue(third, AssignmentInput{RequestID: "other", Revision: 2, Action: "accept"}); !errors.Is(err, ErrAssignmentDenied) {
		t.Fatalf("unrelated staff accepted offer: %v", err)
	}

	queue := func(viewer, scope string, want ...string) {
		t.Helper()
		rows, total, err := read.Page(ctx, ListFilter{
			AssignmentViewer: viewer, AssignmentScope: scope, Page: 1, Size: 20, AwaitingReply: true,
		})
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row["id"].(string))
			if _, ok := row["assignment"].(Assignment); !ok {
				t.Fatalf("staff summary missing: %v", row)
			}
		}
		if err != nil || total != len(want) || !slices.Equal(ids, want) {
			t.Fatalf("queue %s %s = %v / %d, want %v: %v", viewer, scope, ids, total, want, err)
		}
	}
	queue(first.ID, "mine", "active")
	queue(second.ID, "incoming", "active")
	queue(third.ID, "available", "unassigned")

	accepted, err := issue(second, AssignmentInput{RequestID: "accept", Revision: 2, Action: "accept"})
	if err != nil || accepted.Assignment.Owner.ID != second.ID || accepted.Assignment.Target.ID != "" {
		t.Fatalf("accepted offer: %+v %v", accepted, err)
	}
	replay, err := issue(first, offer)
	if err != nil || !replay.Replayed || replay.AppliedRevision != 2 || replay.Assignment.Revision != 3 {
		t.Fatalf("lost response retry replaced a later assignment: %+v %v", replay, err)
	}
	offer.Note = "替换原来说明"
	if _, err := issue(first, offer); !errors.Is(err, ErrAssignmentReplay) {
		t.Fatalf("changed payload reused request ID: %v", err)
	}
	queue(second.ID, "mine", "active")
	queue(second.ID, "incoming")
	previous, current := 2, 3
	wrong := StaffReplyGuard{ActorID: first.ID, Revision: &previous, RequestID: "old-reply"}
	if _, err := writer.ReplyForAssignment(ctx, "active", first.Name, "旧草稿", wrong); !errors.Is(err, ErrAssignmentChanged) {
		t.Fatalf("old responsibility replied: %v", err)
	}
	if _, err := writer.UpdateAssignedStatus(ctx, "active", "resolved", first, previous); !errors.Is(err, ErrAssignmentChanged) {
		t.Fatalf("old responsibility changed ticket status: %v", err)
	}
	wrong.Revision = nil
	if _, err := writer.ReplyForAssignment(ctx, "active", first.Name, "旧调用", wrong); !errors.Is(err, ErrAssignmentDenied) {
		t.Fatalf("legacy nonowner reply was allowed: %v", err)
	}
	reply := StaffReplyGuard{ActorID: second.ID, Revision: &current, RequestID: "new-reply"}
	for i := 0; i < 2; i++ {
		if _, err := writer.ReplyForAssignment(ctx, "active", second.Name, "客户可见的回复", reply); err != nil {
			t.Fatal(err)
		}
	}
	customer, _, err := read.Detail(ctx, "active", "u-1")
	raw, _ := json.Marshal(customer)
	if err != nil || strings.Contains(string(raw), "内部排查说明") || strings.Contains(string(raw), "assignment") {
		t.Fatalf("customer payload exposed internal information: %s, %v", raw, err)
	}
	var replies string
	if err := conn.QueryRow("SELECT replies FROM tickets WHERE id = 'active'").Scan(&replies); err != nil ||
		strings.Count(replies, "客户可见的回复") != 1 {
		t.Fatalf("reply was not replay-safe: %q, %v", replies, err)
	}
	history, err := read.ReadAssignment(ctx, "active", second.ID, 3)
	if err != nil || len(history.Events) != 2 || history.Events[0].Note != "内部排查说明" ||
		history.Events[0].Action != "offer" {
		t.Fatalf("history cursor: %+v %v", history, err)
	}
}

func TestAssignmentDeclineWithdrawReleaseAndInactiveOwner(t *testing.T) {
	writer, read, conn := assignmentFixture(t)
	ctx := t.Context()
	first, second := AssignmentPerson{ID: "first", Name: "甲"}, AssignmentPerson{ID: "second", Name: "乙"}
	seedTicket(t, conn, "active", string(StatusOpen), "[]")
	for i, entry := range []struct {
		person                               AssignmentPerson
		action, target, note, owner, pending string
	}{
		{first, "claim", "", "", "first", ""},
		{first, "offer", "second", "交代事项", "first", "second"},
		{second, "decline", "", "正在接待", "first", ""},
		{first, "offer", "second", "另一次交代", "first", "second"},
		{first, "cancel", "", "", "first", ""},
		{first, "release", "", "等待其他同事", "", ""},
		{first, "claim", "", "", "first", ""},
	} {
		result, err := writer.ChangeAssignment(ctx, "active", entry.person, AssignmentInput{
			RequestID: fmt.Sprintf("step-%d", i), Revision: i, Action: entry.action, TargetID: entry.target, Note: entry.note,
		})
		if err != nil || result.Assignment.Owner.ID != entry.owner || result.Assignment.Target.ID != entry.pending {
			t.Fatalf("step %d: %+v %v", i, result, err)
		}
	}
	if _, err := conn.Exec("UPDATE users SET role = 'customer' WHERE id = 'first'"); err != nil {
		t.Fatal(err)
	}
	a, err := read.ReadAssignment(ctx, "active", second.ID, 0)
	if err != nil || !slices.Equal(a.Available, []string{"claim"}) {
		t.Fatalf("inactive owner should permit a new claim: %+v, %v", a, err)
	}
	result, err := writer.ChangeAssignment(ctx, "active", second, AssignmentInput{RequestID: "new-owner", Revision: a.Revision, Action: "claim"})
	if err != nil || result.Assignment.Owner.ID != second.ID {
		t.Fatalf("recover inactive owner: %+v, %v", result, err)
	}
}
