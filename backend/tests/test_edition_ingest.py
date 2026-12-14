import pytest

from backend import database
from backend.models import Conversation, KnowledgeDoc, Message, Order, Ticket
from backend.models.answer_feedback import AnswerContext, ChatHandoff
from backend.services import ingest, knowledge, product_access
from backend.tests.test_api_contracts import _headers, api_client


@pytest.fixture
def editions(api_client, monkeypatch):
    headers = _headers(api_client)
    catalog = "/api/admin/product-catalog"
    monkeypatch.delenv("DEEPSEEK_API_KEY", raising=False)
    monkeypatch.setenv("RETRIEVAL_MODE", "keyword")
    assert api_client.post(catalog + "/products", headers=headers, json={"id": "csv", "name": "CSV 工具"}).status_code == 201
    for edition, name in (("csv-basic", "基础版"), ("csv-pro", "专业版")):
        assert api_client.post(catalog + "/editions", headers=headers,
                               json={"id": edition, "product_id": "csv", "name": name}).status_code == 201
    with database.SessionLocal() as db, db.begin():
        db.add(Order(id="O-review", user_id="u-customer", product_tier="pro", status="active",
                     started_at=1, expires_at=4102444800))
        db.add(Ticket(id="T-edition", dedup_key="edition", user_id="u-customer", user_name="客户",
                      description="CSV 导出", status="resolved", created_at=100, replies=[]))
    response = api_client.put(catalog + "/order", headers=headers,
                              json={"order_id": "O-review", "edition_id": "csv-pro"})
    assert response.status_code == 200
    return api_client, headers


@pytest.mark.parametrize("file", [False, True])
def test_upload_preview_dedup_and_customer_visibility(editions, file):
    client, headers = editions
    path = "/api/knowledge/ingest" + ("/file" if file else "")
    title, body = "CSV export", "Enable export permissions for CSV."
    data = {"content": body.encode()} if file else {"json": {"title": title, "content": body, "edition_ids": ["csv-pro"]}}
    params = {"filename": "csv.md", "title": title, "edition_ids": ["csv-pro"]} if file else {}
    for edition, matched in (("csv-pro", True), ("csv-basic", False)):
        preview = client.post(path + "/preview", headers=headers, **data,
                              params={**params, "edition_id": edition, "q": "CSV export"})
        assert preview.status_code == 200, preview.text
        assert preview.json()["matched"] == matched
        assert "reply" not in preview.json()
    with database.SessionLocal() as db:
        assert db.query(KnowledgeDoc).count() == 0
    saved = client.post(path, headers=headers, params=params, **data)
    assert saved.status_code == 200, saved.text
    doc_id = saved.json()["knowledge_id"]
    assert [item["id"] for item in product_access.answer("u-customer", "CSV export", "").sources] == [doc_id]
    assert product_access.answer("u-customer", "CSV export", "csv-basic").sources == []
    duplicate = client.post(path, headers=headers, params=params, **data)
    assert duplicate.status_code == 200 and not duplicate.json()["created"]
    conflict_params = {**params, "edition_ids": ["csv-basic"]} if file else params
    conflict_data = data if file else {"json": {**data["json"], "edition_ids": ["csv-basic"]}}
    assert client.post(path, headers=headers, params=conflict_params, **conflict_data).status_code == 409


def test_draft_preview_and_publish_follow_same_edition_scope(editions):
    client, headers = editions
    root = "/api/knowledge/support/drafts"
    draft = client.post(root, headers=headers, json={"ticket_id": "T-edition"}).json()["draft"]
    assert draft["edition_ids"] == []
    path = root + "/" + draft["id"]
    edit = client.put(path, headers=headers, json={
        "title": "CSV export", "content": "Enable CSV export permission.", "source": "User manual",
        "revision": draft["revision"], "edition_ids": ["csv-pro"],
    })
    assert edit.status_code == 200, edit.text
    revision = edit.json()["draft"]["revision"]
    for edition, matched in (("csv-pro", True), ("csv-basic", False)):
        verify = client.post(path + "/verify", headers=headers, json={
            "edition_id": edition, "query": "CSV export", "revision": revision,
        })
        assert verify.status_code == 200 and verify.json()["matched"] == matched
    assert not product_access.answer("u-customer", "CSV export", "").sources
    published = client.post(path + "/publish", headers=headers, json={"revision": revision})
    assert published.status_code == 200, published.text
    assert [item["id"] for item in product_access.answer("u-customer", "CSV export", "").sources] == [draft["id"]]


