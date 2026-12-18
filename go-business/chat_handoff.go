package main

import (
	"aibusiness/internal/tickets"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"
)

func (c publicChat) handleHandoff(w http.ResponseWriter, r *http.Request) {
	user, ok := requireTicketUser(c.store.read, w, r)
	if !ok {
		return
	}
	var req struct {
		ConversationID       string  `json:"conversation_id"`
		MessageID            string  `json:"message_id"`
		SourceID             *string `json:"source_id"`
		Description          string  `json:"description"`
		IncludeRecentContext bool    `json:"include_recent_context"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req) != nil {
		chatFailure(w, 422, "人工工单信息不合法", nil)
		return
	}
	req.Description = strings.TrimSpace(req.Description)
	sourceID := ""
	if req.SourceID != nil {
		sourceID = *req.SourceID
		if req.MessageID == "" || !validEvidenceID(sourceID) {
			chatFailure(w, 422, "引用资料信息不合法", nil)
			return
		}
	}
	if req.ConversationID == "" || len(req.ConversationID) > 64 || len(req.MessageID) > 64 ||
		utf8.RuneCountInString(req.Description) > 500 {
		chatFailure(w, 422, "人工工单信息不合法", nil)
		return
	}
	result, err := tickets.NewWriter(c.store.write).CreateHandoffWithCitation(r.Context(), tickets.HandoffInput{
		ConversationID: req.ConversationID, MessageID: req.MessageID,
		UserID: user.ID, UserName: user.Name, Description: req.Description,
		IncludeRecentContext: req.IncludeRecentContext,
	}, sourceID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		chatFailure(w, 404, "会话或消息不存在", nil)
	case errors.Is(err, tickets.ErrHandoffCitationNotFound):
		chatFailure(w, 404, "回答中没有此引用", nil)
	case errors.Is(err, tickets.ErrEmptyDescription):
		chatFailure(w, 422, "请说明需要人工帮忙的问题", nil)
	case err != nil:
		chatFailure(w, 500, "创建人工工单失败", err)
	default:
		response := map[string]any{"ticket": result.Ticket, "created": result.Created}
		if sourceID != "" {
			response["source_attached"] = result.SourceAttached
		}
		writeJSON(w, 200, response)
	}
}
