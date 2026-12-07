package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
)

type executionRecord struct {
	Mode, Model, RetrievalMode, Status, ErrorCode string
	DurationMS                                    float64
	Suggest                                       bool
	Sources, Events                               any
}

func elapsedMilliseconds(started time.Time) float64 {
	return float64(time.Since(started).Microseconds()) / 1000
}

func executionFromReply(r agentReply, mode string, started time.Time) *executionRecord {
	sources, events := any([]any{}), any([]any{})
	if len(r.Sources) > 0 {
		_ = json.Unmarshal(r.Sources, &sources)
	}
	if len(r.Trace) > 0 {
		_ = json.Unmarshal(r.Trace, &events)
	}
	status, code := "success", ""
	if r.Terminal == "model_error" || r.Terminal == "max_iterations" {
		status, code = "error", r.Terminal
		eventList, _ := events.([]any)
		for _, event := range eventList {
			if m, ok := event.(map[string]any); ok && m["kind"] == "error" {
				if c, ok := m["error_code"].(string); ok && c != "" {
					code = c
				}
			}
		}
	}
	duration := elapsedMilliseconds(started)
	first := r.FirstContentMS
	if first == nil && r.Reply != nil && strings.TrimSpace(*r.Reply) != "" {
		first = &duration
	}
	if first != nil {
		eventList, _ := events.([]any)
		events = append(eventList, map[string]any{"kind": "response_timing", "first_content_ms": *first})
	}
	return &executionRecord{Status: status, ErrorCode: code, Mode: mode, Model: r.Model, RetrievalMode: r.RetrievalMode,
		DurationMS: duration, Suggest: r.Suggest, Sources: sources, Events: events}
}

func firstContentTiming(events any) *float64 {
	list, _ := events.([]any)
	for i := len(list) - 1; i >= 0; i-- {
		entry, _ := list[i].(map[string]any)
		if value, ok := entry["first_content_ms"].(float64); entry["kind"] == "response_timing" && ok && value >= 0 {
			return &value
		}
	}
	return nil
}

func timingSummary(values []float64) map[string]any {
	if len(values) == 0 {
		return map[string]any{"samples": 0, "p50_ms": nil, "p95_ms": nil}
	}
	slices.Sort(values)
	return map[string]any{"samples": len(values), "p50_ms": values[int(math.Ceil(.50*float64(len(values))))-1],
		"p95_ms": values[int(math.Ceil(.95*float64(len(values))))-1]}
}

func publicAgentExecutions(conn *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireTicketAdmin(conn, w, r); !ok {
			return
		}
		rows, err := conn.QueryContext(r.Context(), `SELECT e.id,COALESCE(e.message_id,''),e.status,e.error_code,
			e.conversation_id,e.user_id,e.mode,e.model,e.retrieval_mode,e.duration_ms,e.suggest_ticket,e.sources,e.events,
			e.created_at,COALESCE(m.content,''),COALESCE(q.content,''),
			COALESCE((SELECT action FROM answer_ratings f WHERE f.message_id=e.message_id LIMIT 1),''),
			EXISTS(SELECT 1 FROM chat_handoffs h WHERE h.conversation_id=e.conversation_id AND h.message_id=e.message_id)
			FROM agent_executions e LEFT JOIN messages m ON m.id=e.message_id
			LEFT JOIN answer_context ac ON ac.message_id=e.message_id LEFT JOIN messages q ON q.id=ac.question_message_id
			ORDER BY e.created_at DESC,e.id DESC LIMIT 100`)
		if err != nil {
			chatFailure(w, 500, "读取执行记录失败", err)
			return
		}
		defer rows.Close()
		items := []map[string]any{}
		var firstContent, totalDuration []float64
		for rows.Next() {
			var id, msg, status, errorCode, conv, user, mode, model, retrieval, sources, events, answer, question, feedback string
			var duration, created float64
			var suggest, handedOff bool
			if err = rows.Scan(&id, &msg, &status, &errorCode, &conv, &user, &mode, &model, &retrieval, &duration, &suggest, &sources, &events, &created, &answer, &question, &feedback, &handedOff); err != nil {
				chatFailure(w, 500, "读取执行记录失败", err)
				return
			}
			var src, ev any
			_ = json.Unmarshal([]byte(sources), &src)
			_ = json.Unmarshal([]byte(events), &ev)
			first := firstContentTiming(ev)
			if status == "success" {
				totalDuration = append(totalDuration, duration)
				if first != nil {
					firstContent = append(firstContent, *first)
				}
			}
			items = append(items, map[string]any{"id": id, "message_id": msg, "status": status, "error_code": errorCode,
				"conversation_id": conv, "user_id": user, "mode": mode, "model": model, "retrieval_mode": retrieval,
				"duration_ms": duration, "first_content_ms": first, "suggest_ticket": suggest, "handed_off": handedOff,
				"sources": src, "events": ev, "created_at": created, "answer": answer, "question": question, "feedback": feedback})
		}
		if err = rows.Err(); err != nil {
			chatFailure(w, 500, "读取执行记录失败", err)
			return
		}
		writeJSON(w, 200, map[string]any{"items": items, "timing": map[string]any{
			"first_content": timingSummary(firstContent), "total": timingSummary(totalDuration)}})
	}
}

func (c publicChat) recordFailure(userID, conversationID, mode, code string, started time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := c.store.write.ExecContext(ctx, `INSERT INTO agent_executions (id,message_id,status,error_code,conversation_id,user_id,mode,model,retrieval_mode,duration_ms,suggest_ticket,sources,events,created_at) VALUES (?,NULL,?,?,?,?,?,?,?,?,?,?,?,?)`, chatRecordID(), "error", code, conversationID, userID, mode, "", "", float64(time.Since(started).Microseconds())/1000, false, "[]", "[]", chatNow())
	if err != nil {
		slog.Error("保存失败执行记录失败", "err", err)
	}
}
