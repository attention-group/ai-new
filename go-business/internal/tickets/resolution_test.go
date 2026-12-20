package tickets

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestResolutionProposalRequiresCurrentRevision(t *testing.T) {
	ctx := context.Background()
	writer, conn := newTestWriter(t)
	repo := NewRepository(conn)
	seedTicket(t, conn, "T-1", string(StatusOpen), `[]`)
	seedTicket(t, conn, "T-2", string(StatusOpen), `[]`)
	detail := readResolutionDetail(t, repo, "T-1")
	if detail["resolution"] != nil {
		t.Fatalf("legacy detail resolution = %#v", detail["resolution"])
	}
	revision := detail["resolution_revision"].(string)
	if revision == "" {
		t.Fatal("missing revision")
	}
	if _, err := writer.ProposeResolution(ctx, "T-2", "客服", "p1", revision, "重装", ""); !errors.Is(err, ErrResolutionStale) {
		t.Fatalf("cross-ticket revision error = %v", err)
	}
	if err := writer.CustomerReply(ctx, "T-1", "u-1", "customer-update", "仍不能导出", false); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.ProposeResolution(ctx, "T-1", "客服", "p1", revision, "重装", ""); !errors.Is(err, ErrResolutionStale) {
		t.Fatalf("stale revision error = %v", err)
	}
	if got := transitionCount(t, conn, "T-1"); got != 0 {
		t.Fatalf("stale proposal made %d transitions", got)
	}
	beforeEvidenceUpdate := readResolutionDetail(t, repo, "T-1")["resolution_revision"].(string)
	if _, err := conn.Exec("UPDATE tickets SET evidence = ? WHERE id = ?", "新转人工排查材料", "T-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.ProposeResolution(ctx, "T-1", "客服", "p1", beforeEvidenceUpdate, "重装", ""); !errors.Is(err, ErrResolutionStale) {
		t.Fatalf("stale handoff context error = %v", err)
	}
	fresh := readResolutionDetail(t, repo, "T-1")["resolution_revision"].(string)
	for range 2 {
		proposed, err := writer.ProposeResolution(ctx, "T-1", "客服", "p1", fresh, "安装更新", "重试导出")
		if err != nil {
			t.Fatal(err)
		}
		requireResolution(t, proposed, "p1", resolutionPending, StatusInProgress)
	}
	if _, err := writer.ProposeResolution(ctx, "T-1", "客服", "p1", fresh, "修改后的方案", "重试导出"); !errors.Is(err, ErrResolutionConflict) {
		t.Fatalf("changed-payload error = %v", err)
	}
	detail = readResolutionDetail(t, repo, "T-1")
	resolution := requireResolution(t, detail, "p1", resolutionPending, StatusInProgress)
	if resolution["summary"] != "安装更新" || resolution["verification"] != "重试导出" || resolution["replier"] != "客服" || resolution["at"].(float64) <= 0 {
		t.Fatalf("resolution = %#v", resolution)
	}
	timeline := detail["reply_timeline"].(replyTimeline)
	if timeline.Total != 2 || timeline.Items[1]["kind"] != resolutionProposalKind || !strings.Contains(timeline.Items[1]["content"].(string), "重试导出") {
		t.Fatalf("timeline = %#v", timeline)
	}
	if got := transitionCount(t, conn, "T-1"); got != 1 {
		t.Fatalf("proposal and replay made %d transitions", got)
	}
	if _, err := writer.RespondResolution(ctx, "T-1", "u-1", "customer-update", "p1", "confirm", ""); !errors.Is(err, ErrResolutionConflict) {
		t.Fatalf("reusing an ordinary reply request ID error = %v", err)
	}
}

