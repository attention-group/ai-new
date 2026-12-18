package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChatForkHTTPContract(t *testing.T) {
	store, conn := forkStoreFixture(t)
	forkTestTurn(t, conn, "origin", "a1", "pro", "Question", "Answer", 10)
	forkTestTurn(t, conn, "origin", "a2", "pro", "Second question", "Second answer", 20)
	forkTestTurn(t, conn, "second", "unscoped", "", "Legacy question", "Legacy answer", 10)
	forkTestTurn(t, conn, "second", "basic", "basic", "Basic question", "Basic answer", 20)
	forkTestTurn(t, conn, "foreign", "private", "pro", "Private question", "Private answer", 10)
	chat := publicChat{store: store}
	request := func(method, query, body, token string, wantStatus int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/public/api/conversation/fork"+query, strings.NewReader(body))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		chat.handleChatFork(w, r)
		if w.Code != wantStatus || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: got %d %s (Cache-Control %q), want %d with no-store",
				method, query, w.Code, w.Body.String(), w.Header().Get("Cache-Control"), wantStatus)
		}
		return w
	}

	const anchor = "?conversation_id=origin&message_id=a1"
	const creation = `{"conversation_id":"origin","message_id":"a1","request_id":"retry-1"}`
	request(http.MethodGet, anchor, "", "", http.StatusUnauthorized)
	request(http.MethodPost, "", creation, "", http.StatusUnauthorized)
	if w := request(http.MethodGet, "?conversation_id=foreign&message_id=private", "", "legacy", http.StatusNotFound); strings.Contains(w.Body.String(), "Private") {
		t.Fatalf("response disclosed foreign content: %s", w.Body)
	}
	request(http.MethodGet, anchor+"&branch_id=origin", "", "legacy", http.StatusUnprocessableEntity)
	request(http.MethodPost, "", `{"conversation_id":"origin","message_id":"a1"}`, "legacy", http.StatusUnprocessableEntity)
	if w := request(http.MethodGet, "?conversation_id=second&message_id=unscoped", "", "legacy", http.StatusConflict); !strings.Contains(w.Body.String(), `"error_code":"fork_unsupported"`) {
		t.Fatalf("unexpected unsupported answer error: %s", w.Body.String())
	}
	if w := request(http.MethodGet, "?conversation_id=second&message_id=basic", "", "legacy", http.StatusOK); !strings.Contains(w.Body.String(), `"can_create":false`) {
		t.Fatalf("unexpected preview for unavailable edition: %s", w.Body.String())
	}
	const unavailable = `{"conversation_id":"second","message_id":"basic","request_id":"basic"}`
	if w := request(http.MethodPost, "", unavailable, "legacy", http.StatusForbidden); !strings.Contains(w.Body.String(), `"error_code":"fork_edition_unavailable"`) {
		t.Fatalf("unexpected unavailable edition error: %s", w.Body.String())
	}

	w := request(http.MethodGet, anchor, "", "legacy", http.StatusOK)
	var preview forkPreview
	if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil || preview.Question != "Question" ||
		preview.Answer != "Answer" || preview.OriginConversationID != "origin" || preview.OriginMessageID != "a1" ||
		preview.EditionID != "pro" || preview.CopiedTurns != 1 || preview.ContextTruncated || !preview.CanCreate {
		t.Fatalf("unexpected preview: %s (%v)", w.Body.String(), err)
	}

	w = request(http.MethodPost, "", creation, "legacy", http.StatusCreated)
	var created forkDetails
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID == "" || created.ID == "origin" ||
		created.Title == "" || !created.OriginAvailable || created.OriginMessageID != "a1" {
		t.Fatalf("unexpected fork: %s (%v)", w.Body.String(), err)
	}
	request(http.MethodGet, "?branch_id="+created.ID, "", "other", http.StatusNotFound)
	for _, response := range []*httptest.ResponseRecorder{
		request(http.MethodPost, "", creation, "legacy", http.StatusOK),
		request(http.MethodGet, "?branch_id="+created.ID, "", "legacy", http.StatusOK),
	} {
		var details forkDetails
		if err := json.Unmarshal(response.Body.Bytes(), &details); err != nil || details != created {
			t.Fatalf("fork details differ from the created fork: %s (%v)", response.Body.String(), err)
		}
	}
	w = request(http.MethodGet, anchor+"&view=branches", "", "legacy", http.StatusOK)
	var page struct {
		Items []forkDetails `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Items) != 1 || page.Items[0] != created {
		t.Fatalf("unexpected branch list: %s (%v)", w.Body.String(), err)
	}
	request(http.MethodGet, anchor+"&view=branches", "", "other", http.StatusNotFound)
	w = request(http.MethodGet, anchor+"&view=branches&cursor=%21", "", "legacy", http.StatusUnprocessableEntity)
	if !strings.Contains(w.Body.String(), `"error_code":"fork_invalid_cursor"`) {
		t.Fatalf("unexpected cursor error: %s", w.Body.String())
	}
	conflict := strings.Replace(creation, `"a1"`, `"a2"`, 1)
	w = request(http.MethodPost, "", conflict, "legacy", http.StatusConflict)
	if !strings.Contains(w.Body.String(), `"error_code":"fork_request_conflict"`) {
		t.Fatalf("unexpected conflict: %s", w.Body.String())
	}
}
