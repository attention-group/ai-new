import json
from hashlib import sha256

import pytest
from fastapi import FastAPI
from fastapi.testclient import TestClient
from sqlalchemy import create_engine
from sqlalchemy.orm import sessionmaker

from backend import database
from backend.api.agent_internal import agent_router
from backend.models import Conversation, KnowledgeDoc, Message, Order
from backend.models.answer_feedback import AnswerContext
from backend.models.product_access import catalog_editions, catalog_products, knowledge_editions, order_editions
from backend.services import knowledge, product_access


@pytest.fixture
def scoped_stack(monkeypatch, tmp_path):
    engine = create_engine(f"sqlite:///{tmp_path / 'scope.db'}")
    database.Base.metadata.create_all(engine)
    monkeypatch.setattr(database, "SessionLocal", sessionmaker(bind=engine))
    monkeypatch.setattr(product_access.time, "time", lambda: 100)
    monkeypatch.setenv("AGENT_INTERNAL_TOKEN", "test-scope")
    monkeypatch.delenv("DEEPSEEK_API_KEY", raising=False)
    monkeypatch.setenv("RETRIEVAL_MODE", "keyword")
    monkeypatch.setattr(knowledge.go_client, "search", lambda *args: None)
    with database.SessionLocal() as db, db.begin():
        db.execute(catalog_products.insert(), [{"id": "app-a", "name": "绘图软件"}, {"id": "app-b", "name": "报表软件"}])
        db.execute(catalog_editions.insert(), [
            {"id": "a-pro", "product_id": "app-a", "name": "专业版"},
            {"id": "a-basic", "product_id": "app-a", "name": "基础版"},
            {"id": "b-pro", "product_id": "app-b", "name": "专业版"},
        ])
        for id, user, edition, ends in (
            ("a", "buyer", "a-pro", 120), ("b", "buyer", "a-basic", 100),
            ("c", "other", "b-pro", 120), ("d", "multi", "a-pro", 120), ("e", "multi", "b-pro", 120),
        ):
            db.add(Order(id=id, user_id=user, product_tier="pro", status="active", started_at=1, expires_at=ends))
            db.flush()
            db.execute(order_editions.insert().values(order_id=id, edition_id=edition))
        for id, edition in (("allowed", "a-pro"), ("basic-private", "a-basic"), ("other-private", "b-pro"), ("unmapped", None)):
            content = "导出步骤 " + id
            if id == "allowed":
                content += (
                    "\n" + "操作背景。" * 150 + "\n1. 打开导出面板\n"
                    "2. 在角色设置中启用导出权限\n3. 重新启动导出任务"
                )
            db.add(KnowledgeDoc(id=id, title="导出排查", kind="manual", keywords=["导出"], content=content))
            db.flush()
            if edition:
                db.execute(knowledge_editions.insert().values(knowledge_id=id, edition_id=edition))
    app = FastAPI()
    app.include_router(agent_router)
    with TestClient(app, headers={"X-Agent-Token": "test-scope"}) as client:
        yield client
    engine.dispose()


@pytest.mark.parametrize("path", ["reply", "stream"])
def test_scoped_chat_exposes_only_owned_version(scoped_stack, path):
    def ask(message, edition="", user="buyer"):
        result = scoped_stack.post(f"/internal/agent/scoped/{path}", json={
            "message": message, "user_id": user, "edition_id": edition,
        })
        assert result.status_code == 200
        if path == "reply":
            return result.json()
        done = next(frame for frame in result.text.split("\n\n") if frame.startswith("event: done\n"))
        return json.loads(done.split("\ndata: ", 1)[1])

    permitted = ask("导出失败")
    assert [entry["id"] for entry in permitted["sources"]] == ["allowed"]
    assert "导出步骤 allowed" in permitted["reply"]
    assert ask("报表软件怎么导出")["sources"] == []
    assert ask("基础版怎么导出")["sources"] == []
    assert ask("导出", "b-pro")["sources"] == []
    assert ask("导出", "a-basic")["sources"] == []
    assert ask("导出", user="new-customer")["sources"] == []
    assert "选择" in ask("导出", user="multi")["reply"]
    assert [entry["id"] for entry in ask("导出", "b-pro", "multi")["sources"]] == ["other-private"]


def test_scoped_retrieval_falls_back_when_embedding_is_down(scoped_stack, monkeypatch):
    class UnavailableEmbedding:
        def embed(self, _query):
            raise ConnectionError("test outage")

    monkeypatch.setattr(knowledge, "configured_embedding", UnavailableEmbedding)
    result = scoped_stack.post("/internal/agent/scoped/reply", json={"message": "导出失败", "user_id": "buyer"}).json()
    assert result["retrieval_mode"] == "keyword"
    assert [entry["id"] for entry in result["sources"]] == ["allowed"]


def _ask_scoped(client, path, message, *, user="buyer", edition="", conversation=""):
    response = client.post(f"/internal/agent/scoped/{path}", json={
        "message": message, "user_id": user, "edition_id": edition, "conversation_id": conversation,
    })
    assert response.status_code == 200, response.text
    if path == "reply":
        return response.json()
    frames = dict(frame.split("\ndata: ", 1) for frame in response.text.strip().split("\n\n"))
    done = json.loads(frames["event: done"])
    assert json.loads(frames["event: retrieval"])["sources"] == done["sources"]
    return done


def _expected_passage(content, excerpt, *, after=""):
    raw, quoted = content.encode(), excerpt.encode()
    start = raw.index(quoted, len(after.encode()))
    end = start + len(quoted)
    probe = sum((byte + 1) * 257 ** index for index, byte in enumerate(reversed(quoted[:24]))) % 2 ** 64
    expected = {
        "start": start, "end": end, "digest": sha256(quoted).hexdigest(),
        "document_digest": sha256(raw).hexdigest(), "prefix_probe": f"{probe:016x}",
    }
    for side, context in (("before", raw[max(0, start - 128):start]), ("after", raw[end:end + 128])):
        if context:
            expected[f"{side}_bytes"] = len(context)
            expected[f"{side}_digest"] = sha256(context).hexdigest()
    return expected


