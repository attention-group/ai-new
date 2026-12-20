import pytest

from backend import database
from backend.models import Conversation, Message, Ticket
from backend.models.answer_feedback import AnswerContext, AnswerRating, ChatHandoff
from backend.services import ingest, knowledge
from backend.tests.test_api_contracts import api_client, _headers


ROOT = "/api/knowledge/support"


@pytest.fixture()
def review(api_client):
    with database.SessionLocal() as db:
        for ticket_id, status in (("T-review", "resolved"), ("T-open", "open")):
            db.add(Ticket(
                id=ticket_id, dedup_key=ticket_id, user_id="u-customer",
                user_name="Customer Example", description="private@example.test",
                status=status, created_at=100, replies=[{"content": "private reply"}],
            ))
        db.commit()
    return api_client, _headers(api_client)


def _request(review, method, path, expected=200, **kwargs):
    client, headers = review
    result = client.request(method, ROOT + path, headers=headers, **kwargs)
    assert result.status_code == expected, result.text
    return result.json()


def _draft(review):
    result = _request(review, "POST", "/drafts", json={"ticket_id": "T-review"})["draft"]
    return result["id"], result["revision"]


def _edit(review, draft_id, revision):
    return _request(review, "PUT", f"/drafts/{draft_id}", json={
        "title": "CSV export permissions", "content": "Enable export permissions for CSV.",
        "source": "Export manual v2", "revision": revision,
    })["draft"]


def test_admin_only_and_only_resolved_tickets_create_drafts(review):
    client, _ = review
    for headers in ({}, _headers(client, "customer")):
        assert client.get(ROOT + "/feedback", headers=headers).status_code == 403
        assert client.post(ROOT + "/drafts", headers=headers, json={}).status_code == 403
    _request(review, "POST", "/drafts", expected=409, json={"ticket_id": "T-open"})
    draft_id, revision = _draft(review)
    assert _draft(review) == (draft_id, revision)
    data = _request(review, "GET", "/drafts")
    assert data["total"] == 1
    assert "private" not in str(data)
    assert _request(review, "GET", "/feedback")["metrics"]["feedback_rate"] is None


def test_confirmed_closed_ticket_can_create_a_draft(review):
    proposal = {"kind": "resolution_proposal", "source": "human", "resolution_id": "proposal-1"}
    confirmed = {"kind": "resolution_decision", "source": "customer", "decision": "confirm",
                 "resolution_id": "proposal-1"}
    with database.SessionLocal() as db:
        for ticket_id, replies in (
            ("T-confirmed", [proposal, confirmed]),
            ("T-canceled", [proposal]),
            ("T-reopened", [proposal, confirmed, {"source": "customer", "reopen": True}]),
        ):
            db.add(Ticket(id=ticket_id, dedup_key=ticket_id, user_id="u-customer", user_name="Customer",
                          description="Private details", status="closed", created_at=100, replies=replies))
        db.commit()
    result = _request(review, "POST", "/drafts", json={"ticket_id": "T-confirmed"})["draft"]
    assert result["ticket_id"] == "T-confirmed" and not result["content"]
    for ticket_id in ("T-canceled", "T-reopened"):
        _request(review, "POST", "/drafts", expected=409, json={"ticket_id": ticket_id})


def test_publication_preview_and_withdrawal_use_real_search(review, monkeypatch):
    cache_values = {}
    monkeypatch.setenv("RETRIEVAL_MODE", "keyword")
    monkeypatch.setattr(knowledge.cache, "enabled", lambda: True)
    monkeypatch.setattr(knowledge.cache, "get", cache_values.get)
    monkeypatch.setattr(knowledge.cache, "set", lambda key, value, **kwargs: cache_values.update({key: value}))
    monkeypatch.setattr(knowledge.cache, "incr", lambda key: cache_values.update({key: str(int(cache_values.get(key, "0")) + 1)}))
    draft_id, revision = _draft(review)
    path = f"/drafts/{draft_id}"
    _request(review, "POST", path + "/publish", expected=422, json={"revision": revision})
    current = _edit(review, draft_id, revision)
    _request(review, "POST", path + "/publish", expected=409, json={"revision": revision})
    assert knowledge.search_for_chat("CSV export") == []
    preflight = _request(review, "POST", path + "/verify", json={"query": "CSV export"})
    assert preflight["matched"] and preflight["preview"]
    payload = {"revision": current["revision"]}
    published = _request(review, "POST", path + "/publish", json=payload)["draft"]
    assert _request(review, "POST", path + "/publish", json=payload)["draft"] == published
    assert published["status"] == "published"
    doc_id = published["knowledge_id"]
    assert knowledge.search_for_chat("CSV export")[0]["id"] == doc_id
    doc = knowledge.get_knowledge(doc_id)
    assert "Export manual v2" in doc["content"] and "private" not in doc["content"]
    assert knowledge.search_for_chat("CSV export")[0]["id"] == doc_id  # warm cache
    monkeypatch.setattr(knowledge.cache, "incr", lambda key: None)  # cache invalidation unavailable
    withdrawn = _request(review, "POST", path + "/withdraw", json={"revision": published["revision"]})["draft"]
    assert withdrawn["status"] == "withdrawn" and withdrawn["knowledge_id"] == doc_id
    assert knowledge.get_knowledge(doc_id) is None
    assert knowledge.search_for_chat("CSV export") == []
    assert not _request(review, "POST", path + "/verify", json={"query": "CSV export"})["matched"]


