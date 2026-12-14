package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"
)

const (
	maxEvidenceSources     = 20
	maxEvidenceSourceBytes = 128 << 10
	maxEvidenceExcerpt     = 500
	evidenceContextRunes   = 80
)

type savedEvidenceSource struct {
	ID         string          `json:"id"`
	Title      string          `json:"title"`
	Kind       string          `json:"kind"`
	EditionID  string          `json:"edition_id"`
	StepNumber json.RawMessage `json:"step_number"`
	Passage    json.RawMessage `json:"passage"`
}

type evidencePassage struct {
	Start          *int   `json:"start"`
	End            *int   `json:"end"`
	Digest         string `json:"digest"`
	DocumentDigest string `json:"document_digest"`
}

type answerEvidenceItem struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	Kind            string `json:"kind"`
	Status          string `json:"status"`
	Excerpt         string `json:"excerpt,omitempty"`
	Before          string `json:"before,omitempty"`
	After           string `json:"after,omitempty"`
	Line            int    `json:"line,omitempty"`
	Column          int    `json:"column,omitempty"`
	StepNumber      int    `json:"step_number,omitempty"`
	DocumentChanged bool   `json:"document_changed,omitempty"`
	Relocated       bool   `json:"relocated,omitempty"`
}

func (c publicChat) handleAnswerEvidence(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	query := r.URL.Query()
	messageID, sourceID := query.Get("message_id"), query.Get("source_id")
	notFound := func() {
		chatFailure(w, http.StatusNotFound, "引用证据不存在", nil)
	}
	if !validEvidenceID(messageID) || query.Has("source_id") && !validEvidenceID(sourceID) {
		notFound()
		return
	}
	user, err := resolveTicketUser(c.store.read, r)
	if errors.Is(err, sql.ErrNoRows) {
		notFound()
		return
	}
	if err != nil {
		chatFailure(w, http.StatusInternalServerError, "读取引用证据失败", err)
		return
	}
	var storedID, ownerID string
	var edition, rawSources sql.NullString
	err = c.store.read.QueryRowContext(r.Context(), `
		SELECT m.id, c.user_id, a.edition_id, a.sources
		FROM messages m
		JOIN conversations c ON c.id = m.conversation_id
		LEFT JOIN answer_context a ON a.message_id = m.id
		WHERE m.id = ? AND m.role = 'assistant' AND c.user_id = ?`, messageID, user.ID,
	).Scan(&storedID, &ownerID, &edition, &rawSources)
	if errors.Is(err, sql.ErrNoRows) {
		notFound()
		return
	}
	if err != nil {
		chatFailure(w, http.StatusInternalServerError, "读取引用证据失败", err)
		return
	}
	if storedID != messageID || ownerID != user.ID {
		notFound()
		return
	}

	sources := parseSavedEvidence(rawSources.String)
	items := make([]answerEvidenceItem, 0, len(sources))
	visibility, visibilityArgs := knowledgeSourceVisibility(user, edition.String)
	for _, source := range sources {
		if sourceID != "" && source.ID != sourceID {
			continue
		}
		item := answerEvidenceItem{
			ID: source.ID, Title: takeEvidenceRunes(source.Title, 255), Kind: takeEvidenceRunes(source.Kind, 255),
			Status: "unavailable",
		}
		var step int
		if json.Unmarshal(source.StepNumber, &step) == nil && step > 0 && step <= 9999 {
			item.StepNumber = step
		}
		var id, title, kind, content string
		if edition.String == "" || source.EditionID == "" || source.EditionID == edition.String {
			err = c.store.read.QueryRowContext(r.Context(),
				"SELECT id, title, kind, content FROM knowledge_docs WHERE id = ? AND "+visibility,
				append([]any{source.ID}, visibilityArgs...)...).Scan(&id, &title, &kind, &content)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				chatFailure(w, http.StatusInternalServerError, "读取引用证据失败", err)
				return
			}
		}
		if id == source.ID {
			if item.Title == "" {
				item.Title = title
			}
			if item.Kind == "" {
				item.Kind = kind
			}
			item.matchPassage(content, source.Passage)
		}
		if sourceID != "" {
			if item.Status == "unavailable" {
				notFound()
				return
			}
			response := struct {
				ID              string `json:"id"`
				Title           string `json:"title"`
				Kind            string `json:"kind"`
				Content         string `json:"content"`
				Line            int    `json:"line,omitempty"`
				Column          int    `json:"column,omitempty"`
				Excerpt         string `json:"excerpt,omitempty"`
				DocumentChanged bool   `json:"document_changed,omitempty"`
				Relocated       bool   `json:"relocated,omitempty"`
			}{
				ID: id, Title: title, Kind: kind, Content: content,
				Line: item.Line, Column: item.Column, Excerpt: item.Excerpt,
				DocumentChanged: item.DocumentChanged, Relocated: item.Relocated,
			}
			writeJSON(w, http.StatusOK, response)
			return
		}
		items = append(items, item)
	}
	if sourceID != "" {
		notFound()
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"message_id": messageID, "edition_id": edition.String, "items": items})
}