def _assert_passage(answer, content, excerpt, *, after=""):
    assert excerpt in answer["reply"]
    assert answer["sources"][0]["passage"] == _expected_passage(content, excerpt, after=after)


def _remember_turn(db, conversation, at, question, edition, source):
    question_id, answer_id = f"{conversation}-{at}-q", f"{conversation}-{at}-a"
    db.add_all([
        Message(id=question_id, conversation_id=conversation, role="user", content=question, at=at),
        Message(id=answer_id, conversation_id=conversation, role="assistant", content="历史回答内容", at=at + 1),
    ])
    db.flush()
    source_items = [source] if isinstance(source, str) else source or []
    db.add(AnswerContext(
        message_id=answer_id, question_message_id=question_id, edition_id=edition,
        sources=json.dumps([item if isinstance(item, dict) else {"id": item} for item in source_items]), tried_step="",
    ))


@pytest.mark.parametrize("path", ["reply", "stream"])
def test_follow_up_retrieves_again_using_grounded_context_in_owned_conversation(scoped_stack, path):
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id="buyer-session", user_id="buyer", created_at=1, updated_at=10))
        _remember_turn(db, "buyer-session", 2, "导出失败", "a-pro", "allowed")
        _remember_turn(db, "buyer-session", 8, "还是不行", "a-pro", "allowed")

    result = _ask_scoped(scoped_stack, path, "第二步怎么做？", conversation="buyer-session")
    assert result["edition_id"] == "a-pro"
    assert [item["id"] for item in result["sources"]] == ["allowed"]
    assert result["trace"][0]["stage"] == "contextual_scoped_retrieval"
    assert "历史回答内容" not in result["reply"]
    assert "在角色设置中启用导出权限" in result["reply"]
    assert "打开导出面板" not in result["reply"]
    assert "重新启动导出任务" not in result["reply"]

    missing = _ask_scoped(scoped_stack, path, "第九步怎么做", conversation="buyer-session")
    assert not missing["sources"]
    assert missing["trace"][0]["reason"] == "requested_step_not_found"

    independent = _ask_scoped(scoped_stack, path, "打印时黑屏", conversation="buyer-session")
    assert not independent["sources"]
    assert independent["trace"][0]["reason"] == "no_evidence"

    handoff = _ask_scoped(scoped_stack, path, "转人工", conversation="buyer-session")
    assert handoff["suggest_ticket"] and not handoff["sources"]
    assert handoff["trace"][0]["reason"] == "handoff_requested"


@pytest.mark.parametrize("path", ["reply", "stream"])
def test_follow_up_context_stops_at_edition_and_legacy_boundaries(scoped_stack, path):
    with database.SessionLocal() as db, db.begin():
        db.add_all([
            Conversation(id="switched", user_id="multi", created_at=1, updated_at=10),
            Conversation(id="legacy", user_id="multi", created_at=1, updated_at=10),
            Conversation(id="empty-session", user_id="multi", created_at=1, updated_at=1),
            Conversation(id="private-session", user_id="multi", created_at=1, updated_at=10),
        ])
        _remember_turn(db, "private-session", 2, "导出失败", "a-pro", "allowed")
        for conversation, newer_edition in (("switched", "b-pro"), ("legacy", None)):
            _remember_turn(db, conversation, 2, "导出失败", "a-pro", "allowed")
            _remember_turn(db, conversation, 8, "别的排查", newer_edition, "other-private")

    for conversation in ("switched", "legacy", "", "empty-session"):
        result = _ask_scoped(scoped_stack, path, "还是不行", user="multi", edition="a-pro", conversation=conversation)
        assert not result["sources"]
        assert result["edition_id"] == "a-pro"
        assert result["trace"][0]["reason"] == "needs_follow_up_context"
        assert result["suggest_ticket"] and "已尝试" in result["reply"]

    other_owner = _ask_scoped(scoped_stack, path, "然后呢", user="buyer", edition="a-pro", conversation="private-session")
    assert not other_owner["sources"]
    assert other_owner["trace"][0]["reason"] == "needs_follow_up_context"


def test_follow_up_rechecks_entitlement_and_corpus(scoped_stack, monkeypatch):
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id="buyer-session", user_id="buyer", created_at=1, updated_at=10))
        _remember_turn(db, "buyer-session", 2, "导出失败", "a-pro", "allowed")
        db.execute(knowledge_editions.delete().where(knowledge_editions.c.knowledge_id == "allowed"))

    no_current_document = _ask_scoped(scoped_stack, "reply", "第二步怎么做", conversation="buyer-session")
    assert not no_current_document["sources"]
    assert no_current_document["trace"][0]["reason"] == "requested_step_not_found"

    monkeypatch.setattr(product_access.time, "time", lambda: 120)
    expired = _ask_scoped(scoped_stack, "reply", "然后呢", conversation="buyer-session")
    assert not expired["sources"]
    assert not expired["edition_id"]
    assert expired["trace"][0]["reason"] == "no_entitlement"


def test_follow_up_does_not_return_to_an_older_topic_after_an_unanswered_new_question(scoped_stack):
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id="buyer-session", user_id="buyer", created_at=1, updated_at=10))
        _remember_turn(db, "buyer-session", 2, "导出失败", "a-pro", "allowed")
        _remember_turn(db, "buyer-session", 8, "打印时黑屏", "a-pro", None)

    result = _ask_scoped(scoped_stack, "reply", "还是不行", conversation="buyer-session")
    assert not result["sources"]
    assert result["trace"][0]["reason"] == "needs_follow_up_context"


