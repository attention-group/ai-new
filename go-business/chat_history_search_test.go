package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestHistorySearchIsLiteralOwnedAndBounded(t *testing.T) {
	chat, conn := supportChatFixture(t)
	if _, err := conn.Exec(`
		UPDATE messages SET content = '核对配置：' || ? || '错误码为 E201，上传到 100%_备份目录' WHERE id = 'a1';
		UPDATE answer_context SET edition_id = 'pro' WHERE message_id = 'a1';
		UPDATE messages SET content = '100%_备份目录', at = 5 WHERE id = 'q1';
		INSERT INTO messages VALUES ('q2','c2','user','100成备份目录',6);
		INSERT INTO conversations VALUES ('other-chat','u2','客户二',1,8);
		INSERT INTO messages VALUES ('other-answer','other-chat','assistant','100%_备份目录',9);
	`, strings.Repeat("旧排查步骤", 70)); err != nil {
		t.Fatal(err)
	}

	type item struct {
		ConversationID    string `json:"conversation_id"`
		ConversationTitle string `json:"conversation_title"`
		MessageID         string `json:"message_id"`
		Role              string
		Snippet           string
		EditionID         string `json:"edition_id"`
	}
	search := func(body string, status int) []item {
		t.Helper()
		r := supportRequest(chat.handleHistorySearch, http.MethodPost, "/public/api/conversation/search", "legacy", body)
		if r.Code != status || !strings.Contains(r.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("search status, headers, body: %d %v %s", r.Code, r.Header(), r.Body)
		}
		var response struct{ Items []item }
		if status == 200 {
			if err := json.Unmarshal(r.Body.Bytes(), &response); err != nil || response.Items == nil {
				t.Fatalf("unexpected response: %s, %v", r.Body, err)
			}
		}
		return response.Items
	}

	items := search(`{"query":"100%_备份目录"}`, 200)
	if len(items) != 2 || items[0].MessageID != "q1" || items[1].MessageID != "a1" ||
		items[0].EditionID != "pro" || items[1].EditionID != "pro" {
		t.Fatalf("unexpected matching items: %+v", items)
	}

	items = search(`{"query":"  e201  ","role":"assistant"}`, 200)
	if len(items) != 1 || items[0].MessageID != "a1" || items[0].Role != "assistant" || items[0].ConversationID != "c1" ||
		items[0].ConversationTitle != "导出" || !strings.Contains(items[0].Snippet, "E201") ||
		utf8.RuneCountInString(items[0].Snippet) > 202 || !strings.HasPrefix(items[0].Snippet, "…") {
		t.Fatalf("expected a compact snippet centered around E201: %+v", items)
	}

	if hits := search(`{"query":"e201","role":"user"}`, 200); len(hits) != 0 {
		t.Fatalf("expected no user results, got %+v", hits)
	}
	for _, body := range []string{
		`{"query":"  "}`, `{"query":null}`, `{"query":"e201","role":"system"}`,
		`{"query":"e201","cursor":"broken"}`, `{"query":"e201","user_id":"u2"}`,
		fmt.Sprintf(`{"query":%q}`, strings.Repeat("字", 121)),
	} {
		search(body, 422)
	}
	if r := supportRequest(chat.handleHistorySearch, http.MethodPost, "/public/api/conversation/search", "", `{"query":"e201"}`); r.Code != 401 {
		t.Fatalf("anonymous search returned %d: %s", r.Code, r.Body)
	}
}

