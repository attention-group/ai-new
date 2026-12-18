package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestAnswerEvidenceOwnershipAndSourceVisibility(t *testing.T) {
	conn, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`
		CREATE TABLE users (id TEXT, username TEXT, role TEXT, name TEXT);
		CREATE TABLE sessions (token TEXT, user_id TEXT, username TEXT, expires_at REAL);
		INSERT INTO users VALUES ('owner','owner','customer','Owner'),
			('other','other','customer','Other'), ('admin','admin','admin','Admin');
		INSERT INTO sessions SELECT id, id, username, unixepoch()+60 FROM users;
		CREATE TABLE conversations (id TEXT, user_id TEXT);
		INSERT INTO conversations VALUES ('mine','owner'), ('theirs','other'), ('staff','admin');
		CREATE TABLE messages (id TEXT, conversation_id TEXT, role TEXT);
		INSERT INTO messages VALUES ('reply','mine','assistant'), ('old','mine','assistant'),
			('expired','mine','assistant'), ('empty','mine','assistant'), ('question','mine','user'),
			('other-reply','theirs','assistant'), ('admin-reply','staff','assistant');
		CREATE TABLE answer_context (message_id TEXT, edition_id TEXT, sources TEXT);
		CREATE TABLE knowledge_docs (id TEXT, title TEXT, kind TEXT, content TEXT);
		CREATE TABLE support_knowledge_drafts (status TEXT, published_knowledge_id TEXT);
		CREATE TABLE knowledge_editions (knowledge_id TEXT, edition_id TEXT);
		CREATE TABLE order_editions (order_id TEXT, edition_id TEXT);
		CREATE TABLE orders (id TEXT, user_id TEXT, status TEXT, started_at REAL, expires_at REAL);
		INSERT INTO orders VALUES ('pro-order','owner','active',unixepoch()-60,unixepoch()+60),
			('basic-order','owner','active',unixepoch()-60,unixepoch()+60),
			('archived-order','owner','active',unixepoch()-90,unixepoch()-60),
			('other-order','other','active',unixepoch()-60,unixepoch()+60);
		INSERT INTO order_editions VALUES ('pro-order','pro'), ('basic-order','basic'),
			('archived-order','archived'), ('other-order','pro');
		INSERT INTO knowledge_docs VALUES ('matched','Current title','manual',''),
			('changed','Changed','manual','Updated procedure'),
			('both','Both editions','manual','Shared data'),
			('basic','Basic only','manual','BASIC_SECRET'),
			('support-faq-withdrawn','WITHDRAWN_CURRENT_TITLE','faq','WITHDRAWN_SECRET'),
			('support-faq-orphan','ORPHAN_CURRENT_TITLE','faq','ORPHAN_SECRET'),
			('unlinked','Unlinked','manual','UNLINKED_SECRET');
		INSERT INTO support_knowledge_drafts VALUES ('withdrawn','support-faq-withdrawn');
		INSERT INTO knowledge_editions VALUES ('matched','pro'),('changed','pro'),
			('support-faq-withdrawn','pro'),('support-faq-orphan','pro'),('unlinked','pro'),
			('both','pro'),('both','basic'),('both','archived'),('basic','basic');
	`)
	prefix := strings.Repeat("前", 100) + "\r\n🙂并"
	excerpt := "点击确认🚀\r\n继续操作"
	suffix := strings.Repeat("后", 100)
	document := prefix + excerpt + suffix
	exec("UPDATE knowledge_docs SET content = ? WHERE id = 'matched'", document)
	anchor := testEvidenceAnchor(document, excerpt)
	var probe uint64
	for _, b := range []byte(excerpt)[:min(len(excerpt), evidenceProbeBytes)] {
		probe = probe*evidenceProbeBase + uint64(b) + 1
	}
	anchor["prefix_probe"] = fmt.Sprintf("%016x", probe)
	anchor["before_bytes"] = evidenceNeighborBytes
	anchor["before_digest"] = evidenceDigest(prefix[len(prefix)-evidenceNeighborBytes:])
	anchor["after_bytes"] = evidenceNeighborBytes
	anchor["after_digest"] = evidenceDigest(suffix[:evidenceNeighborBytes])
	validSource := map[string]any{
		"id": "matched", "title": "Saved title", "kind": "manual", "step_number": 3,
		"passage": anchor,
	}
	changedSource := map[string]any{
		"id": "changed", "title": "Former procedure",
		"passage": testEvidenceAnchor("Private old procedure", "Private old procedure"),
	}
	scopedSources := []any{validSource, changedSource,
		map[string]any{"id": "basic", "title": "Saved basic title"},
		map[string]any{"id": "both", "edition_id": "basic"},
		map[string]any{"id": "support-faq-withdrawn", "title": "Saved historical title"},
		map[string]any{"id": "support-faq-orphan"},
		map[string]any{"id": "missing"},
	}
	legacySources := []any{map[string]any{"id": "both", "title": "Saved both-edition title"}}
	save := func(id string, edition any, sources []any) {
		t.Helper()
		raw, err := json.Marshal(sources)
		if err != nil {
			t.Fatal(err)
		}
		exec("INSERT INTO answer_context VALUES (?, ?, ?)", id, edition, string(raw))
	}
	save("reply", "pro", scopedSources)
	save("other-reply", "pro", scopedSources)
	save("admin-reply", "pro", scopedSources)
	save("question", "pro", scopedSources)
	save("expired", "archived", legacySources)
	save("old", nil, legacySources)

	chat := publicChat{store: chatStore{read: conn}}
	get := func(args, token string, status int, out any) string {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/public/api/conversation/evidence?"+args, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		chat.handleAnswerEvidence(w, r)
		if w.Code != status || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("GET evidence?%s as %s = %d, cache %q, body %s",
				args, token, w.Code, w.Header().Get("Cache-Control"), w.Body)
		}
		if out != nil {
			if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
				t.Fatal(err)
			}
		}
		return w.Body.String()
	}
	type listResult struct {
		MessageID string `json:"message_id"`
		EditionID string `json:"edition_id"`
		Items     []answerEvidenceItem
	}
	var list listResult
	body := get("message_id=reply", "owner", 200, &list)
	wantIDs := []string{"matched", "changed", "basic", "both", "support-faq-withdrawn", "support-faq-orphan", "missing"}
	if list.MessageID != "reply" || list.EditionID != "pro" || len(list.Items) != len(wantIDs) {
		t.Fatalf("unexpected evidence %s", body)
	}
	matched := list.Items[0]
	if matched.Status != "matched" || matched.Title != "Saved title" || matched.Excerpt != excerpt ||
		matched.StepNumber != 3 || matched.Line != 2 || matched.Column != 3 || matched.DocumentChanged ||
		matched.Before != strings.Repeat("前", 76)+"\r\n🙂并" || matched.After != strings.Repeat("后", 80) {
		t.Fatalf("bad excerpt or position: %+v", matched)
	}
	for i, item := range list.Items {
		if item.ID != wantIDs[i] {
			t.Fatalf("source order changed: %+v", list.Items)
		}
		if i > 0 {
			wantStatus := "unavailable"
			if i == 1 {
				wantStatus = "changed"
			}
			if item.Status != wantStatus || item.Excerpt != "" || item.Before != "" || item.After != "" ||
				item.Line != 0 || item.Column != 0 {
				t.Fatalf("unexpected evidence for %s: %+v", item.ID, item)
			}
		}
	}
	for _, withheld := range []string{"Private old procedure", "BASIC_SECRET", "WITHDRAWN_", "ORPHAN_", "UNLINKED_SECRET"} {
		if strings.Contains(body, withheld) {
			t.Fatalf("response contains withheld data %q: %s", withheld, body)
		}
	}

	var full struct {
		ID, Title, Kind, Content, Excerpt string
		Line, Column                      int
		DocumentChanged                   bool `json:"document_changed"`
		Relocated                         bool
	}
	get("message_id=reply&source_id=matched", "owner", 200, &full)
	if full.ID != "matched" || full.Content != document || full.Title != "Current title" ||
		full.Excerpt != excerpt || full.Line != 2 || full.Column != 3 {
		t.Fatalf("unexpected source: %+v", full)
	}
	for _, id := range []string{"unlinked", "basic", "both", "support-faq-withdrawn", "support-faq-orphan", "missing", ""} {
		get("message_id=reply&source_id="+id, "owner", 404, nil)
	}
	for _, row := range [][2]string{
		{"other-reply", "owner"}, {"reply", "other"}, {"reply", "admin"},
		{"question", "owner"}, {"missing", "owner"}, {"reply", ""},
	} {
		get("message_id="+row[0], row[1], 404, nil)
		get("message_id="+row[0]+"&source_id=matched", row[1], 404, nil)
	}

	list = listResult{}
	get("message_id=old", "owner", 200, &list)
	if list.EditionID != "" || len(list.Items) != 1 || list.Items[0].Status != "legacy" || list.Items[0].Excerpt != "" {
		t.Fatalf("unexpected legacy evidence: %+v", list)
	}
	full.Content, full.Excerpt = "", ""
	get("message_id=old&source_id=both", "owner", 200, &full)
	if full.Content != "Shared data" || full.Excerpt != "" {
		t.Fatalf("old answer full text = %+v", full)
	}
	get("message_id=empty", "owner", 200, &list)
	if list.Items == nil || len(list.Items) != 0 {
		t.Fatalf("expected an empty evidence list: %+v", list)
	}
	get("message_id=expired", "owner", 200, &list)
	if len(list.Items) != 1 || list.Items[0].Status != "unavailable" {
		t.Fatalf("expired edition accepted another order: %+v", list)
	}
	get("message_id=expired&source_id=both", "owner", 404, nil)
	get("message_id=admin-reply&source_id=matched", "admin", 404, nil)

	exec("UPDATE knowledge_docs SET content = ? WHERE id = 'matched'", document+"new ending")
	get("message_id=reply", "owner", 200, &list)
	if item := list.Items[0]; item.Status != "matched" || !item.DocumentChanged || item.Excerpt != excerpt {
		t.Fatalf("change outside matching passage: %+v", item)
	}
	movedDocument := "新增说明\n" + document
	exec("UPDATE knowledge_docs SET content = ? WHERE id = 'matched'", movedDocument)
	list = listResult{}
	get("message_id=reply", "owner", 200, &list)
	if item := list.Items[0]; item.Status != "matched" || !item.DocumentChanged || !item.Relocated ||
		item.Excerpt != excerpt || item.Line != 3 || item.Column != 3 {
		t.Fatalf("expected a verified moved excerpt: %+v", item)
	}
	get("message_id=reply&source_id=matched", "owner", 200, &full)
	if full.Content != movedDocument || full.Excerpt != excerpt || full.Line != 3 || full.Column != 3 ||
		!full.DocumentChanged || !full.Relocated {
		t.Fatalf("expected a verified moved excerpt in full text: %+v", full)
	}
	exec("UPDATE orders SET expires_at = unixepoch()-1 WHERE id = 'pro-order'")
	get("message_id=reply&source_id=matched", "owner", 404, nil)
	list = listResult{}
	get("message_id=reply", "owner", 200, &list)
	if item := list.Items[0]; item.Status != "unavailable" || item.Excerpt != "" {
		t.Fatalf("expired source remained visible: %+v", item)
	}
}