@pytest.mark.parametrize("path", ["reply", "stream"])
def test_unresolved_follow_up_only_returns_unseen_sources_then_offers_handoff(scoped_stack, path):
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id="buyer-session", user_id="buyer", created_at=1, updated_at=10))
        _remember_turn(db, "buyer-session", 2, "导出失败", "a-pro", "allowed")
        db.add(KnowledgeDoc(id="alternate", title="导出重试", kind="faq", keywords=["导出"], content="请重设导出任务"))
        db.flush()
        db.execute(knowledge_editions.insert().values(knowledge_id="alternate", edition_id="a-pro"))

    alternative = _ask_scoped(scoped_stack, path, "还是不行", conversation="buyer-session")
    assert alternative["edition_id"] == "a-pro"
    assert [item["id"] for item in alternative["sources"]] == ["alternate"]
    assert "请重设导出任务" in alternative["reply"]
    with database.SessionLocal() as db, db.begin():
        _remember_turn(db, "buyer-session", 4, "还是不行", "a-pro", "alternate")

    exhausted = _ask_scoped(scoped_stack, path, "还是报错 E123", conversation="buyer-session")
    assert not exhausted["sources"] and exhausted["suggest_ticket"]
    assert exhausted["trace"][0]["reason"] == "no_new_evidence"
    assert "报错" in exhausted["reply"] and "已尝试" in exhausted["reply"]


@pytest.mark.parametrize("path", ["reply", "stream"])
def test_retry_can_use_an_unseen_procedure_for_the_same_error_in_the_same_manual(scoped_stack, path):
    session = "buyer-session"
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id=session, user_id="buyer", created_at=1, updated_at=10))
        content = (
            "## E201 导出到本地目录\n1. 核对本地目录的写入权限。\n\n"
            "## E201 导出到网络目录\n1. 检查网络共享的连接状态。\n2. 重新连接网络共享。\n\n"
            "## E201 导出概览\n请参考检查表。\n### E202 重置\n1. 清空全部数据。\n\n"
            "## E201 备份恢复\n1. 清除恢复队列。\n\n"
            "## E201 导出本地补充\n1. 核对本地目录的写入权限。\n" + "操作说明。" * 120
            + "\n2. 重新运行任务。\n\n"
            "## E201 导出到云目录\n" + "部署限制。" * 120 + "\n1. 检查连接。\n\n"
            "## E202 导出\n1. 清空所有导出任务。"
        )
        db.get(KnowledgeDoc, "allowed").content = content

    question = "导出报错 E201 怎么处理"
    first = _ask_scoped(scoped_stack, path, question, conversation=session)
    assert "核对本地目录" in first["reply"]
    assert "检查网络共享" not in first["reply"]
    with database.SessionLocal() as db, db.begin():
        _remember_turn(db, session, 2, question, "a-pro", first["sources"])

    retry = _ask_scoped(scoped_stack, path, "还是不行", conversation=session)
    assert [source["id"] for source in retry["sources"]] == ["allowed"]
    assert "检查网络共享" in retry["reply"]
    assert "核对本地目录" not in retry["reply"] and "清空所有导出任务" not in retry["reply"]
    assert not retry["suggest_ticket"]
    _assert_passage(retry, content, "## E201 导出到网络目录\n1. 检查网络共享的连接状态。\n2. 重新连接网络共享。")
    with database.SessionLocal() as db, db.begin():
        _remember_turn(db, session, 4, "还是不行", "a-pro", retry["sources"])

    next_step = _ask_scoped(scoped_stack, path, "第二步怎么做", conversation=session)
    assert "重新连接网络共享" in next_step["reply"]
    assert next_step["sources"][0]["procedure_id"] == retry["sources"][0]["procedure_id"]
    _assert_passage(next_step, content, "2. 重新连接网络共享。")

    exhausted = _ask_scoped(scoped_stack, path, "还是不行", conversation=session)
    assert not exhausted["sources"] and exhausted["suggest_ticket"]
    assert exhausted["trace"][0]["reason"] == "no_new_evidence"


def test_same_error_retry_preserves_a_format_explicitly_named_by_the_customer(scoped_stack):
    session = "buyer-session"
    question = "CSV export error code E201"
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id=session, user_id="buyer", created_at=1, updated_at=10))
        db.get(KnowledgeDoc, "allowed").content = (
            "## E201 export\n1. Check export permissions.\n\n"
            "## E201 PDF export\n1. Delete the PDF cache."
        )
    first = _ask_scoped(scoped_stack, "reply", question, conversation=session)
    assert "Check export permissions" in first["reply"]
    with database.SessionLocal() as db, db.begin():
        _remember_turn(db, session, 2, question, "a-pro", first["sources"])

    retry = _ask_scoped(scoped_stack, "reply", "还是不行", conversation=session)
    assert not retry["sources"] and retry["suggest_ticket"]


def test_standalone_error_code_uses_direct_retrieval(scoped_stack):
    with database.SessionLocal() as db, db.begin():
        db.add(KnowledgeDoc(id="error-403", title="403", kind="faq", keywords=["403"], content="检查访问权限"))
        db.flush()
        db.execute(knowledge_editions.insert().values(knowledge_id="error-403", edition_id="a-pro"))
    result = _ask_scoped(scoped_stack, "reply", "报错：403")
    assert [item["id"] for item in result["sources"]] == ["error-403"]
    assert result["trace"][0]["stage"] == "scoped_retrieval"


def test_numbered_markdown_step_includes_its_instructions_without_the_next_section(scoped_stack):
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id="buyer-session", user_id="buyer", created_at=1, updated_at=10))
        _remember_turn(db, "buyer-session", 2, "导出失败", "a-pro", "allowed")
        db.get(KnowledgeDoc, "allowed").content = (
            "导出失败\n### 第一步\n打开导出面板\n### 第二步\n重新加载角色配置\n"
            "- 检查导出权限是否生效\n### 第三步\n关闭工具"
        )
        db.add(KnowledgeDoc(id="uncited", title="导出排查", kind="manual", keywords=["导出"],
                            content="导出失败\n### 第二步\n无关操作"))
        db.flush()
        db.execute(knowledge_editions.insert().values(knowledge_id="uncited", edition_id="a-pro"))

    result = _ask_scoped(scoped_stack, "reply", "第２步是什么", conversation="buyer-session")
    assert [item["id"] for item in result["sources"]] == ["allowed"]
    assert "重新加载角色配置" in result["reply"] and "检查导出权限是否生效" in result["reply"]
    assert "关闭工具" not in result["reply"] and "无关操作" not in result["reply"]


