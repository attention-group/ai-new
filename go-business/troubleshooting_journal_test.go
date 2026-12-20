package main

import (
	"aibusiness/internal/attempts"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

const journalPath = "/api/conversation/c1/answers/a1/attempts"

func journalFixture(t *testing.T) (*sql.DB, http.HandlerFunc) {
	t.Helper()
	chat, conn := supportChatFixture(t)
	_, err := conn.Exec(`
		CREATE TABLE troubleshooting_journals (
			message_id TEXT PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
			revision INTEGER NOT NULL, entries TEXT NOT NULL, entry_count INTEGER NOT NULL, updated_at REAL NOT NULL
		);
		UPDATE answer_context SET edition_id = 'demo-pro' WHERE message_id = 'a1';
		INSERT INTO conversations VALUES ('other-chat', 'u2', 'Other', 1, 9);
		INSERT INTO messages VALUES ('other-answer', 'other-chat', 'assistant', 'Other answer', 9);
	`)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/conversation/attempts", chat.handleTroubleshootingList)
	mux.HandleFunc("GET /api/conversation/{conversation_id}/answers/{message_id}/attempts", chat.handleTroubleshootingJournal)
	mux.HandleFunc("PUT /api/conversation/{conversation_id}/answers/{message_id}/attempts", chat.handleTroubleshootingJournal)
	mux.HandleFunc("POST /api/chat/handoff", chat.handleHandoff)
	return conn, mux.ServeHTTP
}

func journalJSON(t *testing.T, input any) string {
	t.Helper()
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func requireJournalResponse[T any](t *testing.T, w *httptest.ResponseRecorder, code int) T {
	t.Helper()
	var result T
	if w.Code != code || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatalf("status %d, want %d: %s", w.Code, code, w.Body)
	}
	return result
}

func TestTroubleshootingJournalOwnershipAndRecovery(t *testing.T) {
	_, handle := journalFixture(t)
	first := attempts.Attempt{ID: fmt.Sprintf("%032x", 1), Action: " 清理导出缓存 ", Outcome: "failed", Note: " E201 "}
	input := attempts.Journal{Entries: []attempts.Attempt{first}}
	body := journalJSON(t, input)
	for _, request := range []struct {
		method, path, token, body string
		status                    int
	}{
		{"GET", journalPath, "", "", 401},
		{"GET", journalPath, "other", "", 404},
		{"PUT", journalPath, "other", body, 404},
		{"PUT", "/api/conversation/c2/answers/a1/attempts", "legacy", body, 404},
		{"PUT", "/api/conversation/c1/answers/q1/attempts", "legacy", body, 404},
		{"PUT", journalPath, "legacy", `{"revision":0,"entries":[]}{} `, 422},
		{"PUT", journalPath, "legacy", `{"revision":0,"entries":null}`, 422},
		{"PUT", journalPath, "legacy", `{"revision":0,"entries":[],"owner":"u2"}`, 422},
	} {
		w := supportRequest(handle, request.method, request.path, request.token, request.body)
		if w.Code != request.status || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("%s %s: %d %s, want %d and no-store", request.method, request.path, w.Code, w.Body, request.status)
		}
	}
	empty := requireJournalResponse[attempts.Journal](t, supportRequest(handle, "GET", journalPath, "legacy", ""), 200)
	if empty.Revision != 0 || empty.Entries == nil || len(empty.Entries) != 0 {
		t.Fatalf("unexpected empty journal: %+v", empty)
	}
	for _, entries := range [][]attempts.Attempt{
		{first, first},
		{{ID: first.ID, Action: strings.Repeat("导", 141), Outcome: "failed"}},
		{{ID: first.ID, Action: "重试", Outcome: "invalid"}},
	} {
		w := supportRequest(handle, "PUT", journalPath, "legacy", journalJSON(t, attempts.Journal{Entries: entries}))
		if w.Code != 422 {
			t.Fatalf("invalid entry: %d %s", w.Code, w.Body)
		}
	}
	saved := requireJournalResponse[attempts.Journal](t, supportRequest(handle, "PUT", journalPath, "legacy", body), 200)
	if saved.Revision != 1 || len(saved.Entries) != 1 || saved.Entries[0].Action != "清理导出缓存" || saved.Entries[0].Note != "E201" {
		t.Fatalf("unexpected saved entry: %+v", saved)
	}
	replayed := requireJournalResponse[attempts.Journal](t, supportRequest(handle, "PUT", journalPath, "legacy", body), 200)
	if replayed.Revision != saved.Revision || !slices.Equal(saved.Entries, replayed.Entries) {
		t.Fatalf("save retry changed revision or entries: %+v", replayed)
	}
	first.Note = "仍失败，更换其他目录后复现"
	stale := requireJournalResponse[map[string]string](t, supportRequest(handle, "PUT", journalPath, "legacy",
		journalJSON(t, attempts.Journal{Entries: []attempts.Attempt{first}})), 409)
	if stale["error_code"] != "troubleshooting_changed" {
		t.Fatalf("unexpected retry conflict: %+v", stale)
	}
	body = journalJSON(t, attempts.Journal{Revision: 1, Entries: []attempts.Attempt{first}})
	results := make(chan int, 2)
	go func() { results <- supportRequest(handle, "PUT", journalPath, "legacy", body).Code }()
	go func() {
		results <- supportRequest(handle, "PUT", journalPath, "legacy", `{"revision":1,"entries":[]}`).Code
	}()
	statuses := []int{<-results, <-results}
	slices.Sort(statuses)
	if !slices.Equal(statuses, []int{200, 409}) {
		t.Fatalf("two editors did not yield one successful write and one conflict: %v", statuses)
	}
}