func TestHistorySearchCursorKeepsEqualTimestampRowsOnOnePageEach(t *testing.T) {
	chat, conn := supportChatFixture(t)
	for i := 0; i < 25; i++ {
		if _, err := conn.Exec("INSERT INTO messages VALUES (?, 'c1', 'user', '导出 E201', ?)", fmt.Sprintf("hit-%02d", i), 10+i/6); err != nil {
			t.Fatal(err)
		}
	}
	var all []string
	cursor := ""
	for page := 1; page <= 2; page++ {
		body, err := json.Marshal(map[string]string{"query": "E201", "role": "all", "cursor": cursor})
		if err != nil {
			t.Fatal(err)
		}
		r := supportRequest(chat.handleHistorySearch, http.MethodPost, "/public/api/conversation/search", "legacy", string(body))
		var response struct {
			Items []struct {
				MessageID string `json:"message_id"`
			}
			Cursor string `json:"next_cursor"`
		}
		if err := json.Unmarshal(r.Body.Bytes(), &response); err != nil || r.Code != 200 {
			t.Fatalf("page %d failed: %d %s (%v)", page, r.Code, r.Body, err)
		}
		if page == 1 && (len(response.Items) != 20 || response.Cursor == "") ||
			page == 2 && (len(response.Items) != 5 || response.Cursor != "") {
			t.Fatalf("unexpected page %d: %d results, cursor %q", page, len(response.Items), response.Cursor)
		}
		cursor = response.Cursor
		for _, item := range response.Items {
			all = append(all, item.MessageID)
		}
	}
	for i, id := range all {
		if id != fmt.Sprintf("hit-%02d", 24-i) {
			t.Fatalf("unexpected result %d: got %q in %v", i, id, all)
		}
	}
}

func TestHistoryContextReturnsBoundedWindowOfOwnedMessages(t *testing.T) {
	chat, conn := supportChatFixture(t)
	if _, err := conn.Exec(`
		INSERT INTO messages VALUES ('q0','c1','user','旧问题',1), ('a0','c1','assistant','旧回答',2),
			('q2','c1','user','怎么刷新',4), ('a2','c1','assistant','新版回答',5), ('q3','c1','user','问题三',6),
			('unrelated','c2','user','其他会话内容',4);
		UPDATE answer_context SET edition_id = 'pro' WHERE message_id = 'a1';
		INSERT INTO answer_ratings VALUES ('a1','helpful','answered','能用了',4,4);
	`); err != nil {
		t.Fatal(err)
	}
	context := func(token, conversation, message string, want int) *http.Response {
		t.Helper()
		params := url.Values{"conversation_id": {conversation}, "message_id": {message}}
		r := supportRequest(chat.handleHistoryContext, http.MethodGet, "/public/api/conversation/context?"+params.Encode(), token, "")
		if r.Code != want || !strings.Contains(r.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("context status, headers, body: %d %v %s", r.Code, r.Header(), r.Body)
		}
		return r.Result()
	}
	result := context("legacy", "c1", "a1", 200)
	defer result.Body.Close()
	var response struct {
		ConversationID    string `json:"conversation_id"`
		ConversationTitle string `json:"conversation_title"`
		MessageID         string `json:"message_id"`
		Messages          []storedMessage
	}
	if err := json.NewDecoder(result.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response.ConversationID != "c1" || response.ConversationTitle != "导出" || response.MessageID != "a1" ||
		len(response.Messages) != 5 {
		t.Fatalf("wrong conversation details: %+v", response)
	}
	for i, id := range []string{"a0", "q1", "a1", "q2", "a2"} {
		if response.Messages[i].ID != id {
			t.Fatalf("messages out of order: %+v", response.Messages)
		}
	}
	if answer := response.Messages[2]; answer.EditionID != "pro" || answer.QuestionMessageID != "q1" ||
		!strings.Contains(string(answer.Sources), "doc-1") || answer.Feedback == nil || answer.Feedback.Action != "helpful" {
		t.Fatalf("expected full scoped answer metadata: %+v", answer)
	}
	if response.Messages[0].QuestionMessageID != "q0" || response.Messages[4].QuestionMessageID != "q2" {
		t.Fatalf("legacy answers did not retain original question: %+v", response.Messages)
	}
	context("legacy", "c2", "a1", 404).Body.Close()
	context("other", "c1", "a1", 404).Body.Close()
	context("legacy", "c1", "absent", 404).Body.Close()
	context("", "c1", "a1", 401).Body.Close()
	context("legacy", "c1", "", 422).Body.Close()
}
