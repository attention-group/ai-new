package main

import (
	"aibusiness/internal/db"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"
)

var comparisonIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

var (
	errComparisonChanged     = errors.New("这次对照已使用其他问题或版本，请打开原记录")
	errComparisonScope       = errors.New("请选择同一产品下两个不同且可咨询的版本")
	errComparisonUnavailable = errors.New("该版本当前不可咨询，请核对购买记录")
)

type compareEdition struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Product   string `json:"product"`
	ProductID string `json:"product_id"`
}

type comparisonInput struct {
	ID       string `json:"id"`
	Question string `json:"question"`
	Left     string `json:"left"`
	Right    string `json:"right"`
}

type comparisonLane struct {
	Edition      string            `json:"edition"`
	Label        string            `json:"label"`
	Conversation string            `json:"conversation"`
	State        string            `json:"state"`
	RequestID    string            `json:"-"`
	Answer       *comparisonAnswer `json:"answer,omitempty"`
}

type comparisonAnswer struct {
	MessageID      string          `json:"message_id"`
	ConversationID string          `json:"conversation_id"`
	EditionID      string          `json:"edition_id"`
	Reply          string          `json:"reply"`
	Sources        json.RawMessage `json:"sources"`
	SuggestTicket  bool            `json:"suggest_ticket"`
}

type comparisonPair struct {
	ID       string         `json:"id"`
	Product  string         `json:"product"`
	Question string         `json:"question"`
	Left     comparisonLane `json:"left"`
	Right    comparisonLane `json:"right"`
	Created  float64        `json:"created_at"`
}

type comparisonQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func allowedComparisonEditions(ctx context.Context, conn comparisonQuery, user string) ([]compareEdition, error) {
	now := chatNow()
	rows, err := conn.QueryContext(ctx, `
  SELECT DISTINCT e.id, e.name, p.name, p.id
  FROM catalog_editions e JOIN catalog_products p ON p.id = e.product_id
  JOIN order_editions oe ON oe.edition_id = e.id JOIN orders o ON o.id = oe.order_id
  WHERE o.user_id = ? AND o.status = 'active' AND o.started_at <= ? AND o.expires_at > ?
  ORDER BY p.name, e.name, e.id`, user, now, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	editions := []compareEdition{}
	for rows.Next() {
		var item compareEdition
		if err := rows.Scan(&item.ID, &item.Name, &item.Product, &item.ProductID); err != nil {
			return nil, err
		}
		editions = append(editions, item)
	}
	return editions, rows.Err()
}

func findComparisonEdition(options []compareEdition, id string) (compareEdition, bool) {
	for _, item := range options {
		if item.ID == id {
			return item, true
		}
	}
	return compareEdition{}, false
}

const comparisonSelect = `
 SELECT id,question,product,left_edition,right_edition,left_label,right_label,
  left_request,right_request,COALESCE(left_conversation,''),COALESCE(right_conversation,''),created_at
 FROM chat_edition_comparisons WHERE user_id = ? AND id = ?`

func scanComparison(row *sql.Row) (comparisonPair, error) {
	var pair comparisonPair
	err := row.Scan(&pair.ID, &pair.Question, &pair.Product, &pair.Left.Edition, &pair.Right.Edition,
		&pair.Left.Label, &pair.Right.Label, &pair.Left.RequestID, &pair.Right.RequestID,
		&pair.Left.Conversation, &pair.Right.Conversation, &pair.Created)
	return pair, err
}

func (s chatStore) createComparison(ctx context.Context, user string, input comparisonInput) error {
	tx, err := db.BeginWrite(ctx, s.write)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	existing, err := scanComparison(tx.QueryRowContext(ctx, comparisonSelect, user, input.ID))
	if err == nil {
		if existing.Question != input.Question || existing.Left.Edition != input.Left || existing.Right.Edition != input.Right {
			return errComparisonChanged
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	options, err := allowedComparisonEditions(ctx, tx, user)
	if err != nil {
		return err
	}
	left, leftOK := findComparisonEdition(options, input.Left)
	right, rightOK := findComparisonEdition(options, input.Right)
	if !leftOK || !rightOK || left.ID == right.ID || left.ProductID != right.ProductID {
		return errComparisonScope
	}
	_, err = tx.ExecContext(ctx, `
  INSERT INTO chat_edition_comparisons
   (user_id,id,question,product,left_edition,right_edition,left_label,right_label,left_request,right_request,created_at)
  VALUES (?,?,?,?,?,?,?,?,?,?,?)`, user, input.ID, input.Question, left.Product, left.ID, right.ID, left.Name, right.Name,
		chatRecordID(), chatRecordID(), chatNow())
	if db.IsDuplicate(err) {
		return errComparisonChanged
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func readComparisonLane(ctx context.Context, tx *sql.Tx, user string, lane *comparisonLane, editions []compareEdition) error {
	_, allowed := findComparisonEdition(editions, lane.Edition)
	lane.State = "ready"
	if !allowed {
		lane.State = "unavailable"
	}
	if lane.Conversation == "" {
		return nil
	}
	var lease float64
	var replay []byte
	err := tx.QueryRowContext(ctx, `
  SELECT req.lease_until,req.response FROM chat_turn_requests req
  JOIN conversations c ON c.id=req.conversation_id
  WHERE req.user_id=? AND req.request_id=? AND c.user_id=? AND c.id=?`,
		user, lane.RequestID, user, lane.Conversation).Scan(&lease, &replay)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if replay == nil {
		if lease > chatNow() {
			lane.State = "running"
		}
		return nil
	}
	var answer comparisonAnswer
	if err := json.Unmarshal(replay, &answer); err != nil {
		return err
	}
	if answer.MessageID == "" || answer.ConversationID != lane.Conversation ||
		(answer.EditionID != "" && answer.EditionID != lane.Edition) {
		return errors.New("版本对照回答与原会话不匹配")
	}
	lane.State = "saved"
	lane.Answer = &answer
	return nil
}

func (s chatStore) readComparison(ctx context.Context, user, id string) (comparisonPair, error) {
	tx, err := s.write.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return comparisonPair{}, err
	}
	defer tx.Rollback()
	pair, err := scanComparison(tx.QueryRowContext(ctx, comparisonSelect, user, id))
	if err != nil {
		return comparisonPair{}, err
	}
	editions, err := allowedComparisonEditions(ctx, tx, user)
	if err != nil {
		return comparisonPair{}, err
	}
	for _, lane := range []*comparisonLane{&pair.Left, &pair.Right} {
		if err := readComparisonLane(ctx, tx, user, lane, editions); err != nil {
			return comparisonPair{}, err
		}
	}
	return pair, nil
}

// A retry reuses the conversation and request ID even if the original reply was lost.
func (s chatStore) reserveComparisonLane(ctx context.Context, user, id, side string) (comparisonPair, comparisonLane, error) {
	tx, err := db.BeginWrite(ctx, s.write)
	if err != nil {
		return comparisonPair{}, comparisonLane{}, err
	}
	defer tx.Rollback()
	pair, err := scanComparison(tx.QueryRowContext(ctx, db.LockRows(s.write, comparisonSelect), user, id))
	if err != nil {
		return pair, comparisonLane{}, err
	}
	lane, column := pair.Left, "left_conversation"
	if side == "right" {
		lane, column = pair.Right, "right_conversation"
	}
	editions, err := allowedComparisonEditions(ctx, tx, user)
	if err != nil {
		return pair, lane, err
	}
	if _, eligible := findComparisonEdition(editions, lane.Edition); !eligible {
		return pair, lane, errComparisonUnavailable
	}
	if lane.Conversation == "" {
		lane.Conversation, err = insertConversation(ctx, tx, user)
		if err != nil {
			return pair, lane, err
		}
		_, err = tx.ExecContext(ctx, "UPDATE chat_edition_comparisons SET "+column+" = ? WHERE user_id = ? AND id = ?", lane.Conversation, user, id)
		if err != nil {
			return pair, lane, err
		}
		title := []rune("【" + lane.Label + "】" + strings.Join(strings.Fields(pair.Question), " "))
		if _, err = tx.ExecContext(ctx, "UPDATE conversations SET title=? WHERE id=? AND user_id=?",
			string(title[:min(100, len(title))]), lane.Conversation, user); err != nil {
			return pair, lane, err
		}
	}
	return pair, lane, tx.Commit()
}

func comparisonFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		chatFailure(w, 404, "版本对照不存在", nil)
	case errors.Is(err, errComparisonChanged):
		chatFailure(w, 409, err.Error(), nil)
	case errors.Is(err, errComparisonScope), errors.Is(err, errComparisonUnavailable):
		chatFailure(w, 422, err.Error(), nil)
	default:
		chatFailure(w, 500, "读取版本对照失败，请重试", err)
	}
}

func (c publicChat) handleComparisonCreate(w http.ResponseWriter, r *http.Request) {
	user := c.historyUser(w, r)
	if user == "" {
		return
	}
	var input comparisonInput
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
	decoder.DisallowUnknownFields()
	var extra json.RawMessage
	if decoder.Decode(&input) != nil || decoder.Decode(&extra) != io.EOF || !comparisonIDPattern.MatchString(input.ID) ||
		len(input.Left) > 64 || len(input.Right) > 64 || input.Left == "" || input.Right == "" || input.Left == input.Right ||
		strings.TrimSpace(input.Question) == "" || utf8.RuneCountInString(input.Question) > 10000 {
		chatFailure(w, 422, "请填写有效的问题并选择两个不同的版本", nil)
		return
	}
	input.Question = strings.TrimSpace(input.Question)
	err := c.store.createComparison(r.Context(), user, input)
	if err != nil && !errors.Is(err, errComparisonChanged) {
		comparisonFailure(w, err)
		return
	}
	pair, readErr := c.store.readComparison(r.Context(), user, input.ID)
	if readErr != nil {
		comparisonFailure(w, readErr)
		return
	}
	if pair.Question != input.Question || pair.Left.Edition != input.Left || pair.Right.Edition != input.Right {
		comparisonFailure(w, errComparisonChanged)
		return
	}
	writeJSON(w, 200, pair)
}

func (c publicChat) handleComparisonRead(w http.ResponseWriter, r *http.Request) {
	user := c.historyUser(w, r)
	if user == "" {
		return
	}
	id := r.PathValue("comparison_id")
	if !comparisonIDPattern.MatchString(id) {
		comparisonFailure(w, sql.ErrNoRows)
		return
	}
	result, err := c.store.readComparison(r.Context(), user, id)
	if err != nil {
		comparisonFailure(w, err)
		return
	}
	writeJSON(w, 200, result)
}

func (c publicChat) handleComparisonAsk(w http.ResponseWriter, r *http.Request) {
	user := c.historyUser(w, r)
	if user == "" {
		return
	}
	id, side := r.PathValue("comparison_id"), r.PathValue("side")
	if !comparisonIDPattern.MatchString(id) || side != "left" && side != "right" {
		comparisonFailure(w, sql.ErrNoRows)
		return
	}
	if c.agentURL == nil || c.token == "" {
		chatFailure(w, http.StatusServiceUnavailable, "Agent 服务未配置", nil)
		return
	}
	pair, lane, err := c.store.reserveComparisonLane(r.Context(), user, id, side)
	if err != nil {
		comparisonFailure(w, err)
		return
	}
	c.respondToTurn(w, r, false, user, lane.RequestID, lane.Conversation, lane.Edition, pair.Question, true)
}
