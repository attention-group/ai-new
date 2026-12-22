package main

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type publicChat struct {
	store    chatStore
	agentURL *url.URL
	token    string
	client   *http.Client
}

func newPublicChat(store chatStore) publicChat {
	raw := strings.TrimSpace(os.Getenv("AGENT_INTERNAL_URL"))
	base, err := url.Parse(raw)
	if err != nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") {
		base = nil
	}
	return publicChat{
		store: store, agentURL: base, token: strings.TrimSpace(os.Getenv("AGENT_INTERNAL_TOKEN")),
		client: &http.Client{
			Timeout: 5 * time.Minute,
			Transport: &http.Transport{
				DialContext:     (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
				IdleConnTimeout: 90 * time.Second,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (c publicChat) userID(r *http.Request) (string, error) {
	user, err := resolveTicketUser(c.store.read, r)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return user.ID, err
}

func (c publicChat) handleConversationCollection(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	userID, err := c.userID(r)
	if err != nil {
		chatFailure(w, http.StatusInternalServerError, "读取登录状态失败", err)
		return
	}
	if userID == "" {
		chatFailure(w, http.StatusUnauthorized, "请先登录", nil)
		return
	}
	if r.Method == http.MethodPost {
		id, err := insertConversation(r.Context(), c.store.write, userID)
		if err != nil {
			chatFailure(w, http.StatusInternalServerError, "新建会话失败", err)
			return
		}
		writeJSON(w, http.StatusCreated, conversationSummary{ID: id})
		return
	}
	items, err := c.store.listConversations(r.Context(), userID)
	if err != nil {
		chatFailure(w, http.StatusInternalServerError, "读取会话列表失败", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversations": items})
}

func (c publicChat) handleConversation(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	query := r.URL.Query()
	offset, limit := 0, 100
	paged := query.Has("offset") || query.Has("limit")
	var err error
	if query.Has("offset") {
		offset, err = strconv.Atoi(query.Get("offset"))
		if err != nil || offset < 0 {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"detail": "offset 必须是非负整数"})
			return
		}
	}
	if query.Has("limit") {
		limit, err = strconv.Atoi(query.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"detail": "limit 必须为 1 到 100"})
			return
		}
	}
	selected := query.Get("conversation_id")
	if query.Has("conversation_id") && (selected == "" || len(selected) > 64) {
		chatFailure(w, http.StatusUnprocessableEntity, "会话 ID 不合法", nil)
		return
	}
	userID, err := c.userID(r)
	if err == nil && selected != "" && userID == "" {
		chatFailure(w, http.StatusUnauthorized, "请先登录", nil)
		return
	}
	if err == nil {
		var result map[string]any
		result, err = c.store.conversation(r.Context(), userID, selected, offset, limit, paged)
		if err == nil {
			writeJSON(w, http.StatusOK, result)
			return
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		chatFailure(w, http.StatusNotFound, "会话不存在", nil)
		return
	}
	chatFailure(w, http.StatusInternalServerError, "读取会话失败", err)
}

type agentReply struct {
	FirstContentMS *float64        `json:"-"`
	EditionID      string          `json:"edition_id"`
	Reply          *string         `json:"reply"`
	Suggest        bool            `json:"suggest_ticket"`
	Sources        json.RawMessage `json:"sources"`
	Trace          json.RawMessage `json:"trace"`
	TriedStep      string          `json:"tried_step"`
	Terminal       string          `json:"terminal"`
	Model          string          `json:"model"`
	RetrievalMode  string          `json:"retrieval_mode"`
}

var chatRequestIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
var consultationRevisionPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

type consultationDocument struct {
	ID       string `json:"id"`
	Revision string `json:"revision"`
	Start    int    `json:"start_line,omitempty"`
	End      int    `json:"end_line,omitempty"`
}

func (d consultationDocument) validRange() bool {
	return d.Start == 0 && d.End == 0 || d.Start > 0 && d.End >= d.Start && d.End <= 16<<20
}

func (c publicChat) respond(w http.ResponseWriter, r *http.Request, stream bool) {
	fields, ok := decodePublicObject(w, r)
	if !ok {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"detail": "请求体必须是 JSON 对象"})
		return
	}
	message, valid := ticketString(fields["message"])
	if !valid || strings.TrimSpace(message) == "" || utf8.RuneCountInString(message) > 10000 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"detail": "问题必须为 1 至 10000 字"})
		return
	}
	if c.agentURL == nil || c.token == "" {
		chatFailure(w, http.StatusServiceUnavailable, "Agent 服务未配置", nil)
		return
	}
	userID, err := c.userID(r)
	if err != nil {
		chatFailure(w, http.StatusInternalServerError, "读取登录状态失败", err)
		return
	}
	var selected string
	if raw, exists := fields["conversation_id"]; exists {
		var valid bool
		selected, valid = ticketString(raw)
		if !valid || selected == "" || len(selected) > 64 {
			chatFailure(w, http.StatusUnprocessableEntity, "会话 ID 不合法", nil)
			return
		}
	}
	if userID == "" {
		chatFailure(w, http.StatusUnauthorized, "请先登录", nil)
		return
	}
	var edition string
	if raw, exists := fields["edition_id"]; exists {
		edition, valid = ticketString(raw)
		if !valid || len(edition) > 64 {
			chatFailure(w, http.StatusUnprocessableEntity, "产品版本不合法", nil)
			return
		}
	}
	var document *consultationDocument
	if raw, exists := fields["document"]; exists {
		if json.Unmarshal(raw, &document) != nil || document == nil ||
			!validConsultationSourceID(document.ID) || !consultationRevisionPattern.MatchString(document.Revision) || !document.validRange() ||
			!catalogIDPattern.MatchString(edition) {
			chatFailure(w, http.StatusUnprocessableEntity, "指定资料需要有效的资料编号、修订和咨询版本", nil)
			return
		}
	}
	var requestID string
	if raw, exists := fields["request_id"]; exists {
		requestID, valid = ticketString(raw)
		if !valid || !chatRequestIDPattern.MatchString(requestID) {
			chatFailure(w, http.StatusUnprocessableEntity, "请求 ID 不合法", nil)
			return
		}
	}
	turn := newChatTurn(userID, requestID, selected, edition, message, document)
	replay, err := c.store.startTurn(r.Context(), &turn, selected)
	if errors.Is(err, sql.ErrNoRows) {
		chatFailure(w, http.StatusNotFound, "会话不存在", nil)
		return
	}
	if errors.Is(err, errChatBusy) {
		w.Header().Set("Retry-After", "2")
		writeJSON(w, http.StatusConflict, map[string]string{"code": "chat_busy", "detail": "当前会话还有一条问题正在处理，请稍后重试。"})
		return
	}
	if errors.Is(err, errChatRequestChanged) {
		chatFailure(w, http.StatusConflict, "同一个请求 ID 只能用于原问题", nil)
		return
	}
	if err != nil {
		chatFailure(w, http.StatusInternalServerError, "读取会话失败", err)
		return
	}
	if replay != nil {
		if stream {
			var result agentReply
			if err := json.Unmarshal(replay, &result); err != nil {
				chatFailure(w, http.StatusInternalServerError, "读取已保存回答失败", err)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("X-Accel-Buffering", "no")
			evidence, _ := json.Marshal(map[string]json.RawMessage{"sources": result.Sources})
			_, _ = fmt.Fprintf(w, "event: retrieval\ndata: %s\n\nevent: done\ndata: %s\n\n", evidence, replay)
			_ = http.NewResponseController(w).Flush()
		} else {
			writeJSON(w, http.StatusOK, replay)
		}
		return
	}
	defer c.store.releaseTurn(r.Context(), turn)
	id := turn.conversationID
	agentPayload := map[string]any{"user_id": userID, "message": message, "edition_id": edition, "conversation_id": id}
	if document != nil {
		agentPayload["document"] = document
	}
	payload, err := json.Marshal(agentPayload)
	if err != nil {
		chatFailure(w, http.StatusInternalServerError, "编码 Agent 请求失败", err)
		return
	}
	action := "reply"
	if stream {
		action = "stream"
	}
	target := c.agentURL.JoinPath("internal", "agent", "scoped", action)
	if document != nil {
		// Use a dedicated endpoint so older agents fail closed during a rolling upgrade.
		target = c.agentURL.JoinPath("internal", "agent", "scoped", "document", action)
	}
	request, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target.String(), bytes.NewReader(payload))
	if err != nil {
		chatFailure(w, http.StatusBadGateway, "Agent 请求失败", err)
		return
	}
	request.Header.Set("X-Agent-Token", c.token)
	request.Header.Set("Content-Type", "application/json")
	started := time.Now()
	response, err := c.client.Do(request)
	if err != nil {
		c.recordFailure(userID, id, action, "agent_unavailable", started)
		chatFailure(w, http.StatusBadGateway, "Agent 服务暂不可用", err)
		return
	}
	defer response.Body.Close()
	if document != nil && response.StatusCode == http.StatusConflict {
		var failure struct {
			Detail struct {
				Code string `json:"code"`
			} `json:"detail"`
		}
		if json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&failure) == nil {
			switch failure.Detail.Code {
			case "consultation_document_changed":
				writeJSON(w, http.StatusConflict, map[string]string{
					"code": failure.Detail.Code, "detail": "资料已更新，请重新打开原文核对后再提问。",
				})
				return
			case "consultation_document_unavailable":
				writeJSON(w, http.StatusConflict, map[string]string{
					"code": failure.Detail.Code, "detail": "该资料或版本已不可用，请调整资料后再提问。",
				})
				return
			}
		}
	}
	if response.StatusCode == http.StatusTooManyRequests {
		c.recordFailure(userID, id, action, "rate_limited", started)
		var detail map[string]any
		if json.NewDecoder(io.LimitReader(response.Body, 1<<16)).Decode(&detail) != nil {
			detail = map[string]any{"detail": "请求过于频繁，请稍后再试"}
		}
		w.Header().Set("Retry-After", response.Header.Get("Retry-After"))
		writeJSON(w, response.StatusCode, detail)
		return
	}
	if response.StatusCode != http.StatusOK {
		c.recordFailure(userID, id, action, "agent_http_error", started)
		chatFailure(w, http.StatusBadGateway, "Agent 服务暂不可用", fmt.Errorf("Agent HTTP %d", response.StatusCode))
		return
	}
	if stream {
		if !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
			c.recordFailure(userID, id, action, "invalid_stream", started)
			chatFailure(w, http.StatusBadGateway, "Agent 流式响应无效", nil)
			return
		}
		c.forwardChatStream(w, r, response.Body, turn, message, started)
		return
	}
	var result agentReply
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&result); err != nil || result.Reply == nil {
		c.recordFailure(userID, id, action, "invalid_response", started)
		chatFailure(w, http.StatusBadGateway, "Agent 响应无效", err)
		return
	}
	reply := map[string]any{"reply": *result.Reply, "suggest_ticket": result.Suggest, "sources": result.Sources,
		"trace": result.Trace, "edition_id": result.EditionID}
	if err := c.store.saveTurn(r.Context(), turn, message, result, executionFromReply(result, "reply", started), reply); err != nil {
		chatFailure(w, http.StatusInternalServerError, "保存对话失败", err)
		return
	}
	writeJSON(w, http.StatusOK, reply)
}

