package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

const forkTestSources = `[{"id":"manual","procedure_id":"export","step_number":2}]`

func forkStoreFixture(t *testing.T) (chatStore, *sql.DB) {
	t.Helper()
	conn, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "fork.db")+"?_txlock=immediate&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	forkTestExec(t, conn, answerSupportSchema+`
		CREATE TABLE users (id TEXT, username TEXT, role TEXT, name TEXT);
		CREATE TABLE sessions (token TEXT, user_id TEXT, username TEXT, expires_at REAL);
		CREATE TABLE conversations (id TEXT PRIMARY KEY, user_id TEXT, title TEXT, created_at REAL, updated_at REAL);
		CREATE TABLE messages (id TEXT PRIMARY KEY, conversation_id TEXT, role TEXT, content TEXT, at REAL);
		CREATE TABLE conversation_forks (
			user_id TEXT, request_id TEXT, conversation_id TEXT UNIQUE, origin_conversation_id TEXT,
			origin_message_id TEXT, edition_id TEXT, copied_turns INTEGER, context_truncated BOOLEAN, created_at REAL,
			PRIMARY KEY (user_id, request_id)
		);
		CREATE TABLE orders (id TEXT PRIMARY KEY, user_id TEXT, status TEXT, started_at REAL, expires_at REAL);
		CREATE TABLE order_editions (order_id TEXT PRIMARY KEY, edition_id TEXT);
		CREATE TABLE catalog_products (id TEXT PRIMARY KEY, name TEXT);
		CREATE TABLE catalog_editions (id TEXT PRIMARY KEY, product_id TEXT, name TEXT);
		INSERT INTO users VALUES ('u1', 'customer', 'customer', '客户'), ('u2', 'other', 'customer', '其他客户');
		INSERT INTO sessions VALUES ('legacy', 'u1', 'customer', unixepoch() + 3600),
			('other', 'u2', 'other', unixepoch() + 3600);
		INSERT INTO conversations VALUES ('origin', 'u1', '原会话', 1, 99),
			('second', 'u1', '另一个会话', 1, 99), ('foreign', 'u2', '其他客户会话', 1, 99);
		INSERT INTO orders VALUES ('order', 'u1', 'active', 0, unixepoch() + 3600),
			('other-order', 'u2', 'active', 0, unixepoch() + 3600);
		INSERT INTO order_editions VALUES ('order', 'pro'), ('other-order', 'pro');
		INSERT INTO catalog_products VALUES ('product', '产品');
		INSERT INTO catalog_editions VALUES ('pro', 'product', '专业版'), ('basic', 'product', '基础版');`)
	return chatStore{read: conn, write: conn}, conn
}

func forkTestExec(t *testing.T, conn *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func forkTestTurn(t *testing.T, conn *sql.DB, conversationID, answerID, edition, question, answer string, at float64) {
	t.Helper()
	questionID := answerID + "-question"
	forkTestExec(t, conn, `INSERT INTO messages VALUES (?, ?, 'user', ?, ?), (?, ?, 'assistant', ?, ?)`,
		questionID, conversationID, question, at-0.5, answerID, conversationID, answer, at)
	forkTestExec(t, conn, `INSERT INTO answer_context VALUES (?, ?, ?, '已排查', NULLIF(?, ''))`,
		answerID, questionID, forkTestSources, edition)
}

func TestForkStoreCopiesContiguousContext(t *testing.T) {
	store, conn := forkStoreFixture(t)
	forkTestTurn(t, conn, "origin", "old", "pro", "更早提问", "更早回答", 1)
	forkTestTurn(t, conn, "origin", "boundary", "basic", "基础版问题", "基础版答案", 2)
	forkTestTurn(t, conn, "origin", "prev", "pro", "之前提问", "之前回答", 3)
	forkTestTurn(t, conn, "origin", "a-anchor", "pro", "  导出\n记录  ", "锚点回答", 4)
	forkTestTurn(t, conn, "origin", "z-new", "pro", "稍后提问", "稍后回答", 4)
	forkTestTurn(t, conn, "origin", "latest", "pro", "更新提问", "更新回答", 5)
	forkTestTurn(t, conn, "foreign", "private", "pro", "私有提问", "私有回答", 6)
	forkTestExec(t, conn, `INSERT INTO answer_ratings VALUES ('a-anchor','helpful','','',4,4)`)
	ctx := context.Background()
	preview, err := store.forkPreview(ctx, "u1", "origin", "a-anchor")
	if err != nil || preview != (forkPreview{
		OriginConversationID: "origin", OriginTitle: "原会话", OriginMessageID: "a-anchor", EditionID: "pro",
		Question: "  导出\n记录  ", Answer: "锚点回答", CopiedTurns: 2, ContextTruncated: true, CanCreate: true,
	}) {
		t.Fatalf("preview = %+v, %v", preview, err)
	}

	details, created, err := store.createFork(ctx, "u1", "origin", "a-anchor", "request")
	if err != nil || !created || details.ID == "" || details.ID == "origin" ||
		details.Title != "分支 · 导出 记录" || details.EditionID != "pro" || details.OriginTitle != "原会话" ||
		details.OriginConversationID != "origin" || details.OriginMessageID != "a-anchor" || !details.OriginAvailable ||
		details.CopiedTurns != 2 || !details.ContextTruncated {
		t.Fatalf("create = %+v, %t, %v", details, created, err)
	}
	if read, err := store.readFork(ctx, "u1", details.ID); err != nil || read != details {
		t.Fatalf("read = %+v, %v", read, err)
	}
	if _, err := store.readFork(ctx, "u2", details.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign detail error = %v", err)
	}

	history, err := store.conversation(ctx, "u1", details.ID, 0, 100, false)
	if err != nil {
		t.Fatal(err)
	}
	messages := history["messages"].([]storedMessage)
	want := []chatMessage{
		{Role: "user", Content: "之前提问"}, {Role: "assistant", Content: "之前回答"},
		{Role: "user", Content: "  导出\n记录  "}, {Role: "assistant", Content: "锚点回答"},
	}
	if len(messages) != len(want) {
		t.Fatalf("copied messages = %+v", messages)
	}
	for i, message := range messages {
		if message.chatMessage != want[i] || (i > 0 && messages[i-1].At >= message.At) {
			t.Fatalf("message %d = %+v", i, message)
		}
		if message.Role == "assistant" &&
			(message.QuestionMessageID != messages[i-1].ID || string(message.Sources) != forkTestSources ||
				message.EditionID != "pro" || message.Feedback != nil) {
			t.Fatalf("copied answer context = %+v", message)
		}
	}
	var copied int
	err = conn.QueryRow(`
		SELECT COUNT(*) FROM messages m JOIN answer_context a ON a.message_id = m.id
		JOIN messages q ON q.id = a.question_message_id
		WHERE m.conversation_id = ? AND q.conversation_id = ? AND a.tried_step = '已排查'
		AND m.id NOT IN ('prev', 'a-anchor') AND q.id NOT IN ('prev-question', 'a-anchor-question')`, details.ID, details.ID).Scan(&copied)
	if err != nil || copied != 2 {
		t.Fatalf("new IDs and tried step = %d, %v", copied, err)
	}
	var originUpdated float64
	if err := conn.QueryRow(`SELECT updated_at FROM conversations WHERE id = 'origin'`).Scan(&originUpdated); err != nil || originUpdated != 99 {
		t.Fatalf("origin updated_at = %v, %v", originUpdated, err)
	}
}

func TestForkStoreChecksOwnershipAndEntitlement(t *testing.T) {
	store, conn := forkStoreFixture(t)
	forkTestTurn(t, conn, "origin", "old", "pro", "更早提问", "更早回答", 1)
	forkTestExec(t, conn, `INSERT INTO messages VALUES ('missing-context', 'origin', 'assistant', '旧回答', 2)`)
	forkTestTurn(t, conn, "origin", "valid", "pro", "正常提问", "正常回答", 3)
	forkTestTurn(t, conn, "origin", "legacy", "", "旧提问", "旧回答", 4)
	forkTestTurn(t, conn, "origin", "unpaired", "pro", "异常提问", "异常回答", 5)
	forkTestTurn(t, conn, "foreign", "private", "pro", "私有提问", "私有回答", 6)
	forkTestExec(t, conn, `UPDATE answer_context SET question_message_id = 'other-question' WHERE message_id = 'unpaired'`)
	forkTestExec(t, conn, `INSERT INTO messages VALUES ('other-question', 'foreign', 'user', '私有', 1)`)

	ctx := context.Background()
	for _, item := range []struct {
		user, origin, answer string
		want                 error
	}{
		{"u2", "origin", "valid", sql.ErrNoRows},
		{"u1", "foreign", "private", sql.ErrNoRows},
		{"u1", "origin", "private", sql.ErrNoRows},
		{"u1", "origin", "valid-question", sql.ErrNoRows},
		{"u1", "origin", "Valid", sql.ErrNoRows},
		{"u1", "origin", "legacy", errForkUnsupported},
		{"u1", "origin", "unpaired", errForkUnsupported},
	} {
		if _, err := store.forkPreview(ctx, item.user, item.origin, item.answer); !errors.Is(err, item.want) {
			t.Fatalf("preview %s/%s as %s: %v, want %v", item.origin, item.answer, item.user, err, item.want)
		}
		if _, _, err := store.createFork(ctx, item.user, item.origin, item.answer, "request"); !errors.Is(err, item.want) {
			t.Fatalf("create %s/%s as %s: %v, want %v", item.origin, item.answer, item.user, err, item.want)
		}
	}

	details, created, err := store.createFork(ctx, "u1", "origin", "valid", "request")
	if err != nil || !created {
		t.Fatalf("create = %+v, %t, %v", details, created, err)
	}
	forkTestExec(t, conn, `UPDATE orders SET expires_at = 1 WHERE id = 'order'`)
	preview, err := store.forkPreview(ctx, "u1", "origin", "valid")
	if err != nil || preview.CanCreate || preview.Answer != "正常回答" || preview.CopiedTurns != 1 || !preview.ContextTruncated {
		t.Fatalf("expired preview = %+v, %v", preview, err)
	}
	if _, _, err := store.createFork(ctx, "u1", "origin", "valid", "fresh"); !errors.Is(err, errForkEditionUnavailable) {
		t.Fatalf("expired create error = %v", err)
	}
	if replay, created, err := store.createFork(ctx, "u1", "origin", "valid", "request"); err != nil || created || replay != details {
		t.Fatalf("expired replay = %+v, %t, %v", replay, created, err)
	}
	forkTestExec(t, conn, `UPDATE conversations SET id = 'moved' WHERE id = 'origin'`)
	replay, created, err := store.createFork(ctx, "u1", "origin", "valid", "request")
	if err != nil || created || replay.ID != details.ID || replay.OriginAvailable || replay.OriginTitle != "" {
		t.Fatalf("missing origin replay = %+v, %t, %v", replay, created, err)
	}
}

func TestForkStoreCapsTurnsAndContent(t *testing.T) {
	store, conn := forkStoreFixture(t)
	ctx := context.Background()
	for i := range forkTurnLimit + 1 {
		forkTestTurn(t, conn, "origin", fmt.Sprintf("a%02d", i), "pro", fmt.Sprintf("question %d", i), "answer", float64(i+1))
	}
	preview, err := store.forkPreview(ctx, "u1", "origin", fmt.Sprintf("a%02d", forkTurnLimit))
	if err != nil || preview.CopiedTurns != forkTurnLimit || !preview.ContextTruncated {
		t.Fatalf("limited turns = %+v, %v", preview, err)
	}

	content := strings.Repeat("x", forkByteLimit/2)
	forkTestTurn(t, conn, "second", "big1", "pro", "question", content, 1)
	forkTestTurn(t, conn, "second", "big2", "pro", "question", content, 2)
	preview, err = store.forkPreview(ctx, "u1", "second", "big2")
	if err != nil || preview.CopiedTurns != 1 || !preview.ContextTruncated || preview.Answer != content {
		t.Fatalf("limited bytes = %d turns, %t truncated, %d bytes, %v",
			preview.CopiedTurns, preview.ContextTruncated, len(preview.Answer), err)
	}
	forkTestExec(t, conn, `UPDATE answer_context SET sources = ? WHERE message_id = 'big2'`, content)
	if _, err := store.forkPreview(ctx, "u1", "second", "big2"); !errors.Is(err, errForkUnsupported) {
		t.Fatalf("oversized anchor error = %v", err)
	}
}

func TestForkStoreSerializesRequestsAcrossOrigins(t *testing.T) {
	store, conn := forkStoreFixture(t)
	forkTestTurn(t, conn, "origin", "a1", "pro", "question", "answer", 1)
	forkTestTurn(t, conn, "second", "a2", "pro", "question", "answer", 1)
	ctx := context.Background()
	type result struct {
		details forkDetails
		created bool
		err     error
	}
	start := make(chan struct{})
	results := make(chan result, 6)
	var tasks sync.WaitGroup
	for i := range cap(results) {
		origin, answer := "origin", "a1"
		if i%2 == 1 {
			origin, answer = "second", "a2"
		}
		tasks.Go(func() {
			<-start
			details, created, err := store.createFork(ctx, "u1", origin, answer, "same")
			results <- result{details, created, err}
		})
	}
	close(start)
	tasks.Wait()
	close(results)
	var branch string
	var creations, replays, conflicts int
	for result := range results {
		switch {
		case errors.Is(result.err, errForkRequestConflict):
			conflicts++
		case result.err != nil:
			t.Fatal(result.err)
		default:
			if branch != "" && branch != result.details.ID {
				t.Fatalf("replayed branch %s, expected %s", result.details.ID, branch)
			}
			branch = result.details.ID
			if result.created {
				creations++
			} else {
				replays++
			}
		}
	}
	if creations != 1 || replays != 2 || conflicts != 3 {
		t.Fatalf("creations %d, replays %d, conflicts %d", creations, replays, conflicts)
	}
}

func TestForkStoreListsBranchesWithStablePagination(t *testing.T) {
	store, conn := forkStoreFixture(t)
	forkTestTurn(t, conn, "origin", "a1", "pro", "question", "answer", 1)
	forkTestTurn(t, conn, "origin", "a2", "pro", "other question", "other answer", 2)
	ctx := context.Background()
	branchIDs := make([]string, 0, forkPageLimit+2)
	for i := range forkPageLimit + 2 {
		branch, created, err := store.createFork(ctx, "u1", "origin", "a1", fmt.Sprintf("request-%d", i))
		if err != nil || !created {
			t.Fatalf("seed fork %d = %+v, %t, %v", i, branch, created, err)
		}
		branchIDs = append(branchIDs, branch.ID)
	}
	if _, _, err := store.createFork(ctx, "u1", "origin", "a2", "other-request"); err != nil {
		t.Fatal(err)
	}
	forkTestExec(t, conn, `UPDATE conversation_forks SET created_at = 1234.5678`)
	forkTestExec(t, conn, `UPDATE orders SET expires_at = 1 WHERE id = 'order'`)
	sort.Sort(sort.Reverse(sort.StringSlice(branchIDs)))

	first, err := store.listForks(ctx, "u1", "origin", "a1", "")
	if err != nil || len(first.Items) != forkPageLimit || first.NextCursor == "" {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	second, err := store.listForks(ctx, "u1", "origin", "a1", first.NextCursor)
	if err != nil || len(second.Items) != 2 || second.NextCursor != "" {
		t.Fatalf("second page = %+v, %v", second, err)
	}
	for i, branch := range append(first.Items, second.Items...) {
		if branch.ID != branchIDs[i] || branch.OriginMessageID != "a1" || !branch.OriginAvailable || branch.CreatedAt != 1234.5678 {
			t.Fatalf("branch %d = %+v, expected ID %s", i, branch, branchIDs[i])
		}
	}
	if _, err := store.listForks(ctx, "u2", "origin", "a1", first.NextCursor); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign list error = %v", err)
	}
	if _, err := store.listForks(ctx, "u1", "origin", "a1", "invalid"); !errors.Is(err, errForkCursor) {
		t.Fatalf("bad cursor error = %v", err)
	}
}

func TestForkStoreRollsBackPartialCopy(t *testing.T) {
	store, conn := forkStoreFixture(t)
	forkTestTurn(t, conn, "origin", "a1", "pro", "question", "answer", 1)
	forkTestExec(t, conn, `
		CREATE TRIGGER reject_fork BEFORE INSERT ON conversation_forks
		BEGIN SELECT RAISE(ABORT, 'cannot persist fork'); END;`)
	if _, _, err := store.createFork(context.Background(), "u1", "origin", "a1", "request"); err == nil {
		t.Fatal("expected transactional create failure")
	}
	var conversations, messages, contexts int
	err := conn.QueryRow(`SELECT (SELECT COUNT(*) FROM conversations),
		(SELECT COUNT(*) FROM messages), (SELECT COUNT(*) FROM answer_context)`).Scan(&conversations, &messages, &contexts)
	if err != nil || conversations != 3 || messages != 2 || contexts != 1 {
		t.Fatalf("rollback left %d conversations, %d messages, %d contexts: %v", conversations, messages, contexts, err)
	}
}