@pytest.mark.parametrize("path", ["reply", "stream"])
def test_ordinal_follows_the_primary_citation_from_the_latest_grounded_reply(scoped_stack, path):
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id="buyer-session", user_id="buyer", created_at=1, updated_at=10))
        _remember_turn(db, "buyer-session", 2, "导出失败", "a-pro", "allowed")
        _remember_turn(db, "buyer-session", 4, "还是不行", "a-pro", ["alternate", "allowed"])
        db.add(KnowledgeDoc(id="alternate", title="导出修复", kind="manual", keywords=["导出"],
                            content="导出失败\n1. 打开维护工具\n2. 重新建立缓存"))
        db.flush()
        db.execute(knowledge_editions.insert().values(knowledge_id="alternate", edition_id="a-pro"))

    result = _ask_scoped(scoped_stack, path, "第二步怎么做", conversation="buyer-session")
    assert [item["id"] for item in result["sources"]] == ["alternate"]
    assert "重新建立缓存" in result["reply"] and "在角色设置中启用导出权限" not in result["reply"]

    with database.SessionLocal() as db, db.begin():
        db.execute(knowledge_editions.delete().where(knowledge_editions.c.knowledge_id == "alternate"))
    removed = _ask_scoped(scoped_stack, path, "第二步怎么做", conversation="buyer-session")
    assert not removed["sources"] and removed["trace"][0]["reason"] == "requested_step_not_found"


def test_relative_follow_up_asks_how_far_customer_has_reached(scoped_stack):
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id="buyer-session", user_id="buyer", created_at=1, updated_at=10))
        _remember_turn(db, "buyer-session", 2, "导出失败", "a-pro", "allowed")

    result = _ask_scoped(scoped_stack, "reply", "然后呢", conversation="buyer-session")
    assert not result["sources"]
    assert result["trace"][0]["reason"] == "needs_step_position"
    assert "完成了哪一步" in result["reply"]


@pytest.mark.parametrize("path", ["reply", "stream"])
def test_reports_progress_and_then_moves_through_the_cited_procedure(scoped_stack, path):
    conversation = "buyer-session"
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id=conversation, user_id="buyer", created_at=1, updated_at=10))
        _remember_turn(db, conversation, 2, "导出失败", "a-pro", "allowed")

    completed = "第一步做完了，接下来怎么操作？"
    second = _ask_scoped(scoped_stack, path, completed, conversation=conversation)
    assert [(item["id"], item["step_number"]) for item in second["sources"]] == [("allowed", 2)]
    assert "启用导出权限" in second["reply"] and "打开导出面板" not in second["reply"]
    with database.SessionLocal() as db, db.begin():
        _remember_turn(db, conversation, 4, completed, "a-pro", second["sources"])

    third = _ask_scoped(scoped_stack, path, "然后呢", conversation=conversation)
    assert [(item["id"], item["step_number"]) for item in third["sources"]] == [("allowed", 3)]
    assert "重新启动导出任务" in third["reply"] and "启用导出权限" not in third["reply"]
    with database.SessionLocal() as db, db.begin():
        _remember_turn(db, conversation, 6, "然后呢", "a-pro", third["sources"])

    previous = _ask_scoped(scoped_stack, path, "上一步怎么做", conversation=conversation)
    assert previous["sources"][0]["step_number"] == 2
    repeat = _ask_scoped(scoped_stack, path, "这一步是什么", conversation=conversation)
    assert repeat["sources"][0]["step_number"] == 3
    beyond = _ask_scoped(scoped_stack, path, "下一步", conversation=conversation)
    assert not beyond["sources"] and beyond["suggest_ticket"]
    assert beyond["trace"][0]["reason"] == "requested_step_not_found"


def test_relative_step_can_follow_an_older_numbered_answer_without_new_metadata(scoped_stack):
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id="buyer-session", user_id="buyer", created_at=1, updated_at=10))
        _remember_turn(db, "buyer-session", 2, "导出失败", "a-pro", "allowed")
        _remember_turn(db, "buyer-session", 4, "第２步怎么做", "a-pro", "allowed")

    result = _ask_scoped(scoped_stack, "reply", "下一步", conversation="buyer-session")
    assert result["sources"][0]["step_number"] == 3
    assert "重新启动导出任务" in result["reply"]


def test_relative_step_preserves_the_original_topic_through_a_long_procedure(scoped_stack):
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id="buyer-session", user_id="buyer", created_at=1, updated_at=40))
        _remember_turn(db, "buyer-session", 2, "导出失败", "a-pro", "allowed")
        db.get(KnowledgeDoc, "allowed").content = "导出失败\n" + "\n".join(
            f"{ordinal}. 核对导出配置 {ordinal}" for ordinal in range(1, 13)
        )
        for ordinal in range(1, 11):
            question = "第一步怎么做" if ordinal == 1 else "下一步"
            _remember_turn(db, "buyer-session", 2 + ordinal * 2, question, "a-pro",
                           [{"id": "allowed", "step_number": ordinal}])

    result = _ask_scoped(scoped_stack, "reply", "下一步", conversation="buyer-session")
    assert result["sources"][0]["step_number"] == 11
    assert "核对导出配置 11" in result["reply"]


@pytest.mark.parametrize(("question", "content"), [
    ("导出排查", "## 前置配置\n1. 检查路径。\n\n## 高级设置\n1. 退出程序。\n2. 清空所有缓存。"),
    ("初始配置", "# 手册\n## 使用说明\n### 初始配置\n1. 检查路径。\n" + "操作背景。" * 140
     + "\n### 高级设置\n1. 退出程序。\n2. 清空所有缓存。"),
    ("初始配置", "# 手册\n## 使用说明\n### 初始配置\n1. 检查路径。\n" + "操作背景。" * 140
     + "\n### 高级设置\n2. 清空所有缓存。"),
])
def test_reported_progress_does_not_take_a_numbered_step_from_a_different_section(scoped_stack, question, content):
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id="buyer-session", user_id="buyer", created_at=1, updated_at=10))
        doc = db.get(KnowledgeDoc, "allowed")
        doc.title = question
        doc.content = content
    first = _ask_scoped(scoped_stack, "reply", question, conversation="buyer-session")
    assert first["sources"] and "检查路径" in first["reply"]
    with database.SessionLocal() as db, db.begin():
        _remember_turn(db, "buyer-session", 2, question, "a-pro", first["sources"])

    result = _ask_scoped(scoped_stack, "reply", "第一步做完了，下一步呢", conversation="buyer-session")
    assert not result["sources"] and result["suggest_ticket"]
    assert "清空所有缓存" not in result["reply"]


