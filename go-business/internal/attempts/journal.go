package attempts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"aibusiness/internal/db"
)

const MaxEntries = 15

var (
	ErrInvalid = errors.New("invalid troubleshooting journal")
	ErrChanged = errors.New("troubleshooting journal changed")
)

type Attempt struct {
	ID      string `json:"id"`
	Action  string `json:"action"`
	Outcome string `json:"outcome"`
	Note    string `json:"note"`
}

type Journal struct {
	Revision int       `json:"revision"`
	Entries  []Attempt `json:"entries"`
}

type Share struct {
	Revision int      `json:"revision"`
	EntryIDs []string `json:"entry_ids"`
}

type queryRow interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func outcomeLabel(outcome string) string {
	switch outcome {
	case "failed":
		return "问题仍在"
	case "blocked":
		return "无法执行"
	case "worked":
		return "已奏效"
	default:
		return ""
	}
}

func validID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func clean(journal Journal) (Journal, error) {
	if journal.Revision < 0 || journal.Entries == nil || len(journal.Entries) > MaxEntries {
		return Journal{}, ErrInvalid
	}
	entries := slices.Clone(journal.Entries)
	seen := make(map[string]struct{}, len(entries))
	for i, entry := range entries {
		entry.Action = strings.TrimSpace(entry.Action)
		entry.Note = strings.TrimSpace(entry.Note)
		_, duplicate := seen[entry.ID]
		if duplicate || !validID(entry.ID) || outcomeLabel(entry.Outcome) == "" ||
			entry.Action == "" || utf8.RuneCountInString(entry.Action) > 140 ||
			utf8.RuneCountInString(entry.Note) > 500 {
			return Journal{}, ErrInvalid
		}
		seen[entry.ID] = struct{}{}
		entries[i] = entry
	}
	journal.Entries = entries
	return journal, nil
}

const ownedAnswer = `
	FROM conversations c JOIN messages m ON m.conversation_id = c.id`

const answerOwner = " WHERE c.user_id = ? AND c.id = ? AND m.id = ? AND m.role = 'assistant'"

func Read(ctx context.Context, conn *sql.DB, userID, conversationID, messageID string) (Journal, error) {
	// Resolve access and read the journal in one query so a missing answer is
	// distinct from an owned answer whose journal is still empty.
	var revision sql.NullInt64
	var payload sql.NullString
	err := conn.QueryRowContext(ctx, "SELECT j.revision, j.entries"+ownedAnswer+
		" LEFT JOIN troubleshooting_journals j ON j.message_id = m.id"+answerOwner,
		userID, conversationID, messageID).Scan(&revision, &payload)
	if err != nil {
		return Journal{}, err
	}
	return decode(revision, payload)
}

func decode(revision sql.NullInt64, payload sql.NullString) (Journal, error) {
	journal := Journal{Revision: int(revision.Int64), Entries: []Attempt{}}
	if payload.Valid {
		if err := json.Unmarshal([]byte(payload.String), &journal.Entries); err != nil {
			return Journal{}, err
		}
	}
	return journal, nil
}

func readJournal(ctx context.Context, conn queryRow, messageID string) (Journal, error) {
	var revision sql.NullInt64
	var payload sql.NullString
	err := conn.QueryRowContext(ctx, "SELECT revision, entries FROM troubleshooting_journals WHERE message_id = ?", messageID).
		Scan(&revision, &payload)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Journal{}, err
	}
	return decode(revision, payload)
}

func Save(ctx context.Context, conn *sql.DB, userID, conversationID, messageID string, requested Journal) (Journal, error) {
	requested, err := clean(requested)
	if err != nil {
		return Journal{}, err
	}
	tx, err := db.BeginWrite(ctx, conn)
	if err != nil {
		return Journal{}, err
	}
	defer tx.Rollback()
	var ownedConversation string
	err = tx.QueryRowContext(ctx, db.LockRows(conn, "SELECT c.id"+ownedAnswer+answerOwner),
		userID, conversationID, messageID).Scan(&ownedConversation)
	if err != nil {
		return Journal{}, err
	}
	current, err := readJournal(ctx, tx, messageID)
	if err != nil {
		return Journal{}, err
	}
	if slices.Equal(current.Entries, requested.Entries) {
		// Resend after a response was lost without advancing the saved revision.
		return current, tx.Commit()
	}
	if current.Revision != requested.Revision {
		return Journal{}, ErrChanged
	}

	payload, err := json.Marshal(requested.Entries)
	if err != nil {
		return Journal{}, err
	}
	requested.Revision++
	updatedAt := float64(time.Now().UnixNano()) / 1e9
	if current.Revision == 0 {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO troubleshooting_journals (message_id, revision, entries, entry_count, updated_at)
			VALUES (?, ?, ?, ?, ?)`, messageID, requested.Revision, string(payload), len(requested.Entries), updatedAt)
	} else {
		_, err = tx.ExecContext(ctx, `
			UPDATE troubleshooting_journals SET revision = ?, entries = ?, entry_count = ?, updated_at = ? WHERE message_id = ?`,
			requested.Revision, string(payload), len(requested.Entries), updatedAt, messageID)
	}
	if err != nil {
		return Journal{}, err
	}
	return requested, tx.Commit()
}

// Snapshot runs under the same conversation lock as Save. The caller already
// resolved an owned assistant message, so the reviewed revision is the only
// version that can be copied into the ticket.
func Snapshot(ctx context.Context, tx *sql.Tx, messageID string, share Share) ([]Attempt, error) {
	if messageID == "" || share.Revision <= 0 || len(share.EntryIDs) == 0 || len(share.EntryIDs) > MaxEntries {
		return nil, ErrInvalid
	}
	selected := make(map[string]struct{}, len(share.EntryIDs))
	for _, id := range share.EntryIDs {
		_, duplicate := selected[id]
		if !validID(id) || duplicate {
			return nil, ErrInvalid
		}
		selected[id] = struct{}{}
	}
	journal, err := readJournal(ctx, tx, messageID)
	if err != nil {
		return nil, err
	}
	if share.Revision != journal.Revision {
		return nil, ErrChanged
	}
	result := make([]Attempt, 0, len(selected))
	for _, entry := range journal.Entries {
		if _, ok := selected[entry.ID]; ok {
			result = append(result, entry)
		}
	}
	if len(result) != len(selected) {
		return nil, ErrInvalid
	}
	return result, nil
}

func Evidence(entries []Attempt) string {
	var blocks []string
	for _, entry := range entries {
		detail := "操作：" + entry.Action + "\n结果：" + outcomeLabel(entry.Outcome)
		if entry.Note != "" {
			detail += "\n备注：" + entry.Note
		}
		blocks = append(blocks, detail)
	}
	return strings.Join(blocks, "\n\n")
}
