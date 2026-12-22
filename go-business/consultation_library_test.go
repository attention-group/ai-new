package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestConsultationLibraryScopesSearchAndPreview(t *testing.T) {
	conn, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, err = conn.Exec(`
		CREATE TABLE users (id TEXT, username TEXT, role TEXT, name TEXT);
		CREATE TABLE sessions (token TEXT, user_id TEXT, username TEXT, expires_at REAL);
		INSERT INTO users VALUES ('customer','customer','customer','Customer');
		INSERT INTO sessions VALUES ('legacy','customer','customer',unixepoch()+600);
		CREATE TABLE knowledge_editions (knowledge_id TEXT, edition_id TEXT);
		CREATE TABLE order_editions (order_id TEXT, edition_id TEXT);
		CREATE TABLE orders (id TEXT, user_id TEXT, status TEXT, started_at REAL, expires_at REAL);
		INSERT INTO orders VALUES ('one','customer','active',0,unixepoch()+600),
		  ('second','customer','active',0,unixepoch()+600), ('expired','customer','active',0,1);
		INSERT INTO order_editions VALUES ('one','pro'), ('second','pro'), ('second','standard'), ('expired','expired');
		CREATE TABLE knowledge_docs (id TEXT PRIMARY KEY, title TEXT, kind TEXT, content TEXT);
		CREATE TABLE support_knowledge_drafts (id TEXT, published_knowledge_id TEXT, status TEXT);
		INSERT INTO knowledge_docs VALUES
		  ('title','导出权限说明','manual','## 权限' || char(10) || '检查当前账户。'),
		  ('body','目标目录手册','manual','## 目录' || char(10) || '导出权限 % 按账户配置。'),
		  ('other','其他版本导出权限','manual','其他版本。'),
		  ('support-faq-retracted','导出权限 FAQ','faq','下架说明。'),
		  ('no-edition','导出权限内部说明','manual','仅内部适用。');
		INSERT INTO knowledge_editions VALUES ('title','pro'), ('body','pro'), ('other','standard'), ('support-faq-retracted','pro');
		INSERT INTO support_knowledge_drafts VALUES ('draft','support-faq-retracted','withdrawn');
	`)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/consultation/library", publicConsultationLibrary(conn))
	mux.HandleFunc("GET /api/consultation/library/{source_id}", publicConsultationSource(conn))
	read := func(path, token string, want int) []byte {
		t.Helper()
		w := supportRequest(mux.ServeHTTP, "GET", "/api/consultation/library"+path, token, "")
		if w.Code != want || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("%s: %d %s, want %d and no-store", path, w.Code, w.Body, want)
		}
		return w.Body.Bytes()
	}
	read("?edition_id=pro", "", 401)
	read("?edition_id=expired", "legacy", 403)
	read("?edition_id=pro&kind=secret", "legacy", 422)
	read("/other?edition_id=pro", "legacy", 404)
	read("/body?edition_id=standard", "legacy", 404)
	read("/support-faq-retracted?edition_id=pro", "legacy", 404)

	type item struct {
		ID        string
		Excerpt   string
		MatchedIn string `json:"matched_in"`
	}
	type page struct {
		Total, Offset int
		Items         []item
	}
	for _, scenario := range []struct {
		suffix        string
		offset, total int
		first, field  string
	}{
		{"&limit=1", 0, 2, "title", "title"},
		{"&limit=1&offset=1", 1, 2, "body", "body"},
		{"&kind=faq", 0, 0, "", ""},
	} {
		path := "?edition_id=pro&q=" + url.QueryEscape("导出权限") + scenario.suffix
		var result page
		if err := json.Unmarshal(read(path, "legacy", 200), &result); err != nil ||
			result.Total != scenario.total || result.Offset != scenario.offset {
			t.Fatalf("page %s: %+v, %v", path, result, err)
		}
		if scenario.first != "" && (len(result.Items) != 1 || result.Items[0].ID != scenario.first ||
			result.Items[0].MatchedIn != scenario.field) {
			t.Fatalf("wrong item for %s: %+v", path, result)
		}
	}
	var literal page
	if err := json.Unmarshal(read("?edition_id=pro&q=%25", "legacy", 200), &literal); err != nil ||
		len(literal.Items) != 1 || literal.Items[0].ID != "body" || !strings.Contains(literal.Items[0].Excerpt, "%") {
		t.Fatalf("percent should be literal search text: %+v, %v", literal, err)
	}

	type preview struct {
		Revision, Content string
		Sections          []consultationSection
	}
	var source preview
	if err := json.Unmarshal(read("/body?edition_id=pro", "legacy", 200), &source); err != nil ||
		!consultationRevisionPattern.MatchString(source.Revision) ||
		len(source.Sections) != 1 || source.Sections[0].Title != "目录" || source.Sections[0].End != 2 {
		t.Fatalf("preview: %+v, %v", source, err)
	}
	before := source.Revision
	if _, err := conn.Exec("UPDATE knowledge_docs SET content = content || '新说明' WHERE id = 'body'"); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(read("/body?edition_id=pro", "legacy", 200), &source); err != nil || source.Revision == before {
		t.Fatalf("preview revision did not update: %+v, %v", source, err)
	}
	if _, err := conn.Exec("UPDATE orders SET expires_at = 1 WHERE id IN ('one','second')"); err != nil {
		t.Fatal(err)
	}
	read("?edition_id=pro", "legacy", 403)
	read("/body?edition_id=pro", "legacy", 404)
}