func TestTroubleshootingJournalPageKeepsOwnershipAndStableTies(t *testing.T) {
	conn, handle := journalFixture(t)
	entry := attempts.Attempt{ID: fmt.Sprintf("%032x", 7), Action: "重试导出", Outcome: "blocked", Note: "私有备注"}
	payload := journalJSON(t, []attempts.Attempt{entry})
	for i := 0; i < 16; i++ {
		id := fmt.Sprintf("a-%02d", i)
		_, err := conn.Exec(`INSERT INTO messages VALUES (?, 'c1', 'assistant', '权限检查', 4)`, id)
		if err == nil {
			_, err = conn.Exec("INSERT INTO troubleshooting_journals VALUES (?, 1, ?, 1, 12345)", id, payload)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.Exec("INSERT INTO troubleshooting_journals VALUES ('other-answer', 1, ?, 1, 20000), ('a1', 2, '[]', 0, 20001)", payload); err != nil {
		t.Fatal(err)
	}
	path := "/api/conversation/attempts"
	page := requireJournalResponse[attempts.Page](t, supportRequest(handle, "GET", path, "legacy", ""), 200)
	if len(page.Items) != 15 || page.Items[0].MessageID != "a-15" || page.Items[14].MessageID != "a-01" || page.NextCursor == "" {
		t.Fatalf("bad first page: %+v", page)
	}
	if first := page.Items[0]; first.Total != 1 || first.Blocked != 1 || first.LastAction != entry.Action || first.Snippet != "权限检查" {
		t.Fatalf("bad summary: %+v", first)
	}
	page = requireJournalResponse[attempts.Page](t, supportRequest(handle, "GET", path+"?cursor="+url.QueryEscape(page.NextCursor), "legacy", ""), 200)
	if len(page.Items) != 1 || page.Items[0].MessageID != "a-00" || page.NextCursor != "" {
		t.Fatalf("bad second page: %+v", page)
	}
	other := supportRequest(handle, "GET", path, "other", "")
	page = requireJournalResponse[attempts.Page](t, other, 200)
	if len(page.Items) != 1 || page.Items[0].MessageID != "other-answer" || strings.Contains(other.Body.String(), entry.Note) {
		t.Fatalf("list leaked another answer or private note: %s", other.Body)
	}
	if w := supportRequest(handle, "GET", path+"?cursor=broken", "legacy", ""); w.Code != 422 {
		t.Fatalf("bad cursor not rejected: %d %s", w.Code, w.Body)
	}
}

func TestHandoffCopiesOnlyReviewedTroubleshootingEntries(t *testing.T) {
	conn, handle := journalFixture(t)
	share := attempts.Attempt{ID: fmt.Sprintf("%032x", 1), Action: "检查目录权限", Outcome: "failed", Note: "E201"}
	private := attempts.Attempt{ID: fmt.Sprintf("%032x", 2), Action: "私人步骤", Outcome: "worked", Note: "仅供自己查看"}
	journal := attempts.Journal{Entries: []attempts.Attempt{share, private}}
	requireJournalResponse[attempts.Journal](t, supportRequest(handle, "PUT", journalPath, "legacy", journalJSON(t, journal)), 200)
	makeHandoff := func(revision int, ids ...string) *httptest.ResponseRecorder {
		payload := map[string]any{
			"conversation_id": "c1", "message_id": "a1", "description": "导出权限未解决",
			"troubleshooting": attempts.Share{Revision: revision, EntryIDs: ids},
		}
		return supportRequest(handle, "POST", "/api/chat/handoff", "legacy", journalJSON(t, payload))
	}
	requireJournalResponse[map[string]string](t, makeHandoff(2, share.ID), 409)
	requireJournalResponse[map[string]string](t, makeHandoff(1, fmt.Sprintf("%032x", 4)), 422)
	var count int
	if err := conn.QueryRow("SELECT COUNT(*) FROM tickets").Scan(&count); err != nil || count != 0 {
		t.Fatalf("stale/invalid handoff created a ticket: count=%d err=%v", count, err)
	}
	type handoffResult struct {
		Created bool
		Ticket  struct{ ID, Evidence string }
	}
	first := requireJournalResponse[handoffResult](t, makeHandoff(1, share.ID), 200)
	if !first.Created || !strings.Contains(first.Ticket.Evidence, "操作：检查目录权限\n结果：问题仍在\n备注：E201") ||
		strings.Contains(first.Ticket.Evidence, private.Note) || strings.Contains(first.Ticket.Evidence, private.Action) {
		t.Fatalf("incorrect ticket snapshot: %+v", first)
	}
	journal.Revision = 1
	journal.Entries[0].Note = "已修改的备注"
	requireJournalResponse[attempts.Journal](t, supportRequest(handle, "PUT", journalPath, "legacy", journalJSON(t, journal)), 200)
	retry := requireJournalResponse[handoffResult](t, makeHandoff(1, share.ID), 200)
	if retry.Created || retry.Ticket != first.Ticket {
		t.Fatalf("handoff retry did not return the original snapshot: %+v", retry)
	}
}
