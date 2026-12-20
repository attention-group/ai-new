package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"aibusiness/internal/attempts"
)

func (c publicChat) handleTroubleshootingList(w http.ResponseWriter, r *http.Request) {
	userID := c.historyUser(w, r)
	if userID == "" {
		return
	}
	cursor, err := attempts.DecodeCursor(r.URL.Query().Get("cursor"))
	if err != nil {
		chatFailure(w, http.StatusUnprocessableEntity, "分页位置不合法", nil)
		return
	}
	page, err := attempts.List(r.Context(), c.store.read, userID, cursor)
	if err != nil {
		chatFailure(w, http.StatusInternalServerError, "读取排查记录失败", err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (c publicChat) handleTroubleshootingJournal(w http.ResponseWriter, r *http.Request) {
	userID := c.historyUser(w, r)
	if userID == "" {
		return
	}
	conversationID := r.PathValue("conversation_id")
	messageID := r.PathValue("message_id")
	if len(conversationID) > 64 || len(messageID) > 64 {
		chatFailure(w, http.StatusNotFound, "回答不存在", nil)
		return
	}
	var journal attempts.Journal
	var err error
	if r.Method == http.MethodPut {
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		decoder.DisallowUnknownFields()
		var extra any
		if decoder.Decode(&journal) != nil || decoder.Decode(&extra) != io.EOF {
			chatFailure(w, http.StatusUnprocessableEntity, "排查记录格式不合法", nil)
			return
		}
		journal, err = attempts.Save(r.Context(), c.store.write, userID, conversationID, messageID, journal)
	} else {
		journal, err = attempts.Read(r.Context(), c.store.read, userID, conversationID, messageID)
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		chatFailure(w, http.StatusNotFound, "回答不存在", nil)
	case errors.Is(err, attempts.ErrInvalid):
		chatFailure(w, http.StatusUnprocessableEntity, "请检查操作、结果和备注", nil)
	case errors.Is(err, attempts.ErrChanged):
		writeJSON(w, http.StatusConflict, map[string]string{
			"error":      "排查记录已更新，请核对最新内容",
			"error_code": "troubleshooting_changed",
		})
	case err != nil:
		chatFailure(w, http.StatusInternalServerError, "处理排查记录失败", err)
	default:
		writeJSON(w, http.StatusOK, journal)
	}
}