def test_progress_ignores_nested_list_numbering_but_keeps_nested_instructions(scoped_stack):
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id="buyer-session", user_id="buyer", created_at=1, updated_at=10))
        _remember_turn(db, "buyer-session", 2, "导出失败", "a-pro", "allowed")
        db.get(KnowledgeDoc, "allowed").content = (
            "## 导出排查\n1. 设置导出选项\n   1. 打开设置面板\n   2. 选择输出格式\n2. 核对导出文件"
        )

    first = _ask_scoped(scoped_stack, "reply", "第一步是什么", conversation="buyer-session")
    assert "选择输出格式" in first["reply"]
    with database.SessionLocal() as db, db.begin():
        _remember_turn(db, "buyer-session", 4, "第一步是什么", "a-pro", first["sources"])
    second = _ask_scoped(scoped_stack, "stream", "下一步", conversation="buyer-session")
    assert second["sources"][0]["step_number"] == 2
    assert "核对导出文件" in second["reply"] and "选择输出格式" not in second["reply"]


@pytest.mark.parametrize("retry_source", [None, "allowed"])
def test_steps_do_not_inherit_progress_across_a_retry_or_version_change(scoped_stack, retry_source):
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id="multi-session", user_id="multi", created_at=1, updated_at=10))
        _remember_turn(db, "multi-session", 2, "导出失败", "a-pro", "allowed")
        _remember_turn(db, "multi-session", 4, "第二步怎么做", "a-pro", [{"id": "allowed", "step_number": 2}])
        _remember_turn(db, "multi-session", 6, "还是不行", "a-pro", retry_source)

    retry = _ask_scoped(scoped_stack, "reply", "下一步", user="multi", edition="a-pro", conversation="multi-session")
    assert not retry["sources"] and retry["trace"][0]["reason"] == "needs_step_position"
    switched = _ask_scoped(scoped_stack, "stream", "我已经完成了第１步，下一步", user="multi",
                            edition="b-pro", conversation="multi-session")
    assert not switched["sources"] and switched["trace"][0]["reason"] == "needs_follow_up_context"


@pytest.mark.parametrize("path", ["reply", "stream"])
def test_scoped_answer_excerpts_matching_error_and_conditions_from_long_manual(scoped_stack, path):
    with database.SessionLocal() as db, db.begin():
        doc = db.get(KnowledgeDoc, "allowed")
        doc.content = (
            "# 导出概览\n导出报错 E201 怎么处理请查看下节。\n" + "功能背景。" * 140 + "\n\n"
            "## 常见导出错误\n### 报错 E2010\n清空所有任务缓存。\n\n"
            "### 报错 E201\n#### 适用条件\n网络目录可读，但没有写入权限。\n#### 操作步骤\n"
            "1. 切换为可写目录。\n2. 重新运行导出并核对文件。\n\n"
            "### 报错 E202\n更新程序。"
        )
        doc.keywords = ["导出", "E201"]
        db.get(KnowledgeDoc, "basic-private").content = "## 报错 E201\n基础版独有说明。"

    answer = _ask_scoped(scoped_stack, path, "导出报错了（E201）怎么处理")
    assert [item["id"] for item in answer["sources"]] == ["allowed"]
    assert "网络目录可读，但没有写入权限。" in answer["reply"]
    assert "切换为可写目录" in answer["reply"] and "重新运行导出" in answer["reply"]
    for unrelated in ("查看下节", "功能背景", "E2010", "清空所有任务缓存", "基础版独有说明", "更新程序"):
        assert unrelated not in answer["reply"]


def test_scoped_error_does_not_present_similar_code_as_an_answer(scoped_stack):
    with database.SessionLocal() as db, db.begin():
        doc = db.get(KnowledgeDoc, "allowed")
        doc.content = "导出报错 E2010 时，清空缓存。"
        doc.keywords = ["导出", "E2010"]

    answer = _ask_scoped(scoped_stack, "reply", "导出报错：E201")
    assert not answer["sources"] and answer["suggest_ticket"]
    assert "清空缓存" not in answer["reply"]
    preview = product_access.preview_edition("导出报错：E201", "a-pro", "allowed")
    assert not preview["matched"] and preview["items"] == []


def test_scoped_non_error_question_excerpts_relevant_late_passage(scoped_stack):
    excerpt = "## 导出到 CSV\n在格式列表中选择 CSV，保留表头后确认。"
    content = " \n# 产品介绍\n" + "其他功能背景。" * 150 + "\n\n" + excerpt + "\n "
    with database.SessionLocal() as db, db.begin():
        doc = db.get(KnowledgeDoc, "allowed")
        doc.content = content

    answer = _ask_scoped(scoped_stack, "reply", "导出报错 3 次，怎么导出到 CSV")
    assert [item["id"] for item in answer["sources"]] == ["allowed"]
    assert "在格式列表中选择 CSV，保留表头后确认" in answer["reply"]
    _assert_passage(answer, content, excerpt)


def test_clipped_excerpt_anchors_only_original_text(scoped_stack):
    excerpt = "🐙" * 500
    content = " \r\n" + excerpt + "🐙剩余内容\r\n"
    with database.SessionLocal() as db, db.begin():
        doc = db.get(KnowledgeDoc, "allowed")
        doc.title = "CSV export"
        doc.keywords = ["CSV export"]
        doc.content = content

    answer = _ask_scoped(scoped_stack, "reply", "CSV export")
    assert answer["reply"].endswith(excerpt + "…")
    _assert_passage(answer, content, excerpt)