func validEvidenceID(id string) bool {
	return id != "" && utf8.ValidString(id) && utf8.RuneCountInString(id) <= 64
}

func parseSavedEvidence(raw string) []savedEvidenceSource {
	var sources []json.RawMessage
	if len(raw) > maxEvidenceSourceBytes || json.Unmarshal([]byte(raw), &sources) != nil {
		return nil
	}
	result := make([]savedEvidenceSource, 0, min(len(sources), maxEvidenceSources))
	seen := make(map[string]bool)
	for _, value := range sources {
		if len(result) == maxEvidenceSources {
			break
		}
		var source savedEvidenceSource
		if json.Unmarshal(value, &source) != nil || !validEvidenceID(source.ID) || seen[source.ID] {
			continue
		}
		seen[source.ID] = true
		result = append(result, source)
	}
	return result
}

func (item *answerEvidenceItem) matchPassage(content string, raw json.RawMessage) {
	item.Status = "legacy"
	var passage evidencePassage
	if json.Unmarshal(raw, &passage) != nil || passage.Start == nil || passage.End == nil ||
		!validEvidenceDigest(passage.Digest) || !validEvidenceDigest(passage.DocumentDigest) {
		return
	}
	start, end := *passage.Start, *passage.End
	if start < 0 || end <= start || end-start > maxEvidenceExcerpt*utf8.UTFMax {
		return
	}

	item.Status = "changed"
	excerpt := matchingEvidenceExcerpt(content, passage.Digest, start, end)
	documentChanged := evidenceDigest(content) != passage.DocumentDigest
	if excerpt == "" {
		if !documentChanged {
			return
		}
		var found bool
		start, end, found = relocateEvidencePassage(content, raw)
		if !found {
			return
		}
		excerpt = matchingEvidenceExcerpt(content, passage.Digest, start, end)
		if excerpt == "" {
			return
		}
		item.Relocated = true
	}

	item.Status, item.Excerpt = "matched", excerpt
	item.DocumentChanged = documentChanged
	prefix := content[:start]
	item.Line = strings.Count(prefix, "\n") + 1
	item.Column = utf8.RuneCountInString(prefix[strings.LastIndexByte(prefix, '\n')+1:]) + 1
	item.Before = takeEvidenceTail(prefix, evidenceContextRunes)
	item.After = takeEvidenceRunes(content[end:], evidenceContextRunes)
}

func matchingEvidenceExcerpt(content, digest string, start, end int) string {
	if start < 0 || end <= start || end > len(content) || end-start > maxEvidenceExcerpt*utf8.UTFMax {
		return ""
	}
	excerpt := content[start:end]
	if !utf8.ValidString(excerpt) || utf8.RuneCountInString(excerpt) > maxEvidenceExcerpt ||
		evidenceDigest(excerpt) != digest {
		return ""
	}
	return excerpt
}

func validEvidenceDigest(digest string) bool {
	return len(digest) == sha256.Size*2 && strings.IndexFunc(digest, func(ch rune) bool {
		return !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f')
	}) == -1
}

func evidenceDigest(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func takeEvidenceRunes(value string, count int) string {
	for offset := range value {
		if count == 0 {
			return value[:offset]
		}
		count--
	}
	return value
}

func takeEvidenceTail(value string, count int) string {
	start := len(value)
	for range count {
		if start == 0 {
			break
		}
		_, size := utf8.DecodeLastRuneInString(value[:start])
		start -= size
	}
	return value[start:]
}
