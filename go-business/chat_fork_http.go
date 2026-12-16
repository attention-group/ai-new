package main

import (
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
)

func (c publicChat) handleChatFork(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	userID, err := c.userID(r)
	if err != nil {
		slog.Error("读取会话分支登录状态失败")
		chatFailure(w, http.StatusInternalServerError, "读取登录状态失败", nil)
		return
	}
	if userID == "" {
		chatFailure(w, http.StatusUnauthorized, "请先登录", nil)
		return
	}
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet:
		query := r.URL.Query()
		if query.Has("branch_id") {
			branchID := query.Get("branch_id")
			if !validForkID(branchID) || query.Has("conversation_id") || query.Has("message_id") || query.Has("view") || query.Has("cursor") {
				chatFailure(w, http.StatusUnprocessableEntity, "分支 ID 不合法", nil)
				return
			}
			fork, err := c.store.readFork(ctx, userID, branchID)
			if err != nil {
				writeForkError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, fork)
			return
		}
		conversationID, messageID := query.Get("conversation_id"), query.Get("message_id")
		if !validForkID(conversationID) || !validForkID(messageID) {
			chatFailure(w, http.StatusUnprocessableEntity, "会话或消息 ID 不合法", nil)
			return
		}
		if query.Get("view") == "branches" {
			page, err := c.store.listForks(ctx, userID, conversationID, messageID, query.Get("cursor"))
			if err != nil {
				writeForkError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, page)
			return
		}
		if query.Has("view") || query.Has("cursor") {
			chatFailure(w, http.StatusUnprocessableEntity, "分支查询参数不合法", nil)
			return
		}
		preview, err := c.store.forkPreview(ctx, userID, conversationID, messageID)
		if err != nil {
			writeForkError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, preview)
	case http.MethodPost:
		fields, ok := decodePublicObject(w, r)
		if !ok {
			chatFailure(w, http.StatusUnprocessableEntity, "请求体必须是 JSON 对象", nil)
			return
		}
		conversationID, _ := ticketString(fields["conversation_id"])
		messageID, _ := ticketString(fields["message_id"])
		requestID, _ := ticketString(fields["request_id"])
		if !validForkID(conversationID) || !validForkID(messageID) || !chatRequestIDPattern.MatchString(requestID) {
			chatFailure(w, http.StatusUnprocessableEntity, "会话、消息或请求 ID 不合法", nil)
			return
		}
		fork, created, err := c.store.createFork(ctx, userID, conversationID, messageID, requestID)
		if err != nil {
			writeForkError(w, err)
			return
		}
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		writeJSON(w, status, fork)
	default:
		w.Header().Set("Allow", "GET, POST")
		chatFailure(w, http.StatusMethodNotAllowed, "请求方法不受支持", nil)
	}
}

func validForkID(value string) bool {
	return value != "" && len(value) <= 64
}

func writeForkError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		chatFailure(w, http.StatusNotFound, "会话或消息不存在", nil)
	case errors.Is(err, errForkUnsupported):
		writeJSON(w, http.StatusConflict, map[string]string{
			"error_code": "fork_unsupported", "detail": "这条回答无法创建分支",
		})
	case errors.Is(err, errForkEditionUnavailable):
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error_code": "fork_edition_unavailable", "detail": "当前无法使用该产品版本创建分支",
		})
	case errors.Is(err, errForkRequestConflict):
		writeJSON(w, http.StatusConflict, map[string]string{
			"error_code": "fork_request_conflict", "detail": "同一个请求 ID 只能用于原分支请求",
		})
	case errors.Is(err, errForkCursor):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"error_code": "fork_invalid_cursor", "detail": "分支列表游标不合法",
		})
	default:
		slog.Error("处理会话分支失败")
		chatFailure(w, http.StatusInternalServerError, "处理会话分支失败", nil)
	}
}
