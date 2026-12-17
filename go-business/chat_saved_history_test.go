package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func savedHistoryFixture(t *testing.T) (*sql.DB, http.Handler) {
	t.Helper()
	conn, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(t.TempDir(), "saved.db"))+"?_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	_, err = conn.Exec(answerSupportSchema + `
		CREATE TABLE users (id TEXT, username TEXT, role TEXT, name TEXT);
		CREATE TABLE sessions (token TEXT, user_id TEXT, username TEXT, expires_at REAL);
		CREATE TABLE conversations (id TEXT PRIMARY KEY, user_id TEXT, title TEXT, created_at REAL, updated_at REAL);
		CREATE TABLE messages (id TEXT PRIMARY KEY, conversation_id TEXT, role TEXT, content TEXT, at REAL);
		CREATE TABLE conversation_saved_messages (user_id TEXT, message_id TEXT, note TEXT NOT NULL, saved_at REAL NOT NULL,
			PRIMARY KEY (user_id, message_id), FOREIGN KEY (message_id) REFERENCES messages (id) ON DELETE CASCADE);
		INSERT INTO users VALUES ('owner', 'first', 'customer', '甲'), ('other', 'second', 'customer', '乙');
		INSERT INTO sessions VALUES ('owner-session', 'owner', 'first', unixepoch() + 600),
			('other-session', 'other', 'second', unixepoch() + 600);
		INSERT INTO conversations VALUES ('own-chat', 'owner', '导出排查', 1, 10), ('other-chat', 'other', '重置排查', 1, 11);
		INSERT INTO messages VALUES ('question-1', 'own-chat', 'user', '我的导出报错 E201', 2),
			('answer-1', 'own-chat', 'assistant', '按照操作说明' || char(10) || '清理缓存。', 3),
			('legacy-answer', 'own-chat', 'assistant', '旧版排查步骤。', 4),
			('answer-2', 'other-chat', 'assistant', '其他客户的排查说明', 5);
		INSERT INTO answer_context (message_id, question_message_id, edition_id, sources, tried_step)
		  VALUES ('answer-1', 'question-1', 'demo-pro', '[]', '');
	`)
	if err != nil {
		t.Fatal(err)
	}
	chat := publicChat{store: chatStore{read: conn, write: conn}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /public/api/conversation/saved", chat.handleSavedHistoryCollection)
	for _, method := range []string{"GET", "PUT", "DELETE"} {
		mux.HandleFunc(method+" /public/api/conversation/saved/{message_id}", chat.handleSavedHistoryItem)
	}
	return conn, mux
}

func savedHistoryRequest(t *testing.T, h http.Handler, method, path, token, body string, wantStatus int) []byte {
	t.Helper()
	resp := httptest.NewRecorder()
	req := httptest.NewRequest(method, "/public/api/conversation/saved"+path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	h.ServeHTTP(resp, req)
	if resp.Code != wantStatus || !strings.Contains(resp.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("%s %s: got %d %s, want %d and no-store", method, path, resp.Code, resp.Body, wantStatus)
	}
	return resp.Body.Bytes()
}

func TestSavedHistoryItemOwnershipAndRetries(t *testing.T) {
	conn, handler := savedHistoryFixture(t)
	owned := func(method, path, body string, code int) []byte {
		return savedHistoryRequest(t, handler, method, path, "owner-session", body, code)
	}
	savedHistoryRequest(t, handler, "GET", "", "", "", 401)
	if string(owned("GET", "/answer-1", "", 200)) != "{\"item\":null}\n" {
		t.Fatal("owned unsaved message should have a null item")
	}
	for _, method := range []string{"GET", "HEAD", "PUT", "DELETE"} {
		owned(method, "/answer-2", `{"note":"篡改"}`, 404)
		owned(method, "/missing", `{"note":"篡改"}`, 404)
	}
	for _, body := range []string{`null`, `{"note":null}`, `{"note":1}`, `{"note":"a","user_id":"other"}`, `{}{}`,
		`{"note":"` + strings.Repeat("字", 501) + `"}`} {
		owned("PUT", "/answer-1", body, 422)
	}
	first := owned("PUT", "/answer-1", `{"note":" 合适的做法\n 下次复查 "}`, 200)
	replay := owned("PUT", "/answer-1", `{"note":"合适的做法\n 下次复查"}`, 200)
	if string(first) != string(replay) || string(first) != string(owned("GET", "/answer-1", "", 200)) {
		t.Fatalf("retried save/read should return the first result: %s / %s", first, replay)
	}
	var response struct{ Item savedHistoryItem }
	if err := json.Unmarshal(first, &response); err != nil ||
		response.Item.ConversationID != "own-chat" || response.Item.ConversationTitle != "导出排查" ||
		response.Item.MessageID != "answer-1" || response.Item.Role != "assistant" ||
		response.Item.EditionID != "demo-pro" || response.Item.Snippet != "按照操作说明 清理缓存。" ||
		response.Item.Note != "合适的做法\n 下次复查" || response.Item.At != 3 || response.Item.SavedAt <= 0 {
		t.Fatalf("unexpected item: %+v, %v", response.Item, err)
	}
	firstAt := response.Item.SavedAt
	updated := owned("PUT", "/answer-1", `{"note":"修改备注"}`, 200)
	if err := json.Unmarshal(updated, &response); err != nil ||
		response.Item.SavedAt != firstAt || response.Item.Note != "修改备注" {
		t.Fatalf("a note change should not reorder the bookmark: %+v, %v", response.Item, err)
	}
	var count int
	if err := conn.QueryRow("SELECT COUNT(*) FROM conversation_saved_messages").Scan(&count); err != nil || count != 1 {
		t.Fatalf("save retry should leave exactly one row, got %d: %v", count, err)
	}
	question := owned("PUT", "/question-1", "{}", 200)
	if !strings.Contains(string(question), `"edition_id":"demo-pro"`) {
		t.Fatalf("saved question should carry its corresponding answer edition: %s", question)
	}
	legacy := owned("PUT", "/legacy-answer", "{}", 200)
	if !strings.Contains(string(legacy), `"edition_id":""`) {
		t.Fatalf("legacy message should remain unattributed: %s", legacy)
	}
	savedHistoryRequest(t, handler, "GET", "/answer-1", "other-session", "", 404)
	for i := 0; i < 2; i++ {
		if body := owned("DELETE", "/answer-1", "", 204); len(body) != 0 {
			t.Fatalf("DELETE response has a body: %s", body)
		}
	}
	if body := owned("GET", "/answer-1", "", 200); !strings.Contains(string(body), `"item":null`) {
		t.Fatalf("expected no saved item after removal: %s", body)
	}
}

func TestSavedHistoryCollectionKeysetPagingAndIsolation(t *testing.T) {
	conn, handler := savedHistoryFixture(t)
	if _, err := conn.Exec("INSERT INTO conversation_saved_messages VALUES ('other', 'answer-2', '他人备注', 100)"); err != nil {
		t.Fatal(err)
	}
	// Equal timestamps on the page boundary should still produce a stable, gap-free traversal.
	for i := 0; i < 23; i++ {
		id := fmt.Sprintf("owned-%02d", i)
		if _, err := conn.Exec("INSERT INTO messages VALUES (?, 'own-chat', 'assistant', ?, 1)", id, strings.Repeat("字", 220)); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec("INSERT INTO conversation_saved_messages VALUES ('owner', ?, '诊断笔记', 10)", id); err != nil {
			t.Fatal(err)
		}
	}
	read := func(cursor string) savedHistoryPage {
		t.Helper()
		raw := savedHistoryRequest(t, handler, "GET", "?cursor="+url.QueryEscape(cursor), "owner-session", "", 200)
		var result savedHistoryPage
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := read("")
	if len(first.Items) != 20 || first.Items[0].MessageID != "owned-22" ||
		first.Items[19].MessageID != "owned-03" || first.NextCursor == "" {
		t.Fatalf("unexpected first page (count %d, cursor %q)", len(first.Items), first.NextCursor)
	}
	second := read(first.NextCursor)
	if len(second.Items) != 3 || second.Items[0].MessageID != "owned-02" ||
		second.Items[2].MessageID != "owned-00" || second.NextCursor != "" {
		t.Fatalf("unexpected final page (count %d, cursor %q)", len(second.Items), second.NextCursor)
	}
	for _, item := range first.Items {
		if !strings.HasSuffix(item.Snippet, "…") || strings.Contains(item.Note, "他人") {
			t.Fatalf("unexpected preview: %+v", item)
		}
	}
	savedHistoryRequest(t, handler, "GET", "?cursor=invalid", "owner-session", "", 422)
	raw := savedHistoryRequest(t, handler, "GET", "?cursor="+url.QueryEscape(first.NextCursor), "other-session", "", 200)
	if !strings.Contains(string(raw), `"items":[]`) || strings.Contains(string(raw), "owned-") {
		t.Fatalf("foreign cursor must not expose the owner's list: %s", raw)
	}
}

func TestSavedHistoryConcurrentRetryKeepsOneBookmark(t *testing.T) {
	conn, handler := savedHistoryFixture(t)
	replies := make([]savedHistoryItemResponse, 8)
	t.Run("requests", func(t *testing.T) {
		for i := range replies {
			t.Run(fmt.Sprint(i), func(t *testing.T) {
				t.Parallel()
				raw := savedHistoryRequest(t, handler, "PUT", "/answer-1", "owner-session", `{"note":"复查步骤"}`, 200)
				if err := json.Unmarshal(raw, &replies[i]); err != nil || replies[i].Item == nil {
					t.Fatalf("save did not return the bookmark: %s, %v", raw, err)
				}
			})
		}
	})
	if t.Failed() {
		return
	}
	first := *replies[0].Item
	for _, response := range replies[1:] {
		if *response.Item != first {
			t.Fatalf("concurrent retries changed the bookmark: %+v / %+v", first, *response.Item)
		}
	}
	var count int
	if err := conn.QueryRow("SELECT count(*) FROM conversation_saved_messages").Scan(&count); err != nil || count != 1 {
		t.Fatalf("concurrent retries should leave one bookmark, got %d: %v", count, err)
	}
}
