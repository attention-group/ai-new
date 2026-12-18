"""Review customer-support solutions before they enter the searchable corpus."""

import time
from uuid import uuid4

from sqlalchemy import and_, func, select, update
from sqlalchemy.exc import IntegrityError

from backend import database
from backend.models import Conversation, Message, SupportKnowledgeDraft, Ticket
from backend.models.answer_feedback import AnswerContext, ChatHandoff
from backend.models.product_access import catalog_editions, validate_editions
from backend.models.support_knowledge import SUPPORT_DOCUMENT_PREFIX
from backend.services import ingest, knowledge, product_access


class ReviewError(Exception):
    def __init__(self, status: int, message: str):
        super().__init__(message)
        self.status = status


def list_drafts(offset: int, limit: int) -> dict:
    with database.SessionLocal() as db:
        total = db.scalar(select(func.count()).select_from(SupportKnowledgeDraft))
        drafts = db.scalars(
            select(SupportKnowledgeDraft)
            .order_by(SupportKnowledgeDraft.updated_at.desc(), SupportKnowledgeDraft.id)
            .offset(offset).limit(limit)
        )
        return {"total": total, "items": [draft.to_dict() for draft in drafts]}


def _ticket_draft(db, ticket_id: str) -> SupportKnowledgeDraft | None:
    return db.scalar(select(SupportKnowledgeDraft).where(SupportKnowledgeDraft.ticket_id == ticket_id))


def _handoff_edition(db, ticket: Ticket) -> str | None:
    return db.scalar(
        select(catalog_editions.c.id).select_from(ChatHandoff)
        .join(Conversation, Conversation.id == ChatHandoff.conversation_id)
        .join(Message, and_(Message.id == ChatHandoff.message_id,
                            Message.conversation_id == Conversation.id, Message.role == "assistant"))
        .join(AnswerContext, AnswerContext.message_id == Message.id)
        .join(catalog_editions, catalog_editions.c.id == AnswerContext.edition_id)
        .where(ChatHandoff.ticket_id == ticket.id, Conversation.user_id == ticket.user_id)
        .order_by(ChatHandoff.created_at, ChatHandoff.message_id).limit(1)
    )


def _verified_resolution(ticket: Ticket) -> bool:
    if ticket.status == "resolved":
        return True
    if ticket.status != "closed" or not isinstance(ticket.replies, list):
        return False
    proposal = None
    confirmed = False
    for reply in ticket.replies:
        if not isinstance(reply, dict):
            continue
        if reply.get("kind") == "resolution_proposal" and reply.get("source") == "human":
            proposal = reply.get("resolution_id")
            confirmed = False
        elif reply.get("source") == "customer" and reply.get("reopen") is True:
            confirmed = False
        elif (proposal and reply.get("kind") == "resolution_decision"
              and reply.get("source") == "customer" and reply.get("decision") == "confirm"
              and reply.get("resolution_id") == proposal):
            confirmed = True
    return confirmed


def create_draft(ticket_id: str, operator: str) -> dict:
    with database.SessionLocal() as db:
        existing = _ticket_draft(db, ticket_id)
        if existing is not None:
            return existing.to_dict()
        ticket = db.get(Ticket, ticket_id)
        if ticket is None:
            raise ReviewError(404, "工单不存在")
        if not _verified_resolution(ticket):
            raise ReviewError(409, "仅已解决的工单可以沉淀知识")
        edition = _handoff_edition(db, ticket)
        # 工单保留内部溯源。公共字段由管理员从通用解法中提炼，避免复制客户数据。
        draft = SupportKnowledgeDraft(
            id=SUPPORT_DOCUMENT_PREFIX + uuid4().hex,
            ticket_id=ticket_id, status="draft", title="", content="", source="",
            edition_ids=[edition] if edition else None,
            revision=1, updated_at=time.time(), updated_by=operator,
        )
        db.add(draft)
        try:
            db.commit()
        except IntegrityError:
            db.rollback()
            existing = _ticket_draft(db, ticket_id)
            if existing is not None:
                return existing.to_dict()
            raise
        return draft.to_dict()


def _draft(db, draft_id: str) -> SupportKnowledgeDraft:
    row = db.get(SupportKnowledgeDraft, draft_id)
    if row is None:
        raise ReviewError(404, "知识草稿不存在")
    return row


def get_draft(draft_id: str) -> dict:
    with database.SessionLocal() as db:
        return _draft(db, draft_id).to_dict()


def _update(db, draft_id: str, expected_revision: int, expected_status: str, **values) -> bool:
    statement = update(SupportKnowledgeDraft).where(
        SupportKnowledgeDraft.id == draft_id,
        SupportKnowledgeDraft.revision == expected_revision,
        SupportKnowledgeDraft.status == expected_status,
    ).values(updated_at=time.time(), **values)
    changed = db.execute(statement).rowcount == 1
    db.commit()
    return changed


def edit_draft(draft_id: str, revision: int, operator: str, *, title: str, content: str, source: str, edition_ids: list[str] | None = None) -> dict:
    with database.SessionLocal() as db:
        _draft(db, draft_id)
        scope = {"edition_ids": validate_editions(db, edition_ids)} if edition_ids is not None else {}
        if not _update(db, draft_id, revision, "draft",
                       title=title, content=content, source=source, revision=revision + 1, updated_by=operator, **scope):
            raise ReviewError(409, "草稿已变化或已进入发布流程，请刷新列表")
        return _draft(db, draft_id).to_dict()