func TestAnswerEvidenceMalformedAndBoundedAnchors(t *testing.T) {
	excerpt := strings.Repeat("🛠", maxEvidenceExcerpt)
	document := "line one\n" + excerpt
	for _, tc := range []struct {
		name   string
		anchor any
		status string
	}{
		{"unicode limit", testEvidenceAnchor(document, excerpt), "matched"},
		{"absent", nil, "legacy"},
		{"negative offset", map[string]any{"start": -1, "end": 1, "digest": evidenceDigest("l"), "document_digest": evidenceDigest(document)}, "legacy"},
		{"no start", map[string]any{"end": 1, "digest": evidenceDigest("l"), "document_digest": evidenceDigest(document)}, "legacy"},
		{"bad digest", map[string]any{"start": 0, "end": 1, "digest": "broken", "document_digest": evidenceDigest(document)}, "legacy"},
		{"wrong type", `{"start":0,"end":1}`, "legacy"},
		{"beyond document", testEvidenceAnchor(document+"x", excerpt+"x"), "legacy"},
		{"edited shorter", testEvidenceAnchor("line one\n"+excerpt+"x", strings.Repeat("🛠", maxEvidenceExcerpt-1)+"x"), "changed"},
		{"within rune", testEvidenceAnchor(document, excerpt[1:]), "changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.anchor)
			if err != nil {
				t.Fatal(err)
			}
			var item answerEvidenceItem
			item.matchPassage(document, raw)
			if item.Status != tc.status {
				t.Fatalf("status %s, want %s", item.Status, tc.status)
			}
			if item.Status == "matched" {
				if item.Excerpt != excerpt || !utf8.ValidString(item.Excerpt) {
					t.Fatal("Unicode excerpt was damaged")
				}
			} else if item.Excerpt != "" || item.Line != 0 {
				t.Fatalf("invalid anchor exposed an excerpt: %+v", item)
			}
		})
	}

	parsed := parseSavedEvidence(`[null,17,{"id":123},{"id":"one","passage":"bad"},{"id":"one"},{"id":"two"}]`)
	if len(parsed) != 2 || parsed[0].ID != "one" || parsed[1].ID != "two" {
		t.Fatalf("unexpected normalized list: %+v", parsed)
	}
	if len(parseSavedEvidence(`[{"id":"one"}`)) != 0 || len(parseSavedEvidence(strings.Repeat(" ", maxEvidenceSourceBytes)+`[{"id":"one"}]`)) != 0 {
		t.Fatal("malformed or oversized saved source lists were accepted")
	}
}

func testEvidenceAnchor(document, excerpt string) map[string]any {
	start := strings.Index(document, excerpt)
	return map[string]any{
		"start": start, "end": start + len(excerpt),
		"digest": evidenceDigest(excerpt), "document_digest": evidenceDigest(document),
	}
}