def test_draft_starts_with_the_linked_answer_edition_and_preserves_reviewed_edits(editions):
    client, headers = editions
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id="review-conv", user_id="u-customer", created_at=1, updated_at=5))
        db.flush()
        for message_id, role, at in (("origin-q", "user", 1), ("origin-a", "assistant", 2),
                                     ("latest-q", "user", 3), ("latest-a", "assistant", 4)):
            db.add(Message(id=message_id, conversation_id="review-conv", role=role, content="CSV export", at=at))
        db.flush()
        db.add_all([
            AnswerContext(message_id="origin-a", question_message_id="origin-q", sources="[]", tried_step="", edition_id="csv-pro"),
            AnswerContext(message_id="latest-a", question_message_id="latest-q", sources="[]", tried_step="", edition_id="csv-basic"),
            ChatHandoff(conversation_id="review-conv", request_key="original", message_id="origin-a", ticket_id="T-edition", created_at=5),
        ])
    root = "/api/knowledge/support/drafts"
    result = client.post(root, headers=headers, json={"ticket_id": "T-edition"})
    assert result.status_code == 200
    draft = result.json()["draft"]
    assert draft["status"] == "draft" and draft["edition_ids"] == ["csv-pro"]
    assert draft["title"] == draft["content"] == draft["source"] == ""
    edited = client.put(root + "/" + draft["id"], headers=headers, json={
        "title": "CSV export", "content": "Confirm the export format.", "source": "Manual",
        "revision": draft["revision"], "edition_ids": ["csv-basic"],
    })
    assert edited.status_code == 200
    again = client.post(root, headers=headers, json={"ticket_id": "T-edition"})
    assert again.json()["draft"] == edited.json()["draft"]


def test_revised_solution_replaces_the_published_answer_only_after_ingest(editions, monkeypatch):
    client, headers = editions
    root = "/api/knowledge/support/drafts"
    cache_values = {}
    monkeypatch.setattr(knowledge.cache, "enabled", lambda: True)
    monkeypatch.setattr(knowledge.cache, "get", cache_values.get)
    monkeypatch.setattr(knowledge.cache, "set", lambda key, value, **kwargs: cache_values.update({key: value}))
    monkeypatch.setattr(knowledge.cache, "incr", lambda key: None)

    def request(method, path, data, status=200):
        response = client.request(method, path, headers=headers, json=data)
        assert response.status_code == status, response.text
        return response.json()

    def answer(expected_id, expected_text):
        reply = product_access.answer("u-customer", "CSV export", "")
        assert [source["id"] for source in reply.sources] == [expected_id]
        assert expected_text in reply.reply

    draft = request("POST", root, {"ticket_id": "T-edition"})["draft"]
    path = root + "/" + draft["id"]
    fields = {"title": "CSV export", "source": "Export manual", "edition_ids": ["csv-pro"]}
    draft = request("PUT", path, {**fields, "content": "Use the legacy export panel.", "revision": draft["revision"]})["draft"]
    published = request("POST", path + "/publish", {"revision": draft["revision"]})["draft"]
    old_id = published["knowledge_id"]
    answer(old_id, "legacy export panel")
    transition = {"revision": published["revision"]}
    assert client.post(path + "/revise", headers=_headers(client, "customer"), json=transition).status_code == 403
    revision = request("POST", path + "/revise", transition)["draft"]
    assert revision["status"] == "draft" and revision["knowledge_id"] == old_id
    assert revision["ticket_id"] == published["ticket_id"] and revision["edition_ids"] == ["csv-pro"]
    assert request("POST", path + "/revise", transition)["draft"] == revision
    corrected = request("PUT", path, {
        **fields, "content": "Use the supported export wizard.", "revision": revision["revision"],
    })["draft"]
    assignment = "/api/admin/product-catalog/knowledge"
    request("PUT", assignment, {"knowledge_id": old_id, "edition_ids": ["csv-basic"]}, 409)
    request("POST", path + "/publish", transition, 409)
    request("POST", path + "/withdraw", transition, 409)
    for edition, expected in (("csv-pro", True), ("csv-basic", False), (None, True)):
        verify = request("POST", path + "/verify", {
            "query": "CSV export", "revision": corrected["revision"], "edition_id": edition,
        })
        assert verify["preview"] and verify["matched"] is expected
        assert old_id not in [item["id"] for item in verify["items"]]
        candidate_id = verify["knowledge_id"]
        assert candidate_id != old_id and knowledge.get_knowledge(candidate_id) is None
    answer(old_id, "legacy export panel")

    original_ingest = ingest.ingest

    def interrupt_after_storage(**kwargs):
        assert original_ingest(**kwargs).knowledge_id == candidate_id
        answer(old_id, "legacy export panel")
        assert knowledge.get_knowledge(candidate_id) is None
        raise RuntimeError("interrupted before replacing published knowledge")

    publish = {"revision": corrected["revision"]}
    with monkeypatch.context() as interrupted:
        interrupted.setattr(ingest, "ingest", interrupt_after_storage)
        with pytest.raises(RuntimeError, match="interrupted before replacing"):
            request("POST", path + "/publish", publish)
    assert request("GET", path, None)["draft"]["status"] == "publishing"
    request("PUT", assignment, {"knowledge_id": candidate_id, "edition_ids": ["csv-basic"]}, 409)
    answer(old_id, "legacy export panel")
    assert [item["id"] for item in knowledge.search_for_chat("CSV export")] == [old_id]
    revised = request("POST", path + "/publish", publish)["draft"]
    assert revised["knowledge_id"] == candidate_id
    assert request("POST", path + "/publish", publish)["draft"] == revised
    answer(candidate_id, "supported export wizard")
    assert [item["id"] for item in knowledge.search_for_chat("CSV export")] == [candidate_id]
    assert knowledge.get_knowledge(old_id) is None
    request("PUT", assignment, {"knowledge_id": old_id, "edition_ids": ["csv-pro"]}, 409)
    with database.SessionLocal() as db:
        assert "legacy export panel" in db.get(KnowledgeDoc, old_id).content
    request("PUT", assignment, {"knowledge_id": candidate_id, "edition_ids": ["csv-pro"]})
    latest = request("GET", path, None)["draft"]
    assert latest["revision"] == revised["revision"] + 1 and latest["edition_ids"] == ["csv-pro"]

    withdrawn = request("POST", path + "/withdraw", {"revision": latest["revision"]})["draft"]
    reopened = request("POST", path + "/revise", {"revision": withdrawn["revision"]})["draft"]
    assert reopened["knowledge_id"] is None and reopened["status"] == "draft"
    assert not product_access.answer("u-customer", "CSV export", "").sources
    assert knowledge.get_knowledge(candidate_id) is None