def start_revision(draft_id: str, revision: int, operator: str) -> dict:
    with database.SessionLocal() as db:
        draft = _draft(db, draft_id)
        if draft.status == "draft" and draft.published_at is not None and draft.revision == revision + 1:
            return draft.to_dict()
        if draft.status not in ("published", "withdrawn") or draft.revision != revision:
            raise ReviewError(409, "资料版本或发布状态已变化，请刷新列表")
        live_id = draft.published_knowledge_id if draft.status == "published" else None
        _update(
            db, draft_id, revision, draft.status, status="draft", revision=revision + 1,
            updated_by=operator, published_knowledge_id=live_id,
        )
        draft = _draft(db, draft_id)
        if draft.status != "draft" or draft.revision != revision + 1:
            raise ReviewError(409, "资料版本或发布状态已变化，请刷新列表")
        return draft.to_dict()


def _candidate_id(draft: SupportKnowledgeDraft) -> str:
    return draft.id if draft.published_at is None else f"{draft.id}-r{draft.revision}"


def _publication_content(draft: SupportKnowledgeDraft) -> str:
    if not (draft.title and draft.content and draft.source):
        raise ReviewError(422, "请填写标题、脱敏后的通用解法和资料来源")
    return f"{draft.content}\n\n参考来源：{draft.source}"


def publish(draft_id: str, revision: int, operator: str) -> dict:
    with database.SessionLocal() as db:
        draft = _draft(db, draft_id)
        if draft.status == "published" and revision in (draft.revision, draft.revision - 1):
            return draft.to_dict()
        if draft.status not in ("draft", "publishing") or draft.revision != revision:
            raise ReviewError(409, "草稿版本或发布状态已变化，请刷新列表")
        content = _publication_content(draft)
        title = draft.title
        edition_ids = draft.edition_ids
        candidate_id = _candidate_id(draft)
        if draft.status == "draft":
            _update(db, draft_id, revision, "draft", status="publishing", updated_by=operator)
            draft = _draft(db, draft_id)
            if draft.status == "published" and draft.revision == revision + 1:
                return draft.to_dict()
            if draft.status != "publishing" or draft.revision != revision:
                raise ReviewError(409, "草稿在发布前已变化，请刷新列表")

    # Retry uses the same candidate ID. The published pointer changes only after ingestion succeeds.
    result = ingest.ingest(title=title, content=content, kind="faq", knowledge_id=candidate_id, edition_ids=edition_ids)
    if result.knowledge_id != candidate_id:
        raise ReviewError(409, "入库编号与草稿不一致，请核对资料")
    with database.SessionLocal() as db:
        changed = _update(
            db, draft_id, revision, "publishing", status="published",
            published_knowledge_id=candidate_id,
            revision=revision + 1, updated_by=operator, published_at=time.time(), published_by=operator,
        )
        if changed:
            knowledge.invalidate_search_cache()
        published = _draft(db, draft_id)
        if (published.status != "published" or published.revision != revision + 1
                or published.published_knowledge_id != candidate_id):
            raise ReviewError(409, "发布状态已变化，请刷新列表")
        return published.to_dict()


def withdraw(draft_id: str, revision: int, operator: str) -> dict:
    with database.SessionLocal() as db:
        draft = _draft(db, draft_id)
        if draft.status == "withdrawn" and revision in (draft.revision, draft.revision - 1):
            return draft.to_dict()
        if not draft.published_knowledge_id or draft.status not in ("published", "draft", "publishing"):
            raise ReviewError(409, "资料版本或发布状态已变化，请刷新列表")
        changed = _update(
            db, draft_id, revision, draft.status, status="withdrawn",
            revision=revision + 1, updated_by=operator, withdrawn_at=time.time(), withdrawn_by=operator,
        )
        draft = _draft(db, draft_id)
        if draft.status != "withdrawn" or (not changed and draft.revision != revision + 1):
            raise ReviewError(409, "资料版本或发布状态已变化，请刷新列表")
        if changed:
            knowledge.invalidate_search_cache()
        return draft.to_dict()


def verify(draft_id: str, query: str, revision: int | None = None, edition_id: str | None = None) -> dict:
    with database.SessionLocal() as db:
        draft = _draft(db, draft_id)
        if revision is not None and revision != draft.revision:
            raise ReviewError(409, "草稿版本已更新，请刷新后重新验证")
        preview = draft.status in ("draft", "publishing")
        document_id = _candidate_id(draft) if preview else draft.published_knowledge_id or draft.id
        replaces = draft.published_knowledge_id if preview else None
        candidate = {
            "id": document_id, "title": draft.title, "content": _publication_content(draft),
            "kind": "faq", "keywords": ingest.document_keywords(draft.title),
        } if preview else None
        if edition_id is not None and edition_id not in (draft.edition_ids or []):
            candidate = None
    if edition_id is not None:
        result = product_access.preview_answer(query, edition_id, document_id, candidate, replaces=replaces)
    else:
        result = None
    if result is None:
        hits = knowledge.preview_candidate(query, candidate, replaces=replaces) if candidate else knowledge.search_for_chat(query)
        result = {
            "matched": any(hit["id"] == document_id for hit in hits),
            "knowledge_id": document_id,
            "items": [{key: hit[key] for key in ("id", "title", "score")} for hit in hits],
        }
    if revision is not None:
        with database.SessionLocal() as db:
            if _draft(db, draft_id).revision != revision:
                raise ReviewError(409, "草稿版本已更新，请刷新后重新验证")
    return {"preview": preview, **result}