def test_publication_refreshes_a_cached_result_when_redis_version_write_fails(review, monkeypatch):
    cache_values = {}
    monkeypatch.setenv("RETRIEVAL_MODE", "keyword")
    monkeypatch.setattr(knowledge.cache, "enabled", lambda: True)
    monkeypatch.setattr(knowledge.cache, "get", cache_values.get)
    monkeypatch.setattr(knowledge.cache, "set", lambda key, value, **kwargs: cache_values.update({key: value}))
    monkeypatch.setattr(knowledge.cache, "incr", lambda key: None)
    original = ingest.ingest(title="CSV legacy", content="Export the sample.").knowledge_id
    assert [doc["id"] for doc in knowledge.search_for_chat("CSV export")] == [original]
    draft_id, revision = _draft(review)
    edited = _edit(review, draft_id, revision)
    published = _request(review, "POST", f"/drafts/{draft_id}/publish",
                         json={"revision": edited["revision"]})["draft"]
    hits = {doc["id"] for doc in knowledge.search_for_chat("CSV export")}
    assert hits == {original, published["knowledge_id"]}


def test_failed_publication_can_retry_without_exposing_review_early(review, monkeypatch):
    draft_id, revision = _draft(review)
    draft = _edit(review, draft_id, revision)
    path = f"/drafts/{draft_id}"
    payload = {"revision": draft["revision"]}
    original = ingest.ingest

    def fail_after_ingest(**kwargs):
        original(**kwargs)
        raise RuntimeError("interrupted after ingest")

    monkeypatch.setattr(ingest, "ingest", fail_after_ingest)
    with pytest.raises(RuntimeError, match="interrupted after ingest"):
        _request(review, "POST", path + "/publish", json=payload)
    staged = _request(review, "GET", "/drafts")["items"][0]
    assert staged["status"] == "publishing" and staged["knowledge_id"] is None
    assert knowledge.search_for_chat("CSV export") == []
    monkeypatch.setattr(ingest, "ingest", original)
    assert _request(review, "POST", path + "/publish", json=payload)["draft"]["status"] == "published"


def test_feedback_metrics_use_signed_in_answers_and_actual_first_reply(review):
    with database.SessionLocal() as db:
        db.add(Conversation(id="c", user_id="u-customer", created_at=1, updated_at=4))
        db.add(Conversation(id="a", user_id="anonymous", created_at=1, updated_at=2))
        for message_id, conversation_id, role, content, at in (
            ("q", "c", "user", "CSV export?", 1),
            ("r1", "c", "assistant", "Old advice", 2),
            ("r2", "c", "assistant", "New advice", 3),
            ("r3", "c", "assistant", "No rating", 4),
            ("ra", "a", "assistant", "Anonymous answer", 2),
        ):
            db.add(Message(id=message_id, conversation_id=conversation_id, role=role, content=content, at=at))
        db.add_all([
            AnswerRating(message_id="r1", action="unhelpful", reason="outdated", comment="Does not work", created_at=3, updated_at=4),
            AnswerRating(message_id="r2", action="helpful", reason="", comment="", created_at=4, updated_at=5),
            AnswerContext(message_id="r1", question_message_id="q", sources='[{"id":"k-1"}]', tried_step=""),
            ChatHandoff(conversation_id="c", request_key="r1", message_id="r1", ticket_id="T-review", created_at=102),
        ])
        db.get(Ticket, "T-review").replies = [
            {"replier": "agent1", "at": 100},
            {"replier": "system", "at": 103, "kind": "transfer"},
            {"replier": "客户", "at": 104, "source": "customer"},
            {"replier": "agent1", "at": 109},
            {"replier": "agent1", "at": 110},
        ]
        db.commit()
    result = _request(review, "GET", "/feedback", params={"action": "unhelpful", "limit": 1})
    assert result["total"] == 1
    assert result["items"][0] == {
        "message_id": "r1", "conversation_id": "c", "action": "unhelpful",
        "reason": "outdated", "comment": "Does not work", "updated_at": 4,
        "question": "CSV export?", "reply": "Old advice", "sources": [{"id": "k-1"}],
        "ticket_id": "T-review",
    }
    assert result["metrics"] == {
        "eligible_answers": 3, "rated_answers": 2, "helpful_answers": 1, "unhelpful_answers": 1,
        "feedback_rate": 2 / 3, "satisfaction_rate": 1 / 2, "handoffs": 1,
        "handoffs_with_first_reply": 1, "average_first_reply_seconds": 7,
    }

def test_admin_can_reconcile_a_single_draft_by_id(review):
    client, _ = review
    draft_id, revision = _draft(review)
    path = f"/drafts/{draft_id}"
    latest = _edit(review, draft_id, revision)
    assert _request(review, "GET", path)["draft"] == latest
    _request(review, "GET", "/drafts/unknown", expected=404)
    assert client.get(ROOT + path, headers=_headers(client, "customer")).status_code == 403
def test_verification_rejects_an_outdated_draft_revision(review):
    draft_id, revision = _draft(review)
    current = _edit(review, draft_id, revision)
    path = f"/drafts/{draft_id}/verify"
    result = _request(review, "POST", path, expected=409, json={"query": "CSV export", "revision": revision})
    assert "版本" in result["detail"]
    result = _request(review, "POST", path, json={"query": "CSV export", "revision": current["revision"]})
    assert result["matched"] and result["preview"]

def test_verification_discards_results_if_draft_changes_during_search(review, monkeypatch):
    draft_id, revision = _draft(review)
    current = _edit(review, draft_id, revision)
    search = knowledge.preview_candidate

    def search_and_edit(query, candidate, *, replaces=None):
        hits = search(query, candidate, replaces=replaces)
        _edit(review, draft_id, current["revision"])
        return hits

    monkeypatch.setattr(knowledge, "preview_candidate", search_and_edit)
    result = _request(review, "POST", f"/drafts/{draft_id}/verify", expected=409,
                      json={"query": "CSV export", "revision": current["revision"]})
    assert "版本" in result["detail"]