def test_recovery_keeps_the_original_editions(editions, monkeypatch):
    client, headers = editions
    with monkeypatch.context() as interrupted:
        def fail(*_):
            raise RuntimeError("Interrupted before chunking")
        interrupted.setattr(ingest, "_count_chunks", fail)
        with pytest.raises(RuntimeError, match="Interrupted"):
            ingest.ingest(title="CSV recovery", content="CSV export recovery step.", edition_ids=["csv-pro"])
    fingerprint = ingest.pending_ingests()[0]["fingerprint"]
    with pytest.raises(ingest.EditionConflict):
        ingest.ingest(title="CSV recovery", content="CSV export recovery step.", edition_ids=["csv-basic"])
    response = client.post("/api/knowledge/ingest/recover/" + fingerprint, headers=headers)
    assert response.status_code == 200, response.text
    assert product_access.answer("u-customer", "CSV export", "").sources[0]["id"] == response.json()["knowledge_id"]


def test_draft_preview_shows_the_same_passage_as_the_customer_after_publication(editions):
    client, headers = editions
    root = "/api/knowledge/support/drafts"
    draft = client.post(root, headers=headers, json={"ticket_id": "T-edition"}).json()["draft"]
    path = f"{root}/{draft['id']}"
    saved = client.put(path, headers=headers, json={
        "title": "CSV 导出故障", "source": "测试手册", "revision": draft["revision"], "edition_ids": ["csv-pro"],
        "content": "# 背景\n" + "常规产品介绍。" * 110 + "\n\n## 报错 E751\n检查目录权限，然后重新导出。",
    })
    assert saved.status_code == 200, saved.text
    revision = saved.json()["draft"]["revision"]
    question = "CSV 导出报错 E751"

    def preview(query, edition="csv-pro"):
        response = client.post(path + "/verify", headers=headers, json={
            "revision": revision, "query": query, "edition_id": edition,
        })
        assert response.status_code == 200, response.text
        return response.json()

    result = preview(question)
    assert result["matched"] and "检查目录权限" in result["reply"]
    assert "常规产品介绍" not in result["reply"]
    assert not result["suggest_ticket"]
    assert not product_access.answer("u-customer", question, "csv-pro").sources

    other = preview(question, "csv-basic")
    assert not other["matched"] and other["suggest_ticket"]
    assert "检查目录权限" not in other["reply"]
    follow_up = preview("第二步怎么做")
    assert not follow_up["matched"] and follow_up["reply"] == product_access.answer("u-customer", "第二步怎么做", "csv-pro").reply

    published = client.post(path + "/publish", headers=headers, json={"revision": revision})
    assert published.status_code == 200, published.text
    live = product_access.answer("u-customer", question, "csv-pro")
    assert live.reply == result["reply"] and live.suggest_ticket == result["suggest_ticket"]
    assert [source["id"] for source in live.sources] == [item["id"] for item in result["items"]]