func (c publicChat) forwardChatStream(w http.ResponseWriter, r *http.Request, body io.Reader, turn chatTurn, message string, started time.Time) {
	userID, id := turn.userID, turn.conversationID
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), 8<<20)
	var event, data string
	var sources json.RawMessage
	var firstContentMS *float64
frames:
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		case line == "" && event != "":
			if event == "delta" && firstContentMS == nil {
				var delta struct {
					Text string `json:"text"`
				}
				if json.Unmarshal([]byte(data), &delta) == nil && strings.TrimSpace(delta.Text) != "" {
					elapsed := elapsedMilliseconds(started)
					firstContentMS = &elapsed
				}
			}
			if event == "retrieval" {
				var retrieval struct {
					Sources json.RawMessage `json:"sources"`
				}
				if json.Unmarshal([]byte(data), &retrieval) == nil {
					sources = retrieval.Sources
				}
			}
			if event == "error" {
				c.recordFailure(userID, id, "stream", "stream_error", started)
			}
			if event == "done" {
				var result agentReply
				if json.Unmarshal([]byte(data), &result) != nil || result.Reply == nil {
					break frames
				}
				result.FirstContentMS = firstContentMS
				var fields map[string]any
				if json.Unmarshal([]byte(data), &fields) != nil {
					break frames
				}
				result.Sources = sources
				fields["sources"] = sources
				if err := c.store.saveTurn(r.Context(), turn, message, result, executionFromReply(result, "stream", started), fields); err != nil {
					slog.Error("保存流式对话失败", "err", err)
					_, _ = fmt.Fprint(w, "event: error\ndata: {\"message\":\"保存对话失败\"}\n\n")
					_ = controller.Flush()
					return
				}
				payload, _ := json.Marshal(fields)
				data = string(payload)
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
				return
			}
			if err := controller.Flush(); err != nil || event == "done" || event == "error" {
				return
			}
			event, data = "", ""
		}
	}
	c.recordFailure(userID, id, "stream", "stream_interrupted", started)
	if r.Context().Err() == nil {
		_, _ = fmt.Fprint(w, "event: error\ndata: {\"message\":\"生成中断\"}\n\n")
		_ = controller.Flush()
	}
}

func answerSources(value json.RawMessage) json.RawMessage {
	if data := bytes.TrimSpace(value); len(data) > 0 && data[0] == '[' && json.Valid(data) {
		return data
	}
	return json.RawMessage("[]")
}

func chatFailure(w http.ResponseWriter, status int, message string, err error) {
	if err != nil {
		slog.Error(message, "err", err)
	}
	writeJSON(w, status, map[string]string{"detail": message})
}
