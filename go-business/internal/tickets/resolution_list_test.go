package tickets

import (
	"slices"
	"testing"
)

func TestPendingResolutionQueueScopesAndPagesByProposalTime(t *testing.T) {
	repo, conn := newTestRepo(t)
	insertTicket(t, conn, "first", "u1", "resolved", 90, `[
		"旧回复", {"source":"human","kind":"resolution_proposal","resolution_id":"old","at":600},
		{"source":"customer","reopen":true,"at":700},
		{"source":"human","kind":"resolution_proposal","resolution_id":"latest","summary":"已更新","at":120}]`)
	insertTicket(t, conn, "second", "u1", "resolved", 20, `[
		{"source":"human","kind":"resolution_proposal","resolution_id":"p2","at":220},
		{"source":"customer","kind":"resolution_decision","decision":"confirm","resolution_id":"old"},
		{"source":"customer","reopen":"true"}, {"source":"customer","reopen":1}]`)
	insertTicket(t, conn, "foreign", "u2", "resolved", 10, `[{"source":"human","kind":"resolution_proposal","resolution_id":"p3","at":30}]`)
	insertTicket(t, conn, "reopened-then-resolved", "u1", "resolved", 10, `[
		{"source":"human","kind":"resolution_proposal","resolution_id":"p4","at":50},{"source":"customer","reopen":true}]`)
	insertTicket(t, conn, "confirmed", "u1", "resolved", 10, `[
		{"source":"human","kind":"resolution_proposal","resolution_id":"p5","at":60},
		{"source":"customer","kind":"resolution_decision","decision":"confirm","resolution_id":"p5"}]`)
	insertTicket(t, conn, "legacy", "u1", "resolved", 10, `[
		{"source":"human","kind":"resolution_proposal","resolution_id":123}, "无提案"]`)
	insertTicket(t, conn, "invalid-json", "u1", "resolved", 10, `invalid`)
	insertTicket(t, conn, "legacy-object", "u1", "resolved", 10, `{"a":{"source":"human","kind":"resolution_proposal","resolution_id":"p6"}}`)

	filter := ListFilter{UserID: "u1", ResolutionState: resolutionPending, Direction: "customer_reply_desc", Page: 1, Size: 1}
	first := requireResolutionPage(t, repo, filter, 2, "first")
	resolution := requireResolution(t, first[0], "latest", resolutionPending, StatusResolved)
	if resolution["summary"] != "已更新" || first[0]["resolution_revision"] != nil {
		t.Fatalf("list resolution = %#v", first[0])
	}
	filter.Page = 2
	requireResolutionPage(t, repo, filter, 2, "second")
	filter.Page = 3
	requireResolutionPage(t, repo, filter, 2)

	filter.Page, filter.Size, filter.Statuses = 1, 10, []string{"open"}
	requireResolutionPage(t, repo, filter, 0)

	filter = ListFilter{ResolutionState: resolutionPending, Page: 1, Size: 10}
	requireResolutionPage(t, repo, filter, 3, "foreign", "first", "second")
}

func TestReopenedResolutionQueueSortsAndComposesWithAwaitingReply(t *testing.T) {
	repo, conn := newTestRepo(t)
	insertTicket(t, conn, "old-reopen", "u1", "in_progress", 10, `[
		{"source":"human","kind":"resolution_proposal","resolution_id":"p1","at":50},
		{"source":"customer","reopen":true,"at":100,"content":"仍有问题"},
		{"source":"customer","kind":"resolution_decision","decision":"confirm","resolution_id":"p1","at":300}]`)
	insertTicket(t, conn, "new-reopen", "u1", "open", 10, `[
		{"source":"human","kind":"resolution_proposal","resolution_id":"p2","at":10},
		{"source":"customer","kind":"resolution_decision","decision":"reopen","resolution_id":"p2","reopen":true,"at":200,"note":"问题复现"},
		{"source":"human","at":300}]`)
	insertTicket(t, conn, "anomalous-confirm-first", "u1", "open", 10, `[
		{"source":"human","kind":"resolution_proposal","resolution_id":"p3","at":20},
		{"source":"customer","kind":"resolution_decision","decision":"confirm","resolution_id":"p3","at":40},
		{"source":"customer","reopen":true,"at":500}]`)
	insertTicket(t, conn, "closed-after-reopen", "u1", "closed", 10, `[
		{"source":"human","kind":"resolution_proposal","resolution_id":"p4","at":30},
		{"source":"customer","reopen":true,"at":500}]`)
	insertTicket(t, conn, "ordinary", "u1", "open", 10, `[{"source":"customer","reopen":true,"at":300}]`)

	filter := ListFilter{UserID: "u1", ResolutionState: "reopened", Page: 1, Size: 10}
	items := requireResolutionPage(t, repo, filter, 2, "new-reopen", "old-reopen")
	requireResolution(t, items[0], "p2", "reopened", StatusOpen)
	requireResolution(t, items[1], "p1", "reopened", StatusInProgress)
	filter.AwaitingReply = true
	items = requireResolutionPage(t, repo, filter, 1, "old-reopen")
	if items[0]["waiting_since"] != float64(100) {
		t.Fatalf("waiting_since = %#v", items[0]["waiting_since"])
	}

	filter = ListFilter{UserID: "u1", Page: 1, Size: 10}
	items = requireResolutionPage(t, repo, filter, 5, "anomalous-confirm-first", "closed-after-reopen", "new-reopen", "old-reopen", "ordinary")
	requireResolution(t, items[0], "p3", "confirmed", StatusOpen)
	if _, exists := items[4]["resolution"]; exists {
		t.Fatalf("ordinary ticket resolution = %#v", items[4]["resolution"])
	}
}

func requireResolutionPage(t *testing.T, repo *Repository, filter ListFilter, wantTotal int, wantIDs ...string) []map[string]any {
	t.Helper()
	items, total, err := repo.Page(t.Context(), filter)
	if err != nil {
		t.Fatal(err)
	}
	ids := itemIDs(map[string]any{"items": items})
	if total != wantTotal || !slices.Equal(ids, wantIDs) {
		t.Fatalf("page ids = %v, total = %d, expected ids = %v, total = %d", ids, total, wantIDs, wantTotal)
	}
	return items
}