func TestConsultationOutlineSkipsExamplesAndUsesOriginalLineNumbers(t *testing.T) {
	raw := "Introduction\r\n\r\n## First\r\n~~~example\r\n# Example\r\n~~~\r\nInstructions\r\nSecond\r\n------\r\nWords\r\n"
	items, limited := consultationOutline(raw)
	if limited || len(items) != 3 || items[0] != (consultationSection{Title: "文首", Start: 1, End: 2}) ||
		items[1] != (consultationSection{Title: "First", Level: 2, Start: 3, End: 7}) ||
		items[2] != (consultationSection{Title: "Second", Level: 2, Start: 8, End: 11}) {
		t.Fatalf("outline: %+v, limited=%t", items, limited)
	}
	items, limited = consultationOutline(strings.Repeat("## Section\nText\n", 250))
	if !limited || len(items) != 240 || items[239].End != 480 {
		t.Fatalf("section cap selected content outside that heading, count=%d limited=%t", len(items), limited)
	}
}

func TestConsultationRequestStatusIsScopedToTheOriginalCustomer(t *testing.T) {
	chat, conn := supportChatFixture(t)
	_, err := conn.Exec(`
		CREATE TABLE chat_turn_requests (user_id TEXT, request_id TEXT, conversation_id TEXT, lease_until REAL, response TEXT);
		INSERT INTO chat_turn_requests VALUES ('u1','done','c1',0,'{"message_id":"a1"}'),
		  ('u1','busy','c1',unixepoch()+60,NULL), ('u1','stale','c1',0,NULL);
	`)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/chat/requests/{request_id}", chat.handleTurnStatus)
	for _, item := range []struct{ id, token, state string }{
		{"done", "legacy", "saved"}, {"busy", "legacy", "running"}, {"stale", "legacy", "unconfirmed"},
		{"done", "other", "unconfirmed"}, {"missing", "legacy", "unconfirmed"},
	} {
		var body map[string]string
		w := supportRequest(mux.ServeHTTP, "GET", "/api/chat/requests/"+item.id, item.token, "")
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil || body["state"] != item.state {
			t.Fatalf("status for %+v: %d %s", item, w.Code, w.Body)
		}
		if item.state == "saved" && (body["message_id"] != "a1" || body["conversation_id"] != "c1") {
			t.Fatalf("saved lookup returned wrong answer: %+v", body)
		}
		if item.state != "saved" && len(body) != 1 {
			t.Fatalf("response disclosed another request context: %+v", body)
		}
	}
}
