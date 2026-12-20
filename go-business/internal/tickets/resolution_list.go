package tickets

import "aibusiness/internal/db"

func (r *Repository) resolutionQueue(where, state string) string {
	statuses := "'open','in_progress','transferred_human'"
	activity := "COALESCE(outcome.reply_at, proposal.reply_at, candidates.created_at)"
	match := "COALESCE(outcome.confirmed, 0) = 0 AND (candidates.status <> 'in_progress' OR outcome.id IS NOT NULL)"
	if state == resolutionPending {
		statuses = "'in_progress','resolved'"
		activity = "COALESCE(proposal.reply_at, candidates.created_at)"
		match = "outcome.id IS NULL"
	}

	objects := `SELECT candidates.id, CAST(reply.key AS INTEGER) + 1 AS reply_position,
		CASE WHEN reply.type = 'object' THEN reply.value ELSE '{}' END AS reply_json
		FROM resolution_candidates candidates JOIN json_each(CASE WHEN json_valid(candidates.replies) THEN
			CASE WHEN json_type(candidates.replies) = 'array' THEN candidates.replies ELSE '[]' END ELSE '[]' END) reply
			ON reply.type = 'object'`
	fields := `json_extract(reply_json, '$.kind') AS kind, json_extract(reply_json, '$.source') AS source,
		CASE WHEN json_type(reply_json, '$.resolution_id') = 'text' THEN json_extract(reply_json, '$.resolution_id') END AS resolution_id,
		json_extract(reply_json, '$.decision') AS decision, json_type(reply_json, '$.reopen') = 'true' AS did_reopen,
		CASE WHEN json_type(reply_json, '$.at') IN ('integer', 'real') THEN json_extract(reply_json, '$.at') END AS reply_at`
	if db.IsMySQL(r.db) {
		objects = `SELECT candidates.id, reply.reply_position, reply.reply_json FROM resolution_candidates candidates
			JOIN JSON_TABLE(CASE WHEN JSON_TYPE(candidates.replies) = 'ARRAY' THEN candidates.replies ELSE JSON_ARRAY() END,
				'$[*]' COLUMNS (reply_position FOR ORDINALITY, reply_json JSON PATH '$')) reply ON JSON_TYPE(reply.reply_json) = 'OBJECT'`
		fields = `CAST(JSON_UNQUOTE(JSON_EXTRACT(reply_json, '$.kind')) AS BINARY) AS kind,
			CAST(JSON_UNQUOTE(JSON_EXTRACT(reply_json, '$.source')) AS BINARY) AS source,
			CASE WHEN JSON_TYPE(JSON_EXTRACT(reply_json, '$.resolution_id')) = 'STRING'
				THEN CAST(JSON_UNQUOTE(JSON_EXTRACT(reply_json, '$.resolution_id')) AS BINARY) END AS resolution_id,
			CAST(JSON_UNQUOTE(JSON_EXTRACT(reply_json, '$.decision')) AS BINARY) AS decision,
			JSON_TYPE(JSON_EXTRACT(reply_json, '$.reopen')) = 'BOOLEAN'
				AND JSON_UNQUOTE(JSON_EXTRACT(reply_json, '$.reopen')) = 'true' AS did_reopen,
			CASE WHEN JSON_TYPE(JSON_EXTRACT(reply_json, '$.at')) IN ('INTEGER', 'DOUBLE', 'DECIMAL')
				THEN CAST(JSON_UNQUOTE(JSON_EXTRACT(reply_json, '$.at')) AS DOUBLE) END AS reply_at`
	}

	// Match latestResolution: the last proposal starts a new decision window and its
	// first effective customer decision wins. Legacy reopen replies are decisions too.
	return `resolution_candidates AS (SELECT * FROM tickets` + where + ` AND status IN (` + statuses + `)),
		resolution_objects AS (` + objects + `),
		resolution_entries AS (SELECT id, reply_position, ` + fields + ` FROM resolution_objects),
		resolution_proposals AS (SELECT id, resolution_id, reply_at, reply_position,
			ROW_NUMBER() OVER (PARTITION BY id ORDER BY reply_position DESC) AS proposal_rank
			FROM resolution_entries WHERE source = 'human' AND kind = '` + resolutionProposalKind + `' AND resolution_id <> ''),
		resolution_events AS (SELECT entry.id, entry.reply_at, entry.reply_position, entry.did_reopen,
			COALESCE(entry.kind = '` + resolutionDecisionKind + `' AND entry.resolution_id = proposal.resolution_id
				AND entry.decision = 'confirm', 0) AS confirmed
			FROM resolution_proposals proposal JOIN resolution_entries entry
				ON entry.id = proposal.id AND entry.reply_position > proposal.reply_position
			WHERE proposal.proposal_rank = 1 AND entry.source = 'customer'),
		resolution_outcomes AS (SELECT id, reply_at, confirmed,
			ROW_NUMBER() OVER (PARTITION BY id ORDER BY reply_position ASC) AS outcome_rank
			FROM resolution_events WHERE confirmed = 1 OR did_reopen = 1),
		resolution_queue AS (SELECT candidates.*, ` + activity + ` AS resolution_activity_at
			FROM resolution_candidates candidates
			JOIN resolution_proposals proposal ON proposal.id = candidates.id AND proposal.proposal_rank = 1
			LEFT JOIN resolution_outcomes outcome ON outcome.id = candidates.id AND outcome.outcome_rank = 1
			WHERE ` + match + `)`
}
