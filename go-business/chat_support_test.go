package main

import (
	"aibusiness/internal/tickets"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const answerSupportSchema = `
	CREATE TABLE answer_context (message_id TEXT PRIMARY KEY, question_message_id TEXT UNIQUE, sources TEXT, tried_step TEXT, edition_id TEXT);
	CREATE TABLE answer_ratings (message_id TEXT PRIMARY KEY, action TEXT, reason TEXT, comment TEXT, created_at REAL, updated_at REAL);
`

func TestAnswerRatingCanBeUpdatedAndRecovered(t *testing.T) {
	chat, conn := supportChatFixture(t)
	handler := chat.handleFeedback
	request := func(token, body string) *httptest.ResponseRecorder {
		return supportRequest(handler, "POST", "/api/chat/feedback", token, body)
	}
	for _, item := range []struct {
		token, body string
		want        int
	}{
		{"", `{"message_id":"a1","action":"helpful"}`, 401},
		{"other", `{"message_id":"a1","action":"helpful"}`, 404},
		{"legacy", `{"message_id":"q1","action":"helpful"}`, 404},
		{"legacy", `{"message_id":"a1","action":"human"}`, 422},
		{"legacy", `{"message_id":"a1","action":"unhelpful","reason":"not_supported"}`, 422},
		{"legacy", `{"message_id":"a1","action":"helpful"}`, 200},
		{"legacy", `{"message_id":"a1","action":"unhelpful","reason":"steps_did_not_work","comment":"没有导出权限"}`, 200},
		{"legacy", `{"message_id":"a1","action":"unhelpful","reason":"steps_did_not_work","comment":"没有导出权限"}`, 200},
	} {
		if w := request(item.token, item.body); w.Code != item.want {
			t.Fatalf("rating %s: %d %s, want %d", item.body, w.Code, w.Body, item.want)
		}
	}
	var count int
	if err := conn.QueryRow("SELECT COUNT(*) FROM answer_ratings").Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected one rating, got %d, %v", count, err)
	}
	w := supportRequest(chat.handleConversation, "GET", "/api/conversation?conversation_id=c1&offset=1&limit=1", "legacy", "")
	var page struct {
		Messages []struct {
			ID         string `json:"id"`
			QuestionID string `json:"question_message_id"`
			Feedback   struct {
				Action, Reason, Comment string
			}
			Sources []map[string]string
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); w.Code != 200 || err != nil || len(page.Messages) != 1 {
		t.Fatalf("invalid history: %d %s, %v", w.Code, w.Body, err)
	}
	m := page.Messages[0]
	if m.ID != "a1" || m.QuestionID != "q1" || m.Feedback.Action != "unhelpful" ||
		m.Feedback.Reason != "steps_did_not_work" || m.Feedback.Comment != "没有导出权限" || len(m.Sources) != 1 ||
		m.Sources[0]["title"] != "导出手册" {
		t.Fatalf("unexpected hydrated message: %+v", m)
	}
	if w := request("legacy", `{"message_id":"a1","action":"helpful"}`); w.Code != 200 ||
		strings.Contains(w.Body.String(), "没有导出权限") {
		t.Fatalf("changing to positive should clear old reason and comment: %d %s", w.Code, w.Body)
	}
}

func TestHumanHandoffCreatesOneOpenContextualTicketOnConcurrentRetries(t *testing.T) {
	chat, conn := supportChatFixture(t)
	handler := chat.handleHandoff
	request := func(token, body string) *httptest.ResponseRecorder {
		return supportRequest(handler, "POST", "/api/chat/handoff", token, body)
	}
	body := `{"conversation_id":"c1","message_id":"a1","description":"仍然无法导出"}`
	for _, denied := range []struct {
		token, body string
		code        int
	}{
		{"", body, 401},
		{"other", body, 404},
		{"legacy", `{"conversation_id":"c2","message_id":"a1"}`, 404},
		{"legacy", `{"conversation_id":"c1","message_id":"q1"}`, 404},
		{"legacy", `{"conversation_id":"c2"}`, 422},
	} {
		if w := request(denied.token, denied.body); w.Code != denied.code {
			t.Fatalf("invalid request permitted: %d (%s), want %d", w.Code, w.Body, denied.code)
		}
	}
	var wg sync.WaitGroup
	results := make(chan *httptest.ResponseRecorder, 4)
	for range cap(results) {
		wg.Go(func() { results <- request("legacy", body) })
	}
	wg.Wait()
	close(results)
	var ticketID string
	created := 0
	for w := range results {
		var response struct {
			Created bool
			Ticket  map[string]any
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); w.Code != 200 || err != nil {
			t.Fatalf("handoff failed: %d %s, %v", w.Code, w.Body, err)
		}
		ticket := response.Ticket
		id, _ := ticket["id"].(string)
		if id == "" || (ticketID != "" && id != ticketID) || ticket["status"] != "open" ||
			ticket["description"] != "仍然无法导出" || ticket["tried_steps"] != "" {
			t.Fatalf("invalid ticket: %+v", ticket)
		}
		ticketID = id
		evidence, _ := ticket["evidence"].(string)
		for _, want := range []string{"怎么导出", "请检查导出权限", "导出手册", "AI"} {
			if !strings.Contains(evidence, want) {
				t.Fatalf("missing %q from handoff evidence: %q", want, evidence)
			}
		}
		if response.Created {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("expected one created ticket, got %d", created)
	}
	var ticketCount, linkedCount, ratings int
	for query, count := range map[string]*int{
		"SELECT COUNT(*) FROM tickets":              &ticketCount,
		"SELECT COUNT(*) FROM conversation_tickets": &linkedCount,
		"SELECT COUNT(*) FROM answer_ratings":       &ratings,
	} {
		if err := conn.QueryRow(query).Scan(count); err != nil {
			t.Fatal(err)
		}
	}
	if ticketCount != 1 || linkedCount != 1 || ratings != 0 {
		t.Fatalf("tickets=%d links=%d ratings=%d", ticketCount, linkedCount, ratings)
	}
	manual := `{"conversation_id":"c2","description":"需要人工帮忙"}`
	if w := request("legacy", manual); w.Code != 200 || !strings.Contains(w.Body.String(), `"created":true`) {
		t.Fatalf("standalone request failed: %d %s", w.Code, w.Body)
	}
	if w := request("legacy", manual); w.Code != 200 || !strings.Contains(w.Body.String(), `"created":false`) {
		t.Fatalf("standalone retry not deduplicated: %d %s", w.Code, w.Body)
	}
}

func supportChatFixture(t *testing.T) (publicChat, *sql.DB) {
	t.Helper()
	conn, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "support.db")+"?_txlock=immediate&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	_, err = conn.Exec(answerSupportSchema + `
		CREATE TABLE users (id TEXT, username TEXT, role TEXT, name TEXT);
		CREATE TABLE sessions (token TEXT, user_id TEXT, username TEXT, expires_at REAL);
		CREATE TABLE conversations (id TEXT PRIMARY KEY, user_id TEXT, title TEXT, created_at REAL, updated_at REAL);
		CREATE TABLE conversation_forks (conversation_id TEXT PRIMARY KEY, user_id TEXT, edition_id TEXT);
		CREATE TABLE messages (id TEXT PRIMARY KEY, conversation_id TEXT, role TEXT, content TEXT, at REAL);
		CREATE TABLE tried_steps (id TEXT PRIMARY KEY, user_id TEXT, step TEXT, at REAL);
		CREATE TABLE tickets (id TEXT PRIMARY KEY, dedup_key TEXT UNIQUE, user_id TEXT, user_name TEXT,
			description TEXT, tried_steps TEXT, evidence TEXT, status TEXT, created_at REAL, replies TEXT);
		CREATE TABLE ticket_number_counter (id INTEGER PRIMARY KEY, last_number INTEGER);
		CREATE TABLE ticket_status_logs (id INTEGER PRIMARY KEY, ticket_id TEXT, from_status TEXT, to_status TEXT, operator TEXT, changed_at REAL);
		CREATE TABLE conversation_tickets (conversation_id TEXT, ticket_id TEXT, PRIMARY KEY(conversation_id, ticket_id));
		CREATE TABLE chat_handoffs (conversation_id TEXT, request_key TEXT, message_id TEXT, ticket_id TEXT, created_at REAL,
			PRIMARY KEY(conversation_id, request_key));
		INSERT INTO users VALUES ('u1','one','customer','客户一'), ('u2','two','customer','客户二');
		INSERT INTO sessions VALUES ('legacy','u1','one',unixepoch()+60), ('other','u2','two',unixepoch()+60);
		INSERT INTO conversations VALUES ('c1','u1','导出',1,4), ('c2','u1','',2,2);
		INSERT INTO messages VALUES ('q1','c1','user','怎么导出',3), ('a1','c1','assistant','请检查导出权限',4);
		INSERT INTO answer_context (message_id, question_message_id, sources, tried_step) VALUES ('a1','q1','[{"id":"doc-1","title":"导出手册"}]','按《导出手册》排查');
		INSERT INTO tried_steps VALUES ('other_step','u1','其他会话里的无关步骤',5);
	`)
	if err != nil {
		t.Fatal(err)
	}
	return publicChat{store: chatStore{read: conn, write: conn}}, conn
}

func supportRequest(handler http.HandlerFunc, method, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	handler(w, r)
	return w
}
func TestHumanHandoffReusesAnExistingTicketForTheSameQuestion(t *testing.T) {
	chat, conn := supportChatFixture(t)
	for _, status := range []string{"pending_confirm", "open"} {
		t.Run(status, func(t *testing.T) {
			conversationID := "legacy-" + status
			questionID, messageID := "q-"+status, "a-"+status
			question := "怎么处理 " + status
			if _, err := conn.Exec("INSERT INTO conversations VALUES (?, 'u1','',1,4)", conversationID); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Exec("INSERT INTO messages VALUES (?,?,'user',?,3), (?,?,'assistant','检查日志',4)",
				questionID, conversationID, question, messageID, conversationID); err != nil {
				t.Fatal(err)
			}
			writer := tickets.NewWriter(conn)
			existing, created, err := writer.Create(t.Context(), tickets.CreateInput{
				ConversationID: conversationID, UserID: "u1", UserName: "客户一",
				Description: question, Evidence: "保留原依据",
			})
			if err != nil || !created {
				t.Fatalf("create existing ticket: %v %v", existing, err)
			}
			ticketID := existing["id"].(string)
			if status == "open" {
				if _, err := writer.ConfirmForOwner(t.Context(), ticketID, "客户一", "u1"); err != nil {
					t.Fatal(err)
				}
			}
			var response struct {
				Created bool
				Ticket  map[string]any
			}
			body := `{"conversation_id":"` + conversationID + `","message_id":"` + messageID + `","description":"补充详情"}`
			w := supportRequest(chat.handleHandoff, "POST", "/api/chat/handoff", "legacy", body)
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != 200 || response.Created ||
				response.Ticket["id"] != ticketID || response.Ticket["status"] != "open" {
				t.Fatalf("expected reuse of %s: %d %s, %v", ticketID, w.Code, w.Body, err)
			}
			evidence := response.Ticket["evidence"].(string)
			for _, want := range []string{"保留原依据", "检查日志", "补充详情"} {
				if !strings.Contains(evidence, want) {
					t.Fatalf("missing %q in %q", want, evidence)
				}
			}
		})
	}
}
func TestHandoffSharesOnlySelectedEarlierCustomerContext(t *testing.T) {
	for _, tc := range []struct {
		name, selection string
		wantContext     bool
	}{
		{"confirmed", `,"message_id":"a1","include_recent_context":true`, true},
		{"opted out", `,"message_id":"a1","include_recent_context":false`, false},
		{"standalone", `,"include_recent_context":true`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chat, conn := supportChatFixture(t)
			if _, err := conn.Exec(`
			INSERT INTO messages VALUES
				('oldest','c1','user','过早的资料',-1),
				('first-report','c1','user','导出 CSV 失败',0),
				('first-advice','c1','assistant','建议检查目录权限',0.5),
				('second-report','c1','user','已经改过导出目录',1),
				('third-report','c1','user','仍然看到 E201',2),
				('later','c1','user','转人工之后的消息',5),
				('elsewhere','c2','user','其他会话的消息',2);
			UPDATE messages SET content = '还是不行' WHERE id = 'q1';
			`); err != nil {
				t.Fatal(err)
			}
			body := `{"conversation_id":"c1","description":"还是不行"` + tc.selection + `}`
			w := supportRequest(chat.handleHandoff, "POST", "/api/chat/handoff", "legacy", body)
			var result struct {
				Ticket  struct{ ID string }
				Created bool
			}
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 || result.Ticket.ID == "" || !result.Created {
				t.Fatalf("create handoff: %d %s, %v", w.Code, w.Body, err)
			}
			var evidence, tried string
			if err := conn.QueryRow("SELECT evidence,tried_steps FROM tickets WHERE id=?", result.Ticket.ID).Scan(&evidence, &tried); err != nil {
				t.Fatal(err)
			}
			last := -1
			for _, report := range []string{"导出 CSV 失败", "已经改过导出目录", "仍然看到 E201"} {
				position := strings.Index(evidence, report)
				if (position >= 0) != tc.wantContext || (tc.wantContext && position <= last) {
					t.Fatalf("unexpected customer context order: %q", evidence)
				}
				last = position
			}
			for _, excluded := range []string{"过早的资料", "建议检查目录权限", "转人工之后的消息", "其他会话的消息"} {
				if strings.Contains(evidence, excluded) {
					t.Fatalf("included %q: %q", excluded, evidence)
				}
			}
			if tried != "" || strings.Contains(evidence, "客户此前陈述") != tc.wantContext {
				t.Fatalf("customer reports must be labeled separately from confirmed attempts: %q %q", evidence, tried)
			}
		})
	}
}