def test_normalized_step_anchors_at_selected_procedure_with_duplicate_text(scoped_stack):
    prior = "## 报错 E2010\r\n2. 核对文件  \r\n需要等待同步完成后再检查输出目录。\r\n\r\n"
    line = "需要等待同步完成后再检查输出目录。"
    content = prior + "## 报错 E201\r\n1. 重新运行导出\r\n2. 核对文件  \r\n" + line + "\r\n"
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id="buyer-session", user_id="buyer", created_at=1, updated_at=10))
        _remember_turn(db, "buyer-session", 2, "导出报错 E201 怎么处理", "a-pro", "allowed")
        db.get(KnowledgeDoc, "allowed").content = content

    answer = _ask_scoped(scoped_stack, "stream", "第二步怎么做", conversation="buyer-session")
    assert answer["reply"].endswith("2. 核对文件\n" + line)
    assert answer["sources"][0]["step_number"] == 2
    _assert_passage(answer, content, line, after=prior)


def test_scoped_long_error_section_can_quote_steps_beyond_the_error_heading(scoped_stack):
    with database.SessionLocal() as db, db.begin():
        doc = db.get(KnowledgeDoc, "allowed")
        doc.content = "## 报错 E201\n" + "功能背景。" * 150 + "\n1. 切换为可写目录。\n2. 重新运行导出。"

    answer = _ask_scoped(scoped_stack, "reply", "导出报错 E201 怎么处理")
    assert [item["id"] for item in answer["sources"]] == ["allowed"]
    assert "切换为可写目录" in answer["reply"] and "重新运行导出" in answer["reply"]


def test_scoped_error_prefers_the_procedure_over_the_matching_heading_alone(scoped_stack):
    with database.SessionLocal() as db, db.begin():
        doc = db.get(KnowledgeDoc, "allowed")
        doc.content = (
            "## Export error code E201\n" + "General background. " * 50
            + "\n1. Choose a writable directory.\n2. Restart the task."
        )

    answer = _ask_scoped(scoped_stack, "reply", "Export error code E201")
    assert [item["id"] for item in answer["sources"]] == ["allowed"]
    assert "Choose a writable directory" in answer["reply"] and "Restart the task" in answer["reply"]


def test_scoped_error_uses_the_most_specific_matching_heading(scoped_stack):
    with database.SessionLocal() as db, db.begin():
        doc = db.get(KnowledgeDoc, "allowed")
        doc.content = (
            "# Export error code E201\n## Error code E2010\n1. Clear all caches.\n\n"
            "## Error code E201\n1. Choose a writable directory.\n2. Restart the task."
        )

    answer = _ask_scoped(scoped_stack, "reply", "Export error code E201")
    assert [item["id"] for item in answer["sources"]] == ["allowed"]
    assert "Choose a writable directory" in answer["reply"] and "Clear all caches" not in answer["reply"]


@pytest.mark.parametrize(("question", "earlier_heading", "target_heading"), [
    ("导出报错 E201 怎么处理", "报错 E2010", "报错 E201"),
    ("怎么导出到 CSV", "导出到 PDF", "导出到 CSV"),
])
def test_scoped_follow_up_uses_steps_from_the_same_manual_section(scoped_stack, question, earlier_heading, target_heading):
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id="buyer-session", user_id="buyer", created_at=1, updated_at=10))
        _remember_turn(db, "buyer-session", 2, question, "a-pro", "allowed")
        doc = db.get(KnowledgeDoc, "allowed")
        doc.content = (
            f"# 手册\n## {earlier_heading}\n1. 停止任务\n2. 清空缓存\n\n"
            f"## {target_heading}\n1. 切换为可写目录\n2. 重新运行导出并核对文件"
        )

    answer = _ask_scoped(scoped_stack, "reply", "第二步怎么做", conversation="buyer-session")
    assert [item["id"] for item in answer["sources"]] == ["allowed"]
    assert "重新运行导出并核对文件" in answer["reply"] and "清空缓存" not in answer["reply"]


@pytest.mark.parametrize(("question", "title"), [("报错：Ｅ２０１", "E201"), ("报错：E201", "Ｅ２０１")])
def test_scoped_error_accepts_fullwidth_codes_in_queries_and_sources(scoped_stack, question, title):
    with database.SessionLocal() as db, db.begin():
        doc = db.get(KnowledgeDoc, "allowed")
        doc.title = title
        doc.content = "检查写入权限。"
        doc.keywords = []

    answer = _ask_scoped(scoped_stack, "reply", question)
    assert [item["id"] for item in answer["sources"]] == ["allowed"]
    assert "检查写入权限" in answer["reply"]


def test_scoped_step_uses_a_new_error_code_from_a_grounded_retry(scoped_stack):
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id="buyer-session", user_id="buyer", created_at=1, updated_at=10))
        _remember_turn(db, "buyer-session", 2, "导出报错 E201 怎么处理", "a-pro", "allowed")
        _remember_turn(db, "buyer-session", 4, "还是报错 E202", "a-pro", "alternate")
        db.add(KnowledgeDoc(
            id="alternate", title="导出错误", kind="manual", keywords=["导出"],
            content="## E202\n1. 验证目录\n2. 重新运行任务",
        ))
        db.flush()
        db.execute(knowledge_editions.insert().values(knowledge_id="alternate", edition_id="a-pro"))

    answer = _ask_scoped(scoped_stack, "reply", "第二步怎么做", conversation="buyer-session")
    assert [item["id"] for item in answer["sources"]] == ["alternate"]
    assert "重新运行任务" in answer["reply"]


