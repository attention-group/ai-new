package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestComparisonIsolatesEditionsAndResumesOnlyMissingSide(t *testing.T) {
	chat, conn := supportChatFixture(t)
	_, err := conn.Exec(`
 CREATE TABLE catalog_products(id TEXT PRIMARY KEY, name TEXT);
 CREATE TABLE catalog_editions(id TEXT PRIMARY KEY, product_id TEXT, name TEXT);
 CREATE TABLE orders(id TEXT PRIMARY KEY,user_id TEXT,status TEXT,started_at REAL,expires_at REAL);
 CREATE TABLE order_editions(order_id TEXT,edition_id TEXT);
 CREATE TABLE agent_executions (id TEXT PRIMARY KEY, message_id TEXT, status TEXT, error_code TEXT, conversation_id TEXT, user_id TEXT, mode TEXT, model TEXT, retrieval_mode TEXT, duration_ms REAL, suggest_ticket BOOLEAN, sources TEXT, events TEXT, created_at REAL);
 CREATE TABLE chat_edition_comparisons(user_id TEXT,id TEXT,question TEXT,product TEXT,left_edition TEXT,right_edition TEXT,
  left_label TEXT,right_label TEXT,left_request TEXT,right_request TEXT,left_conversation TEXT,right_conversation TEXT,created_at REAL,
  PRIMARY KEY(user_id,id));
 CREATE TABLE chat_turn_requests (user_id TEXT, request_id TEXT, conversation_id TEXT, fingerprint TEXT, owner TEXT,
  lease_until REAL, response TEXT, PRIMARY KEY (user_id, request_id));
 INSERT INTO catalog_products VALUES ('demo','演示软件'), ('other','其他软件');
 INSERT INTO catalog_editions VALUES ('pro','demo','专业版'),('basic','demo','基础版'),('another','other','专业版'),('inactive','demo','旧版');
 INSERT INTO orders VALUES ('o1','u1','active',1,unixepoch()+600),('o2','u1','active',1,unixepoch()+600),
  ('o3','u1','active',1,unixepoch()+600),('o4','u1','active',0,1);
 INSERT INTO order_editions VALUES ('o1','pro'),('o2','basic'),('o3','another'),('o4','inactive');
 `)
	if err != nil {
		t.Fatal(err)
	}
	chat.agentURL = &url.URL{Scheme: "http", Host: "agent"}
	chat.token = "fixture"
	calls := map[string]int{}
	chat.client = &http.Client{Transport: agentTransport(func(r *http.Request) (*http.Response, error) {
		var input map[string]string
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			return nil, err
		}
		if input["message"] != "导出失败" || input["conversation_id"] != "" || input["user_id"] != "u1" {
			t.Fatalf("comparison context: %+v", input)
		}
		id := input["edition_id"]
		calls[id]++
		if id == "basic" && calls[id] == 1 {
			return nil, fmt.Errorf("interrupted generation")
		}
		body := fmt.Sprintf(`{"reply":"回答 %s","edition_id":"%s","sources":[{"id":"guide-%s"}]}`, id, id, id)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/chat/comparisons", chat.handleComparisonList)
	mux.HandleFunc("POST /api/chat/comparisons", chat.handleComparisonCreate)
	mux.HandleFunc("GET /api/chat/comparisons/{comparison_id}", chat.handleComparisonRead)
	mux.HandleFunc("POST /api/chat/comparisons/{comparison_id}/{side}", chat.handleComparisonAsk)
	const path = "/api/chat/comparisons"
	id := strings.Repeat("1", 32)
	detail := path + "/" + id
	send := func(method, target, session, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := supportRequest(mux.ServeHTTP, method, target, session, body)
		if w.Code != status || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("%s %s: got %d, want %d, %s", method, target, w.Code, status, w.Body)
		}
		return w
	}
	input := comparisonInput{ID: id, Question: "导出失败", Left: "pro", Right: "basic"}
	create := func(body comparisonInput, status int) *httptest.ResponseRecorder {
		t.Helper()
		data, _ := json.Marshal(body)
		return send("POST", path, "legacy", string(data), status)
	}
	for _, version := range []string{"pro", "another", "inactive", "missing"} {
		invalid := input
		invalid.Right = version
		create(invalid, 422)
	}
	create(input, 200)
	create(input, 200)
	altered := input
	altered.Question = "更换问题"
	create(altered, 409)
	send("GET", detail, "other", "", 404)
	send("POST", detail+"/left", "other", "{}", 404)
	read := func() comparisonPair {
		t.Helper()
		var pair comparisonPair
		result := send("GET", detail, "legacy", "", 200)
		if err := json.Unmarshal(result.Body.Bytes(), &pair); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(result.Body.String(), "left_request") || strings.Contains(result.Body.String(), "right_request") {
			t.Fatalf("internal request identifiers exposed: %s", result.Body)
		}
		return pair
	}
	initial := read()
	if initial.Left.Conversation != "" || initial.Right.Conversation != "" {
		t.Fatal("creation unexpectedly provisioned conversations")
	}
	first := send("POST", detail+"/left", "legacy", "{}", 200)
	send("POST", detail+"/right", "legacy", "{}", 502)
	partial := read()
	if partial.Left.State != "saved" || partial.Right.State != "ready" || partial.Left.Answer.Reply != "回答 pro" {
		t.Fatalf("partial: %+v", partial)
	}
	send("POST", detail+"/right", "legacy", "{}", 200)
	replay := send("POST", detail+"/left", "legacy", "{}", 200)
	if first.Body.String() != replay.Body.String() || calls["pro"] != 1 || calls["basic"] != 2 {
		t.Fatalf("unexpected replay: %s / %s, %+v", first.Body, replay.Body, calls)
	}
	completed := read()
	if completed.Right.State != "saved" || completed.Left.Conversation == completed.Right.Conversation ||
		completed.Right.Conversation != partial.Right.Conversation || completed.Left.Answer.MessageID != partial.Left.Answer.MessageID {
		t.Fatalf("wrong saved pair: %+v", completed)
	}
	for _, lane := range []comparisonLane{completed.Left, completed.Right} {
		var total int
		if err := conn.QueryRow("SELECT COUNT(*) FROM messages WHERE conversation_id=?", lane.Conversation).Scan(&total); err != nil || total != 2 {
			t.Fatalf("normal history has %d messages: %v", total, err)
		}
	}
	var history comparisonIndex
	if err := json.Unmarshal(send("GET", path, "legacy", "", 200).Body.Bytes(), &history); err != nil ||
		len(history.Items) != 1 || history.Items[0].Saved != 2 {
		t.Fatalf("unexpected history: %+v, %v", history, err)
	}
	if _, err := conn.Exec("UPDATE orders SET expires_at=1 WHERE id='o2'"); err != nil {
		t.Fatal(err)
	}
	send("POST", detail+"/right", "legacy", "{}", 422)
	if pair := read(); pair.Right.Answer == nil || pair.Right.Answer.MessageID != completed.Right.Answer.MessageID {
		t.Fatalf("lost historical answer: %+v", pair)
	}
}