func TestResolutionDecisionsMatchTheCurrentProposal(t *testing.T) {
	ctx := context.Background()
	writer, conn := newTestWriter(t)
	repo := NewRepository(conn)
	seedTicket(t, conn, "T-1", string(StatusTransferredHuman), `[]`)
	seedTicket(t, conn, "T-2", string(StatusResolved), `[]`)
	revision := readResolutionDetail(t, repo, "T-1")["resolution_revision"].(string)
	if _, err := writer.ProposeResolution(ctx, "T-1", "客服", "p1", revision, "首次方案", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.RespondResolution(ctx, "T-2", "u-1", "r1", "p1", "confirm", ""); !errors.Is(err, ErrResolutionStale) {
		t.Fatalf("cross-ticket response error = %v", err)
	}
	if _, err := writer.RespondResolution(ctx, "T-1", "u-1", "r1", "p1", "reopen", " "); !errors.Is(err, ErrInvalidResolution) {
		t.Fatalf("empty reopen note error = %v", err)
	}
	reopened, err := writer.RespondResolution(ctx, "T-1", "u-1", "r1", "p1", "reopen", "问题仍在")
	if err != nil {
		t.Fatal(err)
	}
	requireResolution(t, reopened, "p1", "reopened", StatusOpen)
	lastReply := reopened["replies"].([]any)[1].(map[string]any)
	if lastReply["reopen"] != true || lastReply["source"] != "customer" || !strings.Contains(lastReply["content"].(string), "问题仍在") {
		t.Fatalf("response reply = %#v", lastReply)
	}
	if _, err := writer.RespondResolution(ctx, "T-1", "foreign-owner", "r1", "p1", "reopen", "问题仍在"); err == nil {
		t.Fatal("cross-owner replay succeeded")
	} else {
		var ownership *OwnershipError
		if !errors.As(err, &ownership) {
			t.Fatalf("cross-owner replay error = %v", err)
		}
	}
	secondRevision := reopened["resolution_revision"].(string)
	if _, err := writer.ProposeResolution(ctx, "T-1", "客服", "p2", secondRevision, "第二次方案", ""); err != nil {
		t.Fatal(err)
	}
	replayed, err := writer.RespondResolution(ctx, "T-1", "u-1", "r1", "p1", "reopen", "问题仍在")
	if err != nil {
		t.Fatal(err)
	}
	requireResolution(t, replayed, "p2", resolutionPending, StatusInProgress)
	if _, err := writer.RespondResolution(ctx, "T-1", "u-1", "r1", "p1", "reopen", "变更理由"); !errors.Is(err, ErrResolutionConflict) {
		t.Fatalf("changed-payload replay error = %v", err)
	}
	if _, err := writer.RespondResolution(ctx, "T-1", "u-1", "r2", "p1", "confirm", ""); !errors.Is(err, ErrResolutionStale) {
		t.Fatalf("superseded proposal error = %v", err)
	}
	for range 2 {
		confirmed, err := writer.RespondResolution(ctx, "T-1", "u-1", "r2", "p2", "confirm", "已恢复")
		if err != nil {
			t.Fatal(err)
		}
		requireResolution(t, confirmed, "p2", "confirmed", StatusClosed)
	}
	if got := transitionCount(t, conn, "T-1"); got != 4 {
		t.Fatalf("two proposals, reopen and confirm made %d transitions", got)
	}
}

func TestResolutionTracksLegacyReopenAndAdministrativeClosure(t *testing.T) {
	ctx := context.Background()
	writer, conn := newTestWriter(t)
	repo := NewRepository(conn)
	for _, id := range []string{"legacy-reopen", "admin-close"} {
		seedTicket(t, conn, id, string(StatusInProgress), `[]`)
		revision := readResolutionDetail(t, repo, id)["resolution_revision"].(string)
		if _, err := writer.ProposeResolution(ctx, id, "客服", "p1", revision, "更新软件", ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.CustomerReply(ctx, "legacy-reopen", "u-1", "legacy-r1", "仍需排查", true); !errors.Is(err, ErrCustomerResolutionRequired) {
		t.Fatalf("legacy reopen without a proposal ID: %v", err)
	}
	// Historical records may already contain an ordinary reopen alongside a proposal.
	if _, err := conn.Exec("UPDATE tickets SET status = ?, replies = ? WHERE id = ?", StatusOpen,
		`[{"source":"human","kind":"resolution_proposal","resolution_id":"p1","summary":"更新软件"},{"source":"customer","reopen":true,"content":"仍需排查"}]`, "legacy-reopen"); err != nil {
		t.Fatal(err)
	}
	requireResolution(t, readResolutionDetail(t, repo, "legacy-reopen"), "p1", "reopened", StatusOpen)
	if _, err := writer.UpdateStatus(ctx, "legacy-reopen", string(StatusResolved)); err != nil {
		t.Fatal(err)
	}
	requireResolution(t, readResolutionDetail(t, repo, "legacy-reopen"), "p1", "reopened", StatusResolved)
	if _, err := writer.RespondResolution(ctx, "legacy-reopen", "u-1", "r2", "p1", "confirm", ""); !errors.Is(err, ErrResolutionStale) {
		t.Fatalf("reopened proposal error = %v", err)
	}
	if _, err := writer.UpdateStatus(ctx, "admin-close", string(StatusClosed)); err != nil {
		t.Fatal(err)
	}
	requireResolution(t, readResolutionDetail(t, repo, "admin-close"), "p1", "closed", StatusClosed)
}

func TestConcurrentResolutionDecisionsCanOnlyTransitionOnce(t *testing.T) {
	ctx := context.Background()
	writer, conn := newTestWriter(t)
	seedTicket(t, conn, "T-1", string(StatusOpen), `[]`)
	revision := readResolutionDetail(t, NewRepository(conn), "T-1")["resolution_revision"].(string)
	if _, err := writer.ProposeResolution(ctx, "T-1", "客服", "p1", revision, "更新软件", ""); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for _, decision := range []string{"confirm", "reopen"} {
		go func() {
			_, err := writer.RespondResolution(ctx, "T-1", "u-1", "request-"+decision, "p1", decision, "反馈")
			results <- err
		}()
	}
	succeeded := 0
	for range 2 {
		err := <-results
		if err == nil {
			succeeded++
		} else if !errors.Is(err, ErrResolutionStale) {
			t.Fatalf("competing response error = %v", err)
		}
	}
	if succeeded != 1 || transitionCount(t, conn, "T-1") != 2 {
		t.Fatalf("successful responses = %d, expected one additional transition", succeeded)
	}
}

func readResolutionDetail(t *testing.T, repo *Repository, id string) map[string]any {
	t.Helper()
	detail, _, err := repo.Detail(context.Background(), id, "u-1")
	if err != nil {
		t.Fatal(err)
	}
	return detail
}

func requireResolution(t *testing.T, payload map[string]any, id, state string, status Status) map[string]any {
	t.Helper()
	resolution, ok := payload["resolution"].(map[string]any)
	if !ok || resolution["id"] != id || resolution["state"] != state || payload["status"] != string(status) {
		t.Fatalf("status = %v, resolution = %#v; expected %s, %s/%s", payload["status"], payload["resolution"], status, id, state)
	}
	return resolution
}

func TestResolutionKeepsTicketActiveUntilCustomerConfirms(t *testing.T) {
	ctx := t.Context()
	for _, scenario := range []string{"duplicate while awaiting", "recurrence after confirmation", "filters and statistics"} {
		t.Run(scenario, func(t *testing.T) {
			writer, conn := newTestWriter(t)
			repo := NewRepository(conn)
			input := CreateInput{UserID: "u-1", UserName: "Customer", Description: "Cannot export"}
			original, created, err := writer.Create(ctx, input)
			if err != nil || !created {
				t.Fatalf("create: created=%t err=%v", created, err)
			}
			id := original["id"].(string)
			if _, err := writer.Confirm(ctx, id, "Customer"); err != nil {
				t.Fatal(err)
			}
			revision := readResolutionDetail(t, repo, id)["resolution_revision"].(string)
			if _, err := writer.ProposeResolution(ctx, id, "Support", "proposal", revision, "Update the app", "Retry export"); err != nil {
				t.Fatal(err)
			}

			checkClassification := func(active, settled, samples int) {
				t.Helper()
				stats, _, err := repo.Statistics(ctx, input.UserID, nil)
				if err != nil {
					t.Fatal(err)
				}
				if stats["active"].(map[string]any)["count"] != active ||
					stats["settled"].(map[string]any)["count"] != settled ||
					stats["handling_duration"].(map[string]any)["sample_size"] != samples {
					t.Errorf("active=%v settled=%v durations=%v; want %d active, %d settled, %d samples",
						stats["active"], stats["settled"], stats["handling_duration"], active, settled, samples)
				}
				activeFilter := ListFilter{UserID: input.UserID, Statuses: []string{"pending_confirm", "open", "in_progress", "transferred_human"}, Page: 1, Size: 10}
				settledFilter := ListFilter{UserID: input.UserID, Statuses: []string{"resolved", "closed"}, Page: 1, Size: 10}
				for _, item := range []struct {
					filter ListFilter
					count  int
				}{{activeFilter, active}, {settledFilter, settled}} {
					rows, total, err := repo.Page(ctx, item.filter)
					if err != nil || total != item.count || len(rows) != item.count ||
						(item.count == 1 && len(rows) == 1 && rows[0]["id"] != id) {
						t.Errorf("filter %v: total=%d rows=%v error=%v; want %d", item.filter.Statuses, total, rows, err, item.count)
					}
				}
			}

			if scenario == "duplicate while awaiting" {
				ticket, created, err := writer.Create(ctx, input)
				if err != nil || created || ticket["id"] != id {
					t.Fatalf("expected the awaiting ticket %s, got %v created=%t err=%v", id, ticket, created, err)
				}
				return
			}
			if scenario == "filters and statistics" {
				checkClassification(1, 0, 0)
				pending := ListFilter{UserID: input.UserID, ResolutionState: resolutionPending, Page: 1, Size: 10}
				requireResolutionPage(t, repo, pending, 1, id)
				pending.ResolutionState = "reopened"
				requireResolutionPage(t, repo, pending, 0)
			}
			if _, err := writer.RespondResolution(ctx, id, input.UserID, "confirm", "proposal", "confirm", ""); err != nil {
				t.Fatal(err)
			}
			if scenario == "filters and statistics" {
				checkClassification(0, 1, 1)
				requireResolutionPage(t, repo, ListFilter{UserID: input.UserID, ResolutionState: resolutionPending, Page: 1, Size: 10}, 0)
				return
			}
			ticket, created, err := writer.Create(ctx, input)
			if err != nil || !created || ticket["id"] == id {
				t.Fatalf("expected a new ticket after confirmation of %s, got %v created=%t err=%v", id, ticket, created, err)
			}
		})
	}
}
