package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Referencing a version requires an active purchase even when the same
// document is also available in some other purchased edition.
const consultationEditionOrder = `
	SELECT 1 FROM order_editions oe JOIN orders o ON o.id = oe.order_id
	WHERE oe.edition_id = ? AND o.user_id = ? AND o.status = 'active'
	  AND o.started_at <= ? AND o.expires_at > ?`

const consultationMembership = " FROM knowledge_docs WHERE " + visibleKnowledge + `
	AND EXISTS (SELECT 1 FROM knowledge_editions k WHERE k.knowledge_id = knowledge_docs.id AND k.edition_id = ?)
	AND EXISTS (` + consultationEditionOrder + ")"

type consultationFilter struct {
	edition, query, kind string
	offset, limit        int
}

func consultationSearchFilter(r *http.Request) (consultationFilter, bool) {
	q := r.URL.Query()
	offset, limit, valid := knowledgePage(r, 15)
	filter := consultationFilter{
		edition: q.Get("edition_id"), query: strings.TrimSpace(q.Get("q")), kind: q.Get("kind"),
		offset: offset, limit: limit,
	}
	valid = valid && catalogIDPattern.MatchString(filter.edition) && limit <= 30 && utf8.RuneCountInString(filter.query) <= 100
	if filter.kind != "" && filter.kind != "manual" && filter.kind != "faq" && filter.kind != "rule" {
		valid = false
	}
	return filter, valid
}

func consultationOrderArgs(edition, userID string, now float64) []any {
	return []any{edition, userID, now, now}
}

func canConsultEdition(ctx context.Context, conn *sql.DB, args []any) (bool, error) {
	var allowed bool
	err := conn.QueryRowContext(ctx, "SELECT EXISTS ("+consultationEditionOrder+")", args...).Scan(&allowed)
	return allowed, err
}

func publicConsultationLibrary(conn *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		user, ok := requireTicketUser(conn, w, r)
		if !ok {
			return
		}
		filter, ok := consultationSearchFilter(r)
		if !ok {
			chatFailure(w, http.StatusUnprocessableEntity, "版本或搜索条件不合法", nil)
			return
		}
		order := consultationOrderArgs(filter.edition, user.ID, chatNow())
		allowed, err := canConsultEdition(r.Context(), conn, order)
		if err != nil {
			knowledgeFailure(w, err)
			return
		}
		if !allowed {
			chatFailure(w, http.StatusForbidden, "当前账号没有该版本的有效服务授权", nil)
			return
		}
		items, total, err := consultationSearch(r.Context(), conn, filter, order)
		if err != nil {
			knowledgeFailure(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"edition_id": filter.edition, "items": items, "total": total, "offset": filter.offset,
		})
	}
}

func consultationSearch(ctx context.Context, conn *sql.DB, filter consultationFilter, order []any) ([]map[string]any, int, error) {
	scope := consultationMembership
	args := append([]any{filter.edition}, order...)
	if filter.kind != "" {
		scope += " AND kind = ?"
		args = append(args, filter.kind)
	}
	columns := "id, title, kind, '', 'title'"
	sort := "LOWER(title), id"
	if filter.query != "" {
		columns = `id, title, kind,
			SUBSTR(content, CASE WHEN body_position > 45 THEN body_position - 45 ELSE 1 END, 180),
			CASE WHEN title_position > 0 THEN 'title' ELSE 'body' END`
		scope = ` FROM (
			SELECT id, title, kind, content, INSTR(LOWER(title), LOWER(?)) AS title_position,
			       INSTR(LOWER(content), LOWER(?)) AS body_position` + scope +
			") AS matching_documents WHERE title_position > 0 OR body_position > 0"
		sort = "CASE WHEN title_position > 0 THEN 0 ELSE 1 END, " + sort
		args = append([]any{filter.query, filter.query}, args...)
	}
	return queryKnowledgePage(ctx, conn, columns, scope, sort, args, filter.offset, filter.limit, true,
		func(rows *sql.Rows) (map[string]any, error) {
			var id, title, kind, excerpt, field string
			if err := rows.Scan(&id, &title, &kind, &excerpt, &field); err != nil {
				return nil, err
			}
			return map[string]any{"id": id, "title": title, "kind": kind, "excerpt": excerpt, "matched_in": field}, nil
		}, nil)
}

func publicConsultationSource(conn *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		user, ok := requireTicketUser(conn, w, r)
		if !ok {
			return
		}
		edition, sourceID := r.URL.Query().Get("edition_id"), r.PathValue("source_id")
		if !catalogIDPattern.MatchString(edition) || !validConsultationSourceID(sourceID) {
			chatFailure(w, http.StatusUnprocessableEntity, "版本或资料编号不合法", nil)
			return
		}
		args := append([]any{edition}, consultationOrderArgs(edition, user.ID, chatNow())...)
		var title, kind, content string
		err := conn.QueryRowContext(r.Context(), "SELECT title, kind, content"+consultationMembership+" AND id = ?",
			append(args, sourceID)...).Scan(&title, &kind, &content)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			chatFailure(w, http.StatusNotFound, "该资料已下架或此版本不可访问", nil)
		case err != nil:
			knowledgeFailure(w, err)
		default:
			sections, limited := consultationOutline(content)
			writeJSON(w, http.StatusOK, map[string]any{
				"id": sourceID, "edition_id": edition, "title": title, "kind": kind, "content": content,
				"revision": consultationSourceRevision(title, content),
				"sections": sections, "sections_limited": limited,
			})
		}
	}
}

func validConsultationSourceID(id string) bool {
	return len(id) > 0 && len(id) <= 64 && strings.TrimSpace(id) == id
}

func consultationSourceRevision(title, content string) string {
	hash := sha256.Sum256([]byte(strconv.Itoa(len(title)) + ":" + title + content))
	return hex.EncodeToString(hash[:])
}
