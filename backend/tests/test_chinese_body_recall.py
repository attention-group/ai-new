import pytest

from backend import database
from backend.models import KnowledgeDoc
from backend.models.product_access import knowledge_editions
from backend.services import knowledge
from backend.tests.test_product_access import _ask_scoped, scoped_stack


@pytest.mark.parametrize("path", ["reply", "stream"])
def test_scoped_chat_retrieves_chinese_phrase_only_in_owned_document_body(scoped_stack, path):
    with database.SessionLocal() as db, db.begin():
        original = db.get(KnowledgeDoc, "allowed")
        original.title = "资料"
        original.keywords = []
        for doc_id, title in (("refund", "退款申请流程"), ("activation", "激活码常见问题")):
            db.add(KnowledgeDoc(id=doc_id, title=title, kind="manual", content="请参阅说明。", keywords=[]))
            db.flush()
            db.execute(knowledge_editions.insert().values(knowledge_id=doc_id, edition_id="a-pro"))
        for doc_id, edition, content in (
            ("own-body", "a-pro", "执行灰度回滚前请暂停作业。"),
            ("other-body", "b-pro", "执行灰度回滚前请删除任务。"),
            ("inactive-body", "a-basic", "执行灰度回滚前请重置环境。"),
            ("scattered", "a-pro", "灰。度。回。滚。"),
            ("filler", "a-pro", "这项任务怎么做？"),
            ("unrelated", "a-pro", "USB 接口无法连接时请重启设备。"),
        ):
            db.add(KnowledgeDoc(id=doc_id, title="操作手册", kind="manual", keywords=["运维"], content=content))
            db.flush()
            db.execute(knowledge_editions.insert().values(knowledge_id=doc_id, edition_id=edition))

    assert _ask_scoped(scoped_stack, path, "请问灰度回滚怎么做？", edition="b-pro")["sources"] == []
    assert _ask_scoped(scoped_stack, path, "请问灰度回滚怎么做？", edition="a-basic")["sources"] == []
    result = _ask_scoped(scoped_stack, path, "请问灰度回滚怎么做？", edition="a-pro")
    assert [source["id"] for source in result["sources"]] == ["own-body"]
    assert "暂停作业" in result["reply"]
    for query in ("无法导入 PDF", "打印机无法连接", "VPN无法连接"):
        assert _ask_scoped(scoped_stack, path, query, edition="a-pro")["sources"] == []


def test_local_keyword_matches_adjacent_han_and_preserves_other_tokens():
    docs = [
        dict(id="match", title="操作手册", kind="manual", keywords=["运维"], content="执行灰度回滚并检查 Export2。"),
        dict(id="split", title="附录", kind="manual", keywords=[], content="灰。度 回API滚"),
        dict(id="filler", title="附录", kind="manual", keywords=[], content="这项任务怎么做？"),
    ]

    for query in ("灰度回滚怎么做", "灰度", "EXPORT2", "操作", "运维"):
        assert [hit["id"] for hit in knowledge._search_locally(query, docs, 2)] == ["match"]
    assert knowledge._search_locally("灰", docs, 2) == []
    assert knowledge.tokenize("灰度 Export2") == ["灰", "度", "export2"]


def test_local_keyword_keeps_latin_ranking_without_han_body_match():
    docs = [
        dict(id="a", title="附录", kind="manual", keywords=[], content="Export2 Export2 " + "远程管理工作台" * 20),
        dict(id="b", title="附录", kind="manual", keywords=[], content="Export2"),
    ]

    plain = knowledge._search_locally("Export2", docs, 2)
    assert [hit["id"] for hit in plain] == ["a", "b"]
    for query in ("请问 Export2", "图层样式 Export2"):
        assert knowledge._search_locally(query, docs, 2) == plain


def test_local_keyword_matches_han_body_without_legacy_tokens():
    docs = [dict(id="match", title="—", kind="manual", keywords=[], content="执行灰度回滚。")]

    assert [hit["id"] for hit in knowledge._search_locally("灰度回滚", docs, 1)] == ["match"]
    assert knowledge._search_locally("灰度 Ω", docs, 1) == []


def test_local_keyword_requires_exact_ascii_word_for_han_body_bonus():
    docs = [
        dict(id="title", title="VPN", kind="manual", keywords=[], content="接口无法连接时重启。"),
        dict(id="keyword", title="资料", kind="manual", keywords=["vpn"], content="接口无法连接时重启。"),
        dict(id="body", title="资料", kind="manual", keywords=[], content="vpn 接口无法连接时重启。"),
        dict(id="decoy", title="VPN2", kind="manual", keywords=[], content="接口无法连接时重启。"),
    ]

    hits = knowledge._search_locally("VPN无法连接", docs, len(docs))
    assert {hit["id"] for hit in hits} == {"title", "keyword", "body"}
