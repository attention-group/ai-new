package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"aibusiness/internal/tickets"
)

func publicTicketAssignment(conn *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		user, ok := requireTicketAdmin(conn, w, r)
		if !ok {
			return
		}
		id := r.PathValue("ticket_id")
		if id == "" || utf8.RuneCountInString(id) > 64 {
			writeTicketInputError(w, "工单号不合法")
			return
		}
		if r.Method == http.MethodPut {
			saveTicketAssignment(w, r, id, user)
			return
		}
		before := 0
		if r.URL.Query().Has("before") {
			var err error
			before, err = strconv.Atoi(r.URL.Query().Get("before"))
			if err != nil || before <= 0 {
				writeTicketInputError(w, "交接记录分页位置不合法")
				return
			}
		}
		detail, err := ticketRepo.ReadAssignment(r.Context(), id, user.ID, before)
		if err != nil {
			writeTicketLookupError(w, id, "读取交接", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"assignment": detail})
	}
}

func saveTicketAssignment(w http.ResponseWriter, r *http.Request, id string, user ticketUser) {
	var request struct {
		RequestID string `json:"request_id"`
		Revision  *int   `json:"revision"`
		Action    string `json:"action"`
		TargetID  string `json:"target_id"`
		Note      string `json:"note"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	decoder.DisallowUnknownFields()
	var extra json.RawMessage
	if decoder.Decode(&request) != nil || decoder.Decode(&extra) != io.EOF || request.Revision == nil ||
		!chatRequestIDPattern.MatchString(request.RequestID) {
		writeTicketInputError(w, "交接操作格式不合法")
		return
	}
	result, err := ticketWriter.ChangeAssignment(r.Context(), id, tickets.AssignmentPerson{ID: user.ID, Name: user.Name},
		tickets.AssignmentInput{RequestID: request.RequestID, Revision: *request.Revision, Action: request.Action,
			TargetID: request.TargetID, Note: request.Note})
	if err != nil {
		if !writeAssignmentError(w, err) {
			writeTicketLookupError(w, id, "更新交接", err)
		}
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func writeAssignmentError(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, tickets.ErrAssignmentChanged):
		writeSessionError(w, http.StatusConflict, "TICKET_ASSIGNMENT_CHANGED", err.Error())
	case errors.Is(err, tickets.ErrAssignmentDenied):
		writeSessionError(w, http.StatusConflict, "TICKET_ASSIGNMENT_DENIED", err.Error())
	case errors.Is(err, tickets.ErrAssignmentReplay):
		writeSessionError(w, http.StatusConflict, "TICKET_ASSIGNMENT_REQUEST_USED", err.Error())
	case errors.Is(err, tickets.ErrAssignmentTarget):
		writeSessionError(w, http.StatusUnprocessableEntity, "TICKET_ASSIGNMENT_TARGET", err.Error())
	case errors.Is(err, tickets.ErrAssignmentInput):
		writeTicketInputError(w, err.Error())
	default:
		return false
	}
	return true
}

func publicAssignmentStaff(conn *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		user, ok := requireTicketAdmin(conn, w, r)
		if !ok {
			return
		}
		term := strings.TrimSpace(r.URL.Query().Get("q"))
		if utf8.RuneCountInString(term) > 50 {
			writeTicketInputError(w, "搜索词最多 50 字")
			return
		}
		const label = "COALESCE(NULLIF(TRIM(name), ''), NULLIF(TRIM(username), ''), id)"
		where := " FROM users WHERE id <> ? AND LOWER(TRIM(role)) = 'admin'"
		args := []any{user.ID}
		if term != "" {
			literal := strings.NewReplacer("/", "//", "%", "/%", "_", "/_").Replace(term)
			where += " AND LOWER(" + label + ") LIKE LOWER(?) ESCAPE '/'"
			args = append(args, "%"+literal+"%")
		}
		const limit = 25
		rows, err := conn.QueryContext(r.Context(), "SELECT id, "+label+where+
			" ORDER BY LOWER("+label+"), id LIMIT ?", append(args, limit+1)...)
		if err != nil {
			writeSessionError(w, 500, "TICKET_INTERNAL", "读取可接手客服失败")
			return
		}
		defer rows.Close()
		people := make([]tickets.AssignmentPerson, 0, limit)
		more := false
		for rows.Next() {
			if len(people) == limit {
				more = true
				break
			}
			var person tickets.AssignmentPerson
			if err := rows.Scan(&person.ID, &person.Name); err != nil {
				writeSessionError(w, 500, "TICKET_INTERNAL", "读取可接手客服失败")
				return
			}
			person.Name = tickets.CleanOperator(person.Name)
			people = append(people, person)
		}
		if rows.Err() != nil {
			writeSessionError(w, 500, "TICKET_INTERNAL", "读取可接手客服失败")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": people, "has_more": more})
	}
}
