package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"aibusiness/internal/tickets"
)

func publicResolutionProposal(conn *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		user, ok := requireTicketAdmin(conn, w, r)
		if !ok {
			return
		}
		fields, ok := decodePublicTicketBody(w, r)
		if !ok {
			return
		}
		id := r.PathValue("ticket_id")
		requestID, _ := ticketString(fields["request_id"])
		revision, _ := ticketString(fields["revision"])
		summary, _ := ticketString(fields["summary"])
		verification, validVerification := optionalResolutionText(fields, "verification")
		summary = strings.TrimSpace(summary)
		if !validResolutionTicket(id) || !chatRequestIDPattern.MatchString(requestID) || len(revision) != 64 ||
			summary == "" || utf8.RuneCountInString(summary) > 1000 || !validVerification {
			writeTicketInputError(w, "工单方案信息不合法")
			return
		}
		result, err := ticketWriter.ProposeResolution(r.Context(), id, user.Name, requestID, revision, summary, verification)
		writeResolutionResult(w, id, result, err)
	}
}

func publicResolutionResponse(conn *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		user, ok := requireTicketUser(conn, w, r)
		if !ok {
			return
		}
		if user.IsAdmin {
			writeSessionError(w, http.StatusForbidden, "TICKET_FORBIDDEN", "由工单所属客户确认方案")
			return
		}
		fields, ok := decodePublicTicketBody(w, r)
		if !ok {
			return
		}
		id := r.PathValue("ticket_id")
		requestID, _ := ticketString(fields["request_id"])
		resolutionID, _ := ticketString(fields["resolution_id"])
		decision, _ := ticketString(fields["decision"])
		note, validNote := optionalResolutionText(fields, "note")
		if !validResolutionTicket(id) || !chatRequestIDPattern.MatchString(requestID) ||
			!chatRequestIDPattern.MatchString(resolutionID) || !validNote ||
			decision != "confirm" && decision != "reopen" || decision == "reopen" && note == "" {
			writeTicketInputError(w, "工单确认信息不合法")
			return
		}
		result, err := ticketWriter.RespondResolution(r.Context(), id, user.ID, requestID, resolutionID, decision, note)
		writeResolutionResult(w, id, result, err)
	}
}

func validResolutionTicket(id string) bool {
	return id != "" && utf8.RuneCountInString(id) <= 64
}

func optionalResolutionText(fields map[string]json.RawMessage, key string) (string, bool) {
	if _, exists := fields[key]; !exists {
		return "", true
	}
	value, ok := ticketString(fields[key])
	value = strings.TrimSpace(value)
	return value, ok && utf8.RuneCountInString(value) <= 1000
}

func writeResolutionResult(w http.ResponseWriter, id string, ticket map[string]any, err error) {
	var owner *tickets.OwnershipError
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"ticket": ticket})
	case errors.As(err, &owner):
		writeTicketResult(w, id, nil, tickets.ErrNotFound)
	case errors.Is(err, tickets.ErrResolutionStale):
		writeSessionError(w, http.StatusConflict, "resolution_stale", "工单已更新，请查看最新状态")
	case errors.Is(err, tickets.ErrResolutionConflict):
		writeSessionError(w, http.StatusConflict, "resolution_conflict", "提交记录与当前请求不一致，请刷新工单")
	case errors.Is(err, tickets.ErrInvalidResolution):
		writeTicketInputError(w, "工单方案信息不合法")
	default:
		writeTicketResult(w, id, nil, err)
	}
}