@pytest.mark.parametrize("path", ["reply", "stream"])
@pytest.mark.parametrize("question", [
    "导出之前报错 E201，现在报错 E202，怎么处理？",
    "导出之前报错 E201，现在变成 E202 了",
    "导出之前报错 E201，目前出现错误码 E202",
    "导出之前报错 E201，现在不是报错 E201，而是报错 E202",
    "导出之前报错 E201，现在不是 E201，是 E202",
])
def test_scoped_current_error_takes_precedence_over_a_previous_report(scoped_stack, path, question):
    with database.SessionLocal() as db, db.begin():
        doc = db.get(KnowledgeDoc, "allowed")
        doc.content = (
            "# 导出排查\n## 报错 E201\n1. 重置旧配置。\n2. 清空旧缓存。\n\n"
            "## 报错 E202\n1. 检查输出目录。\n2. 验证写入权限。"
        )

    answer = _ask_scoped(scoped_stack, path, question)
    assert [source["id"] for source in answer["sources"]] == ["allowed"]
    assert "检查输出目录" in answer["reply"] and "验证写入权限" in answer["reply"]
    assert "清空旧缓存" not in answer["reply"]

    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id="changed-code", user_id="buyer", created_at=1, updated_at=10))
        _remember_turn(db, "changed-code", 2, question, "a-pro", answer["sources"])
    follow_up = _ask_scoped(scoped_stack, path, "第二步怎么做", conversation="changed-code")
    assert "验证写入权限" in follow_up["reply"] and "清空旧缓存" not in follow_up["reply"]

    unknown = _ask_scoped(scoped_stack, path, "之前报错 E201，目前报错 E203")
    assert not unknown["sources"] and unknown["suggest_ticket"]
    assert "清空旧缓存" not in unknown["reply"]


@pytest.mark.parametrize("question", [
    "导出报错 E201，又报错 E202",
    "导出报错 E201 或 E202 怎么处理",
    "现在报错 E201、E202，怎么处理",
    "导出时错误码 401/403",
    "导出时错误码 401 或 403",
])
def test_scoped_multiple_error_codes_without_one_current_code_ask_customer_to_confirm(scoped_stack, question):
    with database.SessionLocal() as db, db.begin():
        db.get(KnowledgeDoc, "allowed").content = (
            "## 报错 E201\n清空旧缓存。\n\n## 报错 E202\n检查写入权限。"
        )

    answer = _ask_scoped(scoped_stack, "reply", question)
    assert answer["trace"][0]["reason"] == "confirm_error_code"
    assert "当前" in answer["reply"] and "错误码" in answer["reply"]
    assert not answer["sources"] and not answer["suggest_ticket"]


@pytest.mark.parametrize("detail", ["现在是 Windows11", "现在改为 2024 版", "Python3.12 环境"])
def test_scoped_environment_details_do_not_override_the_reported_error(scoped_stack, detail):
    with database.SessionLocal() as db, db.begin():
        db.get(KnowledgeDoc, "allowed").content = "## 报错 E201\n检查输出位置。"
    answer = _ask_scoped(scoped_stack, "reply", f"导出报错 E201，{detail}")
    assert [source["id"] for source in answer["sources"]] == ["allowed"]
    assert "检查输出位置" in answer["reply"]


@pytest.mark.parametrize("old_title", ["导出报错 E201", "导出排查"])
def test_scoped_changed_error_does_not_cite_an_older_article_that_only_cross_references_it(scoped_stack, old_title):
    with database.SessionLocal() as db, db.begin():
        old = db.get(KnowledgeDoc, "allowed")
        old.title = old_title
        old.content = "## 报错 E201\n清空旧缓存并恢复默认配置。若报错 E202 请翻到下一篇。"
    question = "导出之前报错 E201，现在报错 E202"
    missing = _ask_scoped(scoped_stack, "reply", question)
    assert not missing["sources"] and missing["suggest_ticket"]

    with database.SessionLocal() as db, db.begin():
        db.add(KnowledgeDoc(id="current", title="导出报错 E202", kind="manual", keywords=["导出"],
                            content="检查输出目录的写入权限。"))
        db.flush()
        db.execute(knowledge_editions.insert().values(knowledge_id="current", edition_id="a-pro"))
    for query in (question, "E202", "现在是 E202"):
        answer = _ask_scoped(scoped_stack, "reply", query)
        assert [source["id"] for source in answer["sources"]] == ["current"]
        assert "检查输出目录" in answer["reply"] and "清空旧缓存" not in answer["reply"]


@pytest.mark.parametrize(("old", "new"), [("401", "403"), ("E201", "H202")])
def test_scoped_explicit_transition_accepts_a_new_code_format(scoped_stack, old, new):
    with database.SessionLocal() as db, db.begin():
        db.get(KnowledgeDoc, "allowed").content = (
            f"## 报错 {old}\n清空旧缓存。\n\n## 报错 {new}\n检查写入权限。"
        )
    answer = _ask_scoped(scoped_stack, "reply", f"导出之前报错 {old}，现在变成 {new}")
    assert "检查写入权限" in answer["reply"] and "清空旧缓存" not in answer["reply"]


@pytest.mark.parametrize("query", ["之前报错 E201，现在不是 E201", "现在不是报错 E201"])
def test_scoped_retracted_error_is_not_used_as_evidence(scoped_stack, query):
    with database.SessionLocal() as db, db.begin():
        db.get(KnowledgeDoc, "allowed").content = "## 报错 E201\n清空旧缓存。"
    answer = _ask_scoped(scoped_stack, "reply", query)
    assert answer["trace"][0]["reason"] == "confirm_error_code" and not answer["sources"]


@pytest.fixture
def model(scoped_stack, monkeypatch):
    """真实 SDK + 进程内 HTTP 传输，测试不能读取开发者的真实密钥或访问外网。"""
    import httpx
    from backend.providers import OpenAICompatChatProvider
    from backend.services import llm

    calls, answers = [], []

    def complete(request):
        calls.append(json.loads(request.content)["messages"])
        answer = answers.pop(0)
        if isinstance(answer, Exception):
            raise answer
        return httpx.Response(200, json={
            "id": "test", "object": "chat.completion", "created": 1, "model": "fixture",
            "choices": [{"index": 0, "finish_reason": "stop", "message": {"role": "assistant", "content": answer}}],
        })

    monkeypatch.setenv("DEEPSEEK_API_KEY", "test-only")
    monkeypatch.setenv("DEEPSEEK_MODEL", "fixture")
    provider = OpenAICompatChatProvider(base_url="https://fixture.invalid")
    with provider._client, httpx.Client(transport=httpx.MockTransport(complete)) as http:
        provider._client = provider._client.with_options(http_client=http)
        monkeypatch.setattr(llm, "_default_provider", provider)
        yield calls, answers


