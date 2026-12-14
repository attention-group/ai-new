package main

import (
	"aibusiness/internal/tickets"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

type citationHandoffResponse struct {
	Created        bool
	SourceAttached *bool `json:"source_attached"`
	Ticket         struct {
		ID, Status, Evidence string
	}
}

func submitCitationHandoff(t *testing.T, chat publicChat, token, input string, status int) citationHandoffResponse {
	t.Helper()
	w := supportRequest(chat.handleHandoff, http.MethodPost, "/api/chat/handoff", token, input)
	if w.Code != status {
		t.Fatalf("POST handoff %s as %s = %d, want %d: %s", input, token, w.Code, status, w.Body)
	}
	var response citationHandoffResponse
	if status == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
	}
	return response
}

func TestCitationHandoffValidatesTheOriginalAnswer(t *testing.T) {
	chat, conn := supportChatFixture(t)
	cited := `{"conversation_id":"c1","message_id":"a1","source_id":"doc-1"}`
	for _, test := range []struct {
		token, input string
		status       int
	}{
		{"other", cited, 404},
		{"legacy", `{"conversation_id":"c2","message_id":"a1","source_id":"doc-1"}`, 404},
		{"legacy", `{"conversation_id":"c1","message_id":"q1","source_id":"doc-1"}`, 404},
		{"legacy", `{"conversation_id":"c1","message_id":"a1","source_id":"unknown"}`, 404},
		{"legacy", `{"conversation_id":"c1","source_id":"doc-1"}`, 422},
		{"legacy", `{"conversation_id":"c1","message_id":"a1","source_id":""}`, 422},
	} {
		submitCitationHandoff(t, chat, test.token, test.input, test.status)
	}
	var count int
	if err := conn.QueryRow("SELECT COUNT(*) FROM tickets").Scan(&count); err != nil || count != 0 {
		t.Fatalf("invalid citation created %d tickets: %v", count, err)
	}

	// Only the saved citation identity and title are copied to the new focus line.
	if _, err := conn.Exec("UPDATE answer_context SET sources = ? WHERE message_id = 'a1'",
		`[{"id":"doc-1","title":"导出\r\n手册","content":"PRIVATE-PASSAGE","passage":{"digest":"PRIVATE-DIGEST"}}]`,
	); err != nil {
		t.Fatal(err)
	}
	current := submitCitationHandoff(t, chat, "legacy", cited, 200)
	retry := submitCitationHandoff(t, chat, "legacy", cited, 200)
	focus := "客户请核对引用：导出 手册 [doc-1]"
	if !current.Created || retry.Created || current.Ticket.ID == "" || current.Ticket.ID != retry.Ticket.ID ||
		current.SourceAttached == nil || !*current.SourceAttached || retry.SourceAttached == nil || !*retry.SourceAttached ||
		!strings.HasSuffix(current.Ticket.Evidence, "\n"+focus) || retry.Ticket.Evidence != current.Ticket.Evidence ||
		strings.Contains(current.Ticket.Evidence, "PRIVATE-") || strings.Contains(current.Ticket.Evidence, "\r") {
		t.Fatalf("unexpected citation or retry: %+v %+v", current, retry)
	}
	var original, markers int
	if err := conn.QueryRow(`SELECT COUNT(message_id), COUNT(*) - COUNT(message_id) FROM chat_handoffs
		WHERE ticket_id = ?`, current.Ticket.ID).Scan(&original, &markers); err != nil || original != 1 || markers != 1 {
		t.Fatalf("expected single original message link and citation marker, got %d/%d: %v", original, markers, err)
	}
}

func TestCitationHandoffPreservesExistingTicketAndEvidence(t *testing.T) {
	const plain = `{"conversation_id":"c1","message_id":"a1"}`
	const cited = `{"conversation_id":"c1","message_id":"a1","source_id":"doc-1"}`
	const focus = "客户请核对引用：导出手册 [doc-1]"
	for _, status := range []string{"legacy", "open", "resolved", "closed"} {
		t.Run(status, func(t *testing.T) {
			chat, conn := supportChatFixture(t)
			var ticketID string
			existingEvidence := "历史工单依据\n" + focus
			if status == "legacy" {
				draft, _, err := tickets.NewWriter(conn).Create(t.Context(), tickets.CreateInput{
					ConversationID: "c1", UserID: "u1", UserName: "客户一",
					Description: "怎么导出", Evidence: existingEvidence,
				})
				if err != nil {
					t.Fatal(err)
				}
				ticketID = draft["id"].(string)
			} else {
				original := submitCitationHandoff(t, chat, "legacy", plain, 200)
				if original.SourceAttached != nil {
					t.Fatal("existing contract exposed an attachment for a plain handoff")
				}
				ticketID = original.Ticket.ID
				if _, err := conn.Exec("UPDATE tickets SET status = ?, evidence = ? WHERE id = ?", status, existingEvidence, ticketID); err != nil {
					t.Fatal(err)
				}
			}

			wantAttached := status == "legacy" || status == "open"
			for i := range 2 {
				response := submitCitationHandoff(t, chat, "legacy", cited, 200)
				if response.Created || response.Ticket.ID != ticketID || response.SourceAttached == nil || *response.SourceAttached != wantAttached {
					t.Fatalf("retry %d: unexpected handoff %+v", i, response)
				}
				evidence := response.Ticket.Evidence
				if wantAttached {
					if response.Ticket.Status != "open" || !strings.HasPrefix(evidence, existingEvidence+"\n") ||
						!strings.HasSuffix(evidence, "\n"+focus) || strings.Count(evidence, focus) != 2 {
						t.Fatalf("original evidence suppressed or duplicated the trusted attachment: %q", evidence)
					}
				} else if evidence != existingEvidence || response.Ticket.Status != status {
					t.Fatalf("terminal ticket was changed: %+v", response)
				}
			}
		})
	}
}

func TestCitationHandoffDoesNotChangeTheOriginalAnswerOfALinkedTicket(t *testing.T) {
	chat, conn := supportChatFixture(t)
	if _, err := conn.Exec("INSERT INTO messages VALUES ('a-before','c1','assistant','原先用于转人工的回答',3.5)"); err != nil {
		t.Fatal(err)
	}
	original := submitCitationHandoff(t, chat, "legacy", `{"conversation_id":"c1","message_id":"a-before"}`, 200)
	response := submitCitationHandoff(t, chat, "legacy",
		`{"conversation_id":"c1","message_id":"a1","source_id":"doc-1"}`, 200)
	if response.Created || response.Ticket.ID != original.Ticket.ID || response.SourceAttached == nil ||
		*response.SourceAttached || response.Ticket.Evidence != original.Ticket.Evidence {
		t.Fatalf("a different assistant answer modified the existing handoff: %+v", response)
	}
}
