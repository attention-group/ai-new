package main

import (
	"aibusiness/internal/attempts"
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
		ConversationID       string          `json:"conversation_id"`
		MessageID            string          `json:"message_id"`
		Description          string          `json:"description"`
		IncludeRecentContext bool            `json:"include_recent_context"`
		Troubleshooting      *attempts.Share `json:"troubleshooting"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req) != nil {
		chatFailure(w, 422, "人工工单信息不合法", nil)
		return
	}
	req.Description = strings.TrimSpace(req.Description)
	if req.ConversationID == "" || len(req.ConversationID) > 64 || len(req.MessageID) > 64 ||
		utf8.RuneCountInString(req.Description) > 500 || (req.Troubleshooting != nil && req.MessageID == "") {
		chatFailure(w, 422, "人工工单信息不合法", nil)
		return
	}
	ticket, created, err := tickets.NewWriter(c.store.write).CreateHandoff(r.Context(), tickets.HandoffInput{
		ConversationID: req.ConversationID, MessageID: req.MessageID,
		UserID: user.ID, UserName: user.Name, Description: req.Description,
		IncludeRecentContext: req.IncludeRecentContext,
		Troubleshooting:      req.Troubleshooting,
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		chatFailure(w, 404, "会话或消息不存在", nil)
	case errors.Is(err, tickets.ErrEmptyDescription):
		chatFailure(w, 422, "请说明需要人工帮忙的问题", nil)
	case errors.Is(err, attempts.ErrChanged):
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "排查记录已更新，请重新选择要附给客服的记录", "error_code": "troubleshooting_changed",
		})
	case errors.Is(err, attempts.ErrInvalid):
		chatFailure(w, 422, "所选排查记录不合法", nil)
	case err != nil:
		chatFailure(w, 500, "创建人工工单失败", err)
	default:
		writeJSON(w, 200, map[string]any{"ticket": ticket, "created": created})
	}
}