@pytest.mark.parametrize("path", ["reply", "stream"])
def test_scoped_model_can_only_supplement_from_authorized_corpus(scoped_stack, model, path):
    calls, answers = model
    excerpt = "角色编辑后需保存。"
    content = " \n" + excerpt + "\n "
    with database.SessionLocal() as db, db.begin():
        db.add(KnowledgeDoc(id="new-source", title="角色说明", kind="manual", keywords=["角色"],
                            content=content))
        db.flush()
        db.execute(knowledge_editions.insert().values(knowledge_id="new-source", edition_id="a-pro"))
    answers.extend(["ACTION: search_knowledge 角色", '编辑后保存。<ref id="c2"/>'])
    result = _ask_scoped(scoped_stack, path, "导出失败")
    assert result["model"] == "fixture" and result["terminal"] == "completed"
    assert result["reply"] == "编辑后保存。[来源: 角色说明]"
    assert [(s["id"], s["handle"]) for s in result["sources"]] == [("new-source", "c2")]
    assert result["sources"][0]["procedure_id"]
    assert result["sources"][0]["passage"] == _expected_passage(content, excerpt)
    assert [event["kind"] for event in result["trace"]] == ["observe", "step", "action", "observe", "step", "done"]
    assert len(calls) == 2 and "角色编辑后需保存" not in str(calls[0])
    assert "[c2] 角色说明" in str(calls[1])
    assert "绘图软件 · 专业版" in str(calls[0])
    assert all(word not in str(calls) for word in ("basic-private", "other-private", "unmapped", "buyer"))
    assert all("query" not in event for event in result["trace"])


def test_scoped_model_step_context_is_narrow_and_preserves_progress(scoped_stack, model):
    calls, answers = model
    with database.SessionLocal() as db, db.begin():
        db.add(Conversation(id="test", user_id="buyer", created_at=1, updated_at=10))
        _remember_turn(db, "test", 2, "导出失败", "a-pro", "allowed")
    answers.extend(['请启用导出权限。<ref id="c1"/>', "ACTION: search_knowledge 其他流程"])
    second = _ask_scoped(scoped_stack, "stream", "第一步做完了，下一步呢", conversation="test")
    assert second["sources"][0]["step_number"] == 2 and "来源: 导出排查" in second["reply"]
    assert "导出失败" in str(calls[0]) and "启用导出权限" in str(calls[0])
    assert all(word not in str(calls[0]) for word in ("历史回答内容", "打开导出面板", "重新启动导出任务"))
    with database.SessionLocal() as db, db.begin():
        _remember_turn(db, "test", 4, "第一步做完了，下一步呢", "a-pro", second["sources"])
    third = _ask_scoped(scoped_stack, "reply", "然后呢", conversation="test")
    assert len(calls) == 2 and third["sources"][0]["step_number"] == 3
    assert "重新启动导出任务" in third["reply"] and "ACTION:" not in third["reply"]
    assert third["sources"][0]["procedure_id"] == second["sources"][0]["procedure_id"]


@pytest.mark.parametrize("outputs,terminal", [
    (["无依据"], "completed"),
    (['虚构<ref id="c1"/><ref id="c99"/>'], "completed"),
    (['虚构<ref id="c1"/><ref id="fake"/>'], "completed"),
    (['ACTION: other <ref id="c1"/>'], "completed"),
    (["ACTION: search_knowledge 重复"] * 2, "max_iterations"),
    ([""] * 3, "max_iterations"),
    ([TimeoutError("private failure")], "model_error"),
])
def test_scoped_model_falls_back_without_leaking_control_text(scoped_stack, model, outputs, terminal):
    calls, answers = model
    answers.extend(outputs)
    result = _ask_scoped(scoped_stack, "stream", "导出失败")
    assert "导出步骤 allowed" in result["reply"] and "虚构" not in result["reply"]
    assert result["trace"][-1]["kind"] == "fallback" and result["terminal"] == terminal
    assert "private failure" not in str(result) and "重复" not in str(result)
    assert len(calls) == len(outputs)


def test_no_model_on_denial_missing_evidence_handoff_or_draft(scoped_stack, model):
    calls, _ = model
    for question in ("报表软件怎么导出", "打印时黑屏", "转人工", "然后呢"):
        assert not _ask_scoped(scoped_stack, "reply", question)["sources"]
    assert product_access.preview_answer("导出失败", "a-pro", "allowed")["matched"]
    assert not calls


def test_model_tool_cannot_switch_version_or_error_code(scoped_stack, model):
    calls, answers = model
    excerpt = "E201 导出失败，请检查权限。"
    with database.SessionLocal() as db, db.begin():
        db.get(KnowledgeDoc, "allowed").content = excerpt
        db.get(KnowledgeDoc, "basic-private").content = "E201 基础版内部说明"
        db.add(KnowledgeDoc(id="different", title="E202 恢复", kind="manual", keywords=["恢复"],
                            content="E202 专用恢复方案"))
        db.flush()
        db.execute(knowledge_editions.insert().values(knowledge_id="different", edition_id="a-pro"))
    answers.extend(["ACTION: search_knowledge 基础版 E201", "ACTION: search_knowledge 恢复 E202",
                    '检查权限。<ref id="c1"/>'])
    result = _ask_scoped(scoped_stack, "reply", "导出失败 E201")
    assert len(calls) == 3 and "内部说明" not in str(calls) and "专用恢复方案" not in str(calls)
    assert result["reply"] == "检查权限。[来源: 导出排查]"
    assert [item["id"] for item in result["sources"]] == ["allowed"]
    assert result["sources"][0]["passage"] == _expected_passage(excerpt, excerpt)
