"""只使用当前客户有权访问的产品资料。"""

import json
import os
import re
import time
import unicodedata
from dataclasses import dataclass
from hashlib import sha256
from itertools import accumulate

from sqlalchemy import select
from sqlalchemy.orm import aliased

from backend import database
from backend.models import Conversation, KnowledgeDoc, Message, Order
from backend.models.answer_feedback import AnswerContext
from backend.models.product_access import catalog_editions, catalog_products, knowledge_editions, order_editions, validate_editions
from backend.schemas.knowledge import IngestRequest
from backend.services import citations, ingest, knowledge, scoped_agent


@dataclass
class ProductReply:
    reply: str
    sources: list[dict]
    suggest_ticket: bool
    trace: list[dict]
    retrieval_mode: str = "none"
    edition_id: str = ""
    terminal: str = "completed"
    model: str = ""

    def to_dict(self):
        return {
            "reply": self.reply, "sources": self.sources, "suggest_ticket": self.suggest_ticket,
            "trace": self.trace, "retrieval_mode": self.retrieval_mode, "terminal": self.terminal, "model": self.model,
            "edition_id": self.edition_id,
        }


@dataclass(frozen=True)
class _PreviewEvidence:
    candidate: dict | None
    replaces: str | None

    def apply(self, corpus: list[dict]) -> list[dict]:
        docs = [doc for doc in corpus if doc["id"] != self.replaces]
        if self.candidate:
            docs = [doc for doc in docs if doc["id"] != self.candidate["id"]]
            docs.append(self.candidate)
        return sorted(docs, key=lambda doc: doc["id"])


def purchased_editions(db, user_id: str, now: float):
    return db.execute(
        select(catalog_editions.c.id, catalog_editions.c.name, catalog_products.c.name.label("product"))
        .select_from(Order.__table__.join(order_editions).join(catalog_editions).join(catalog_products))
        .where(Order.user_id == user_id, Order.status == "active", Order.started_at <= now, Order.expires_at > now)
        .distinct()
    ).mappings().all()


def _mentions(question: str, label: str) -> bool:
    value = unicodedata.normalize("NFKC", label).casefold()
    return bool(re.search(r"(?<![a-z0-9])" + re.escape(value) + r"(?![a-z0-9])", question)) if value.isascii() else value in question


def _out_of_scope(db, question: str, selected) -> bool:
    question = unicodedata.normalize("NFKC", question).casefold()
    for product in db.execute(select(catalog_products.c.id, catalog_products.c.name)):
        if product.name != selected["product"] and any(_mentions(question, term) for term in product):
            return True
    editions = db.execute(
        select(catalog_editions.c.id, catalog_editions.c.name, catalog_products.c.name.label("product"))
        .select_from(catalog_editions.join(catalog_products))
    )
    return any(
        edition.id != selected["id"] and (
            _mentions(question, edition.id)
            or edition.product == selected["product"] and _mentions(question, edition.name)
        )
        for edition in editions
    )


def _edition_corpus(db, edition_id: str) -> list[dict]:
    docs = db.scalars(
        select(KnowledgeDoc).join(knowledge_editions)
        .where(knowledge_editions.c.edition_id == edition_id, knowledge._active_document())
        .order_by(KnowledgeDoc.id)
    ).all()
    return [doc.to_dict() for doc in docs]


def preview_upload(query: str, edition_id: str, request: IngestRequest) -> dict:
    fingerprint = ingest.content_fingerprint(request.title, request.content)
    with database.SessionLocal() as db:
        scope = validate_editions(db, request.edition_ids or [])
        existing = db.query(KnowledgeDoc).filter_by(fingerprint=fingerprint).first()
        existing_id = existing.id if existing else None
        if existing_id:
            ingest.require_existing_scope(db, existing_id, request.edition_ids)
    if existing_id:
        return preview_edition(query, edition_id, existing_id)

    document_id = "k-preview-" + fingerprint[:32]
    candidate = {
        "id": document_id, "title": request.title, "kind": request.kind, "content": request.content,
        "keywords": ingest.document_keywords(request.title, request.keywords),
    } if edition_id in scope else None
    return preview_edition(query, edition_id, document_id, candidate)


def _requests_handoff(question: str) -> bool:
    return any(term in question for term in ("转人工", "人工客服", "联系客服"))


def _catalog_edition(db, edition_id: str):
    edition = db.execute(
        select(catalog_editions.c.id, catalog_editions.c.name, catalog_products.c.name.label("product"))
        .select_from(catalog_editions.join(catalog_products)).where(catalog_editions.c.id == edition_id)
    ).mappings().one_or_none()
    if edition is None:
        raise ValueError("版本不存在，请刷新产品目录")
    return edition


def preview_edition(
    query: str, edition_id: str, document_id: str, candidate: dict | None = None, *, replaces: str | None = None,
) -> dict:
    """预览上传资料的检索命中情况。"""
    with database.SessionLocal() as db:
        edition = _catalog_edition(db, edition_id)
        outside = _out_of_scope(db, query, edition)
        handoff = not outside and _requests_handoff(query)
        corpus = [] if outside or handoff else _edition_corpus(db, edition_id)
    if not (outside or handoff):
        corpus = _PreviewEvidence(candidate, replaces).apply(corpus)
    hits, mode = _search_evidence(query, corpus, _error_code(query))
    return {
        "edition_id": edition_id, "outside_edition": outside, "handoff_requested": handoff, "retrieval_mode": mode,
        "matched": any(hit["id"] == document_id for hit in hits), "knowledge_id": document_id,
        "items": [{"id": hit["id"], "title": hit["title"]} for hit in hits],
    }


def preview_answer(
    query: str, edition_id: str, document_id: str, candidate: dict | None = None, *, replaces: str | None = None,
) -> dict:
    """模拟持有指定版本的客户，临时加入尚未发布的资料。"""
    result = _answer("", query, edition_id, "", preview=_PreviewEvidence(candidate, replaces))
    reason = result.trace[0].get("reason")
    return {
        "edition_id": edition_id, "outside_edition": reason == "outside_edition",
        "handoff_requested": reason == "handoff_requested", "retrieval_mode": result.retrieval_mode,
        "matched": any(source["id"] == document_id for source in result.sources), "knowledge_id": document_id,
        "items": [{"id": source["id"], "title": source["title"]} for source in result.sources],
        "reply": result.reply, "suggest_ticket": result.suggest_ticket,
    }


_STEP_NUMBER = r"(?:[一二三四五六七八九十两]|[1-9][0-9]?)"
_FOLLOW_UP_ENDING = r"(?:呢|是什么|(?:应?该)?怎么(?:办|做|操作|处理|解决))?"
_ADVANCE = r"(?:然后|接下来|下[一1]?步)"
_COMPLETED = r"(?:完成|做完)了?"
_FAILURE = r"(?:不行|没用|没有用|没解决|未解决|失败|报错)"
_FOLLOW_UP = re.compile(
    r"(?:(?:那|请问)\s*)?"
    rf"(?:(?P<retry>(?:(?:还是|仍然|依然|仍|依旧)\s*{_FAILURE}"
    rf"(?:\s*[:：]?\s*[a-z]*\d[\w.-]{{0,23}})?|{_FAILURE}))"
    rf"|第\s*(?P<ordinal>{_STEP_NUMBER})\s*步{_FOLLOW_UP_ENDING}"
    rf"|(?:我\s*)?(?:(?:已(?:经)?|刚)\s*)?"
    rf"(?:{_COMPLETED}\s*第\s*(?P<completed_before>{_STEP_NUMBER})\s*步"
    rf"|第\s*(?P<completed_after>{_STEP_NUMBER})\s*步\s*(?:已(?:经)?\s*)?{_COMPLETED})"
    rf"(?:\s*[,。]?\s*{_ADVANCE}{_FOLLOW_UP_ENDING})?"
    rf"|(?P<relative>{_ADVANCE}|上[一1]?步|这[一1]?步){_FOLLOW_UP_ENDING})"
)
_STEP_LINE = re.compile(
    rf"^[ \t]*(?:#{{1,6}}[ \t]+)?"
    rf"(?:第[ \t]*({_STEP_NUMBER})[ \t]*步|步骤[ \t]*({_STEP_NUMBER})(?![0-9])"
    rf"|({_STEP_NUMBER})[.)、])"
)
_CHINESE_STEPS = dict(zip("一二三四五六七八九十两", (1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 2)))
_EXCERPT_LENGTH = 500
_PASSAGE_MAX_BYTES = 4096
_PASSAGE_PROBE_BYTES = 24
_PASSAGE_CONTEXT_BYTES = 128
_ERROR_IDENTIFIER = r"[a-z]*[0-9][a-z0-9]*(?:[._-][a-z0-9]+)*"
_STANDALONE_IDENTIFIER = rf"(?:(?=[a-z]){_ERROR_IDENTIFIER}|[0-9]{{3,}})"
_CURRENT_MENTION = r"(?:现在|目前|当前|这次|而是|\bnow\b)"
_ERROR_NEGATION = r"(?:不是|并非|不再(?:是)?|没有)"
_ERROR_CODE = re.compile(
    rf"(?P<current>{_CURRENT_MENTION}\s*(?:又|还|仍然|仍|还是)?\s*(?:提示|出现|显示)?\s*)?"
    rf"(?P<negated>{_ERROR_NEGATION}\s*)?"
    r"(?P<label>报错|错误代码|错误码|error\s+code|失败(?=\s*[:#]?\s*e[0-9]{3,}(?![a-z0-9])))\s*[了是为]?\s*[:#]?\s*[\x60'\"(]?\s*"
    rf"(?P<code>{_ERROR_IDENTIFIER})(?![a-z0-9])"
)
_CORRECTED_ERROR_CODE = re.compile(
    rf"{_CURRENT_MENTION}\s*(?:(?P<transition>变成|变为|改为)|(?:显示|是)|"
    rf"{_ERROR_NEGATION}\s*{_ERROR_IDENTIFIER}\s*[,、]?\s*(?:而是|是))"
    rf"\s*[:#]?\s*[\x60'\"(]?\s*(?P<code>{_STANDALONE_IDENTIFIER})(?![a-z0-9]|[._-][a-z0-9])"
)
_RETRACTED_ERROR_CODE = re.compile(
    rf"{_CURRENT_MENTION}\s*{_ERROR_NEGATION}\s*(?P<code>{_STANDALONE_IDENTIFIER})(?![a-z0-9]|[._-][a-z0-9])"
)
_BARE_ERROR_CODE = re.compile(
    rf"(?:{_CURRENT_MENTION}\s*是\s*)?[\x60'\"(]?\s*(?P<code>{_STANDALONE_IDENTIFIER})[\x60'\"。!?)]*"
)
_LISTED_ERROR_CODE = re.compile(
    r"\s*[\x60'\")]*\s*(?P<separator>[/,、]|或者|或|和|与|\bor\b|\band\b)\s*"
    rf"[\x60'\"(]?\s*(?P<code>{_STANDALONE_IDENTIFIER})(?![a-z0-9]|[._-][a-z0-9])"
)
_MARKDOWN_HEADING = re.compile(r"(?m)^ {0,3}(#{1,6})[ \t]+([^\r\n]+)")
_PASSAGE_WORD = re.compile(r"[a-z0-9]+|[\u4e00-\u9fff]{2,}")


def _match_follow_up(question: str) -> re.Match[str] | None:
    normalized = unicodedata.normalize("NFKC", question).casefold().strip().rstrip("!?。！？. ").strip()
    return _FOLLOW_UP.fullmatch(normalized)


def _history_sources(raw: str | None) -> list[dict]:
    try:
        sources = json.loads(raw or "[]")
    except ValueError:
        return []
    if not isinstance(sources, list):
        return []
    return [source for source in sources
            if isinstance(source, dict) and isinstance(source.get("id"), str) and source["id"]]


@dataclass
class FollowUpContext:
    question: str
    primary_source: str
    seen: set[str]
    seen_procedures: dict[str, set[str]]
    code: re.Pattern[str] | None
    step: int | None
    procedure_id: str


def _follow_up_context(
    db, user_id: str, conversation_id: str, edition_id: str,
) -> FollowUpContext | None:
    if not conversation_id:
        return None
    question = aliased(Message)
    turns = db.execute(
        select(AnswerContext.edition_id, AnswerContext.sources, question.content)
        .select_from(Message)
        .join(Conversation, Conversation.id == Message.conversation_id)
        .outerjoin(AnswerContext, AnswerContext.message_id == Message.id)
        .outerjoin(question, (question.id == AnswerContext.question_message_id)
                   & (question.conversation_id == Message.conversation_id) & (question.role == "user"))
        .where(Conversation.id == conversation_id, Conversation.user_id == user_id, Message.role == "assistant")
        .order_by(Message.at.desc(), Message.id.desc()).limit(32)
    )
    seen: set[str] = set()
    seen_procedures: dict[str, set[str]] = {}
    primary_source = ""
    code = None
    previous_step = None
    procedure_id = ""
    retry_since_step = False
    for prior_edition, sources, content in turns:
        if prior_edition != edition_id or not content or not content.strip():
            break
        references = _history_sources(sources)
        for source in references:
            saved = source.get("procedure_id")
            seen_procedures.setdefault(source["id"], set()).add(saved if isinstance(saved, str) else "")
        prior = _match_follow_up(content)
        if not primary_source and prior and prior["retry"]:
            retry_since_step = True
        if references and not primary_source:
            primary_source = references[0]["id"]
            saved_procedure = references[0].get("procedure_id")
            if isinstance(saved_procedure, str):
                procedure_id = saved_procedure
            if prior and not retry_since_step:
                recorded = references[0].get("step_number")
                if type(recorded) is int and 1 <= recorded <= 99:
                    previous_step = recorded
                elif prior["ordinal"]:  # Older saved answers did not include the step in their citation.
                    previous_step = _step_number(prior["ordinal"])
        if references and code is None:
            code, _ = _reported_error(content)
        seen.update(source["id"] for source in references)
        if prior:
            continue
        # 最近的独立问题即使没有命中，也已开启新的排查主题。
        if references:
            return FollowUpContext(content.strip()[:600], primary_source, seen, seen_procedures,
                                   code, previous_step, procedure_id)
        break
    return None


def _step_number(value: str) -> int:
    return int(value) if value.isascii() else _CHINESE_STEPS[value]


def _numbered_line(line: str) -> int | None:
    match = _STEP_LINE.match(unicodedata.normalize("NFKC", line))
    return _step_number(next(value for value in match.groups() if value)) if match else None


def _primary_steps(lines: list[str]) -> dict[int, int]:
    numbered = {
        index: ordinal for index, line in enumerate(lines)
        if (ordinal := _numbered_line(line)) is not None
    }
    if not numbered:
        return {}
    indents = {index: len(lines[index]) - len(lines[index].lstrip()) for index in numbered}
    primary_indent = min(indents.values())
    return {index: ordinal for index, ordinal in numbered.items() if indents[index] == primary_indent}


def _requested_step(follow_up: re.Match[str], previous: int | None) -> int | None:
    if follow_up["ordinal"]:
        return _step_number(follow_up["ordinal"])
    completed = follow_up["completed_before"] or follow_up["completed_after"]
    if completed:
        return _step_number(completed) + 1
    if previous is None:
        return None
    relative = follow_up["relative"]
    if relative.startswith("上"):
        return previous - 1
    if relative.startswith("这"):
        return previous
    return previous + 1


def _excerpt(text: str) -> str:
    return text[:_EXCERPT_LENGTH] + ("…" if len(text) > _EXCERPT_LENGTH else "")


def _code_prefix(identifier: str) -> str:
    return re.match(r"[a-z]*", identifier)[0]


def _listed_error_codes(question: str, match: re.Match[str]) -> set[str]:
    codes = {match["code"]}
    end = match.end()
    while listed := _LISTED_ERROR_CODE.match(question, end):
        if listed["separator"] in (",", "、") and _code_prefix(listed["code"]) != _code_prefix(match["code"]):
            break
        if _is_report_count(question, listed):
            break
        codes.add(listed["code"])
        end = listed.end()
    return codes


def _is_report_count(question: str, match: re.Match[str]) -> bool:
    return match["code"].isdigit() and question[match.end():].lstrip().startswith(("次", "回", "条", "个"))


def _exact_error(identifier: str) -> re.Pattern[str]:
    code = re.escape(identifier)
    return re.compile(r"(?<![a-z0-9])(?<![a-z0-9][._-])" + code + r"(?![a-z0-9]|[._-][a-z0-9])")


def _reported_error(question: str) -> tuple[re.Pattern[str] | None, bool]:
    """Choose a uniquely marked current code, or ask when several codes remain."""
    question = unicodedata.normalize("NFKC", question).casefold().strip()
    if bare := _BARE_ERROR_CODE.fullmatch(question):
        return _exact_error(bare["code"]), False
    reported: set[str] = set()
    current: set[str] = set()
    negated: set[str] = set()
    positive_mentions: dict[str, int] = {}
    has_current_report = False
    first_report_end = 0
    for match in _ERROR_CODE.finditer(question):
        if match["label"] == "报错" and _is_report_count(question, match):
            continue
        if not reported:
            first_report_end = match.end()
        codes = _listed_error_codes(question, match)
        if match["negated"]:
            negated.update(codes)
            current.difference_update(codes)
            continue
        negated.difference_update(codes)
        positive_mentions.update(dict.fromkeys(codes, match.start()))
        reported.update(codes)
        if match["current"]:
            has_current_report = True
            current.update(codes)
    if first_report_end:
        prefixes = {_code_prefix(code) for code in reported}
        prefixes.discard("")
        numeric_widths = {len(code) for code in reported if code.isdigit()}
        for retraction in _RETRACTED_ERROR_CODE.finditer(question, first_report_end):
            if positive_mentions.get(retraction["code"], len(question)) < retraction.start():
                negated.add(retraction["code"])
                current.discard(retraction["code"])
        for correction in _CORRECTED_ERROR_CODE.finditer(question, first_report_end):
            identifier = correction["code"]
            prefix = _code_prefix(identifier)
            suffix = question[correction.end():].lstrip()
            compact_transition = correction["transition"] and len(prefix) <= 3 and len(identifier) - len(prefix) <= 5
            same_numeric_format = identifier.isdigit() and len(identifier) in numeric_widths
            measured_value = suffix.startswith(("版", "年", "元", "次", "回", "条", "个", "页", "%"))
            if not measured_value and (prefix in prefixes or same_numeric_format or compact_transition):
                has_current_report = True
                current.update(_listed_error_codes(question, correction))
    candidates = current if has_current_report else reported - negated
    if len(candidates) != 1:
        return None, len(candidates) > 1 or bool(negated)
    return _exact_error(next(iter(candidates))), False


def _contains_code(text: str, code: re.Pattern[str]) -> bool:
    return bool(code.search(unicodedata.normalize("NFKC", text).casefold()))


def _error_code(question: str) -> re.Pattern[str] | None:
    code, needs_confirmation = _reported_error(question)
    # The upload search preview has no conversational clarification state.
    return re.compile(r"(?!)") if needs_confirmation else code


def _search_evidence(query: str, corpus: list[dict], code: re.Pattern[str] | None) -> tuple[list[dict], str]:
    if code:
        corpus = [doc for doc in corpus if _contains_code(doc["title"], code) or _contains_code(doc["content"], code)]
        query = unicodedata.normalize("NFKC", query)
        named = [doc for doc in corpus if _contains_code(doc["title"], code) or _error_sections(doc["content"], code)]
        if named:
            corpus = named
        else:
            older_codes = [_exact_error(match["code"]) for match in _ERROR_CODE.finditer(query.casefold())
                           if not code.fullmatch(match["code"])]
            corpus = [doc for doc in corpus if not any(
                _contains_code(doc["title"], older) or _error_sections(doc["content"], older) for older in older_codes
            )]
        query = _ERROR_CODE.sub(lambda match: match[0] if code.fullmatch(match["code"]) else " ", query.casefold())
    if not corpus:
        return [], "none"
    limit = 3
    hits, mode = knowledge.search_scoped(query, corpus, top_k=limit)
    # An exact code is evidence even when tokenization misses its formatting.
    if code and not hits:
        return corpus[:limit], mode
    return hits, mode


def _passage_terms(text: str) -> set[str]:
    terms = set()
    for word in _PASSAGE_WORD.findall(unicodedata.normalize("NFKC", text).casefold()):
        if word.isascii():
            terms.add(word)
        else:
            terms.update(word[i:i + 2] for i in range(len(word) - 1))
    return terms


@dataclass(frozen=True)
class _Section:
    text: str
    start: int = 0

    def slice(self, start: int, end: int) -> "_Section":
        return _Section(self.text[start:end], self.start + start)

    def strip(self) -> "_Section":
        trimmed = self.text.lstrip()
        return _Section(trimmed.rstrip(), self.start + len(self.text) - len(trimmed))


@dataclass(frozen=True)
class _Excerpt:
    section: _Section
    text: str
    anchor: _Section


def _passage_metadata(content: str, anchor: _Section) -> dict | None:
    excerpt = anchor.text.encode()
    if not excerpt or len(excerpt) > _PASSAGE_MAX_BYTES:
        return None
    document = content.encode()
    start = len(content[:anchor.start].encode())
    end = start + len(excerpt)
    probe = 0
    for byte in excerpt[:_PASSAGE_PROBE_BYTES]:
        probe = (257 * probe + byte + 1) % (1 << 64)
    metadata = {
        "start": start, "end": end, "digest": sha256(excerpt).hexdigest(),
        "document_digest": sha256(document).hexdigest(), "prefix_probe": f"{probe:016x}",
    }
    before = document[max(0, start - _PASSAGE_CONTEXT_BYTES):start]
    after = document[end:end + _PASSAGE_CONTEXT_BYTES]
    for side, neighboring in (("before", before), ("after", after)):
        if neighboring:
            metadata[f"{side}_bytes"] = len(neighboring)
            metadata[f"{side}_digest"] = sha256(neighboring).hexdigest()
    return metadata


def _section_headings(content: str) -> list[re.Match[str]]:
    return [
        heading for heading in _MARKDOWN_HEADING.finditer(content)
        if not _STEP_LINE.match(unicodedata.normalize("NFKC", heading[0]))
    ]


def _error_sections(content: str, code: re.Pattern[str]) -> list[tuple[int, int]]:
    headings = _section_headings(content)
    spans = []
    for index in reversed(range(len(headings))):
        heading = headings[index]
        if not _contains_code(heading[2], code):
            continue
        depth = len(heading[1])
        end = next(
            (other.start() for other in headings[index + 1:] if len(other[1]) <= depth),
            len(content),
        )
        # A more specific matching heading already covers this branch of the manual.
        if not spans or spans[-1][0] >= end:
            spans.append((heading.start(), end))
    return list(reversed(spans))


def _manual_sections(content: str) -> list[tuple[int, int]]:
    headings = _section_headings(content)
    if not headings:
        return [(0, len(content))]
    levels = sorted(len(heading[1]) for heading in headings)
    depth = levels[0]
    if len(levels) > 1 and levels[1] > depth and len(headings[0][1]) == depth:
        # Keep the document title separate while retaining subheadings under each section.
        depth = levels[1]
    boundaries = [0, *(heading.start() for heading in headings if heading.start() and len(heading[1]) <= depth), len(content)]
    return list(zip(boundaries, boundaries[1:]))


def _procedure_sections(section: _Section) -> list[_Section]:
    """Keep consecutive steps together without entering a new numbered procedure."""
    lines = section.text.splitlines(keepends=True)
    steps = _primary_steps(lines)
    if not steps:
        return [section]
    boundaries = [0]
    previous = None
    current_depth = None
    procedure_depth = None
    next_heading = None
    next_sibling = None
    for index, line in enumerate(lines):
        heading = _MARKDOWN_HEADING.match(line)
        if heading and _numbered_line(line) is None:
            current_depth = len(heading[1])
            if next_heading is None:
                next_heading = index
            if next_sibling is None and (procedure_depth is None or current_depth <= procedure_depth):
                next_sibling = index
        ordinal = steps.get(index)
        if ordinal is not None:
            if previous is None:
                procedure_depth = current_depth
            elif next_sibling is not None or ordinal <= previous:
                start = next_sibling if next_sibling is not None else next_heading
                boundaries.append(start if start is not None else index)
                procedure_depth = current_depth
            previous, next_heading, next_sibling = ordinal, None, None
    boundaries.append(len(lines))
    offsets = [0, *accumulate(map(len, lines))]
    return [section.slice(offsets[start], offsets[end]) for start, end in zip(boundaries, boundaries[1:])]


def _passage_sections(content: str, code: re.Pattern[str] | None) -> tuple[list[_Section], bool]:
    document = _Section(content).strip()
    exact = _error_sections(document.text, code) if code else []
    sections = [
        procedure for start, end in exact or _manual_sections(document.text)
        for procedure in _procedure_sections(document.slice(start, end))
    ]
    with_body = [section for section in sections if not _MARKDOWN_HEADING.fullmatch(section.text.strip())]
    return with_body or sections, bool(exact)


def _procedure_id(section: str) -> str:
    return sha256(section.strip().encode()).hexdigest()


def _relevant_passage(content: str, terms: set[str], code: re.Pattern[str] | None) -> _Excerpt:
    sections, named_sections = _passage_sections(content, code)
    passages = [
        (section, section.slice(start, end))
        for section in sections
        for start, end in ingest.chunk_spans(section.text, size=_EXCERPT_LENGTH)
    ]
    if code and not named_sections:
        exact_passages = [item for item in passages if _contains_code(item[1].text, code)]
        passages = exact_passages or passages

    informative_terms = terms - {"报错", "错误", "误码", "error", "code"}

    def rank(item: tuple[_Section, _Section]) -> tuple[int, bool]:
        chunk = item[1].text
        if code and named_sections:
            heading = _MARKDOWN_HEADING.match(chunk)
            if heading and _contains_code(heading[2], code):
                chunk = chunk[heading.end():]
            # The exact heading establishes the topic. Rank the instructions that follow.
            text = code.sub(" ", unicodedata.normalize("NFKC", chunk).casefold())
            has_steps = any(_STEP_LINE.match(line) for line in chunk.splitlines())
            return len(informative_terms & _passage_terms(text)), has_steps
        return len(terms & _passage_terms(chunk)), False

    empty = _Section("")
    section, chunk = max(passages, key=rank, default=(empty, empty))
    score, _ = rank((section, chunk))
    if chunk.text and not (score or code) and (trimmed := section.strip()).text == content.strip():
        return _Excerpt(section, _excerpt(trimmed.text), trimmed.slice(0, _EXCERPT_LENGTH))
    return _Excerpt(section, chunk.text, chunk)


_ERROR_TOPIC_NOISE = re.compile(
    r"请问|怎么(?:办|做|处理|解决|操作)?|如何(?:处理|解决|操作)?|错误(?:代码|码)?|报错了?|故障|排查"
    r"|\b(?:error|code|troubleshooting|the|to|for|and|a|in|of|how|do|i|fix|handle|resolve|please|when|with)\b"
)


def _error_topic_terms(text: str, code: re.Pattern[str]) -> set[str]:
    text = unicodedata.normalize("NFKC", text).casefold()
    return _passage_terms(_ERROR_TOPIC_NOISE.sub(" ", code.sub(" ", text)))


def _procedure_actions(text: str) -> set[str]:
    lines = unicodedata.normalize("NFKC", text).casefold().splitlines()
    return {
        action for index in _primary_steps(lines)
        if (action := _STEP_LINE.sub("", lines[index], count=1).strip(" \t:.-、。"))
    }


def _unseen_error_procedure(
    corpus: list[dict], context: FollowUpContext, code: re.Pattern[str],
) -> tuple[dict, _Excerpt] | None:
    question_terms = _error_topic_terms(context.question, code)
    for doc in corpus:
        visited = context.seen_procedures.get(doc["id"])
        if not visited or "" in visited:
            continue
        sections, exact = _passage_sections(doc["content"], code)
        if not exact:
            continue
        shown_actions = set()
        shared_topics = None
        unseen = []
        for section in sections:
            heading = section.text.splitlines()[0]
            if _procedure_id(section.text) in visited:
                shown_actions.update(_procedure_actions(section.text))
                topics = _error_topic_terms(heading, code)
                shared_topics = topics if shared_topics is None else shared_topics & topics
            else:
                unseen.append((section, heading))
        if not shared_topics:
            continue
        for section, heading in unseen:
            topics = _error_topic_terms(heading, code)
            if not (_contains_code(heading, code) and shared_topics & topics and question_terms <= topics):
                continue
            if len(_section_headings(section.text)) != 1:
                continue
            # Keep the heading and any conditions before the first complete instruction.
            trimmed = section.strip()
            clipped = len(trimmed.text) > _EXCERPT_LENGTH
            excerpt = trimmed.text[:_EXCERPT_LENGTH].rpartition("\n")[0] if clipped else trimmed.text
            if _procedure_actions(excerpt) - shown_actions:
                return doc, _Excerpt(section, excerpt + ("…" if clipped else ""), trimmed.slice(0, len(excerpt)))
    return None


def _cited_procedure(content: str, context: FollowUpContext, code: re.Pattern[str] | None) -> _Section:
    if not context.procedure_id:
        return _relevant_passage(content, _passage_terms(context.question), code).section
    sections, _ = _passage_sections(content, code)
    return next((section for section in sections if _procedure_id(section.text) == context.procedure_id), _Section(""))


def _numbered_step(section: _Section, ordinal: int) -> _Excerpt | None:
    lines = section.text.splitlines(keepends=True)
    steps = _primary_steps(lines)
    for position, number in steps.items():
        if number != ordinal:
            continue
        offsets = [0, *accumulate(map(len, lines))]
        first = section.slice(offsets[position], offsets[position + 1]).strip()
        parts = [first.text]
        for index in range(position + 1, min(position + 13, len(lines))):
            continuation = lines[index]
            candidate = unicodedata.normalize("NFKC", continuation)
            if index in steps or candidate.lstrip().startswith("#"):
                break
            parts.append(continuation.rstrip())
        text = "\n".join(parts).strip()
        shown = text[:_EXCERPT_LENGTH]
        start = first.start - section.start
        if section.text.startswith(shown, start):
            anchor = section.slice(start, start + len(shown))
        else:
            # Line endings or trailing whitespace changed in the reply. Keep a verbatim line from this step.
            anchor = first.slice(0, len(shown))
            remaining = len(shown) - len(first.text) - 1
            for index, part in enumerate(parts[1:], position + 1):
                if remaining <= 0:
                    break
                line = section.slice(offsets[index], offsets[index] + min(remaining, len(part))).strip()
                if len(line.text) > len(anchor.text):
                    anchor = line
                remaining -= len(part) + 1
        return _Excerpt(section, _excerpt(text), anchor)
    return None


def answer(user_id: str, question: str, edition_id: str, conversation_id: str = "") -> ProductReply:
    return _answer(user_id, question, edition_id, conversation_id)


def _answer(
    user_id: str, question: str, edition_id: str, conversation_id: str, *, preview: _PreviewEvidence | None = None,
) -> ProductReply:
    def stop(reason, message, handoff=False, *, authorized_edition=""):
        return ProductReply(message, [], handoff, [{"kind": "stopped", "reason": reason}], edition_id=authorized_edition)

    if user_id == "anonymous":
        return stop("login_required", "请登录后查询已购产品。")
    with database.SessionLocal() as db:
        if preview:
            selected = _catalog_edition(db, edition_id)
        else:
            purchased = purchased_editions(db, user_id, time.time())
            if not purchased:
                return stop("no_entitlement", "当前账号没有处于服务期内的已授权产品。", True)
            if not edition_id and len(purchased) > 1:
                return stop("select_edition", "请先在对话顶部选择要咨询的产品和版本。")
            selected = next((item for item in purchased if item["id"] == edition_id), None) if edition_id else purchased[0]
        if selected is None or _out_of_scope(db, question, selected):
            return stop("outside_edition", "我只能回答服务期内、当前所选产品与版本的问题。请核对问题或切换已购产品。")
        authorized_edition = selected["id"]
        if _requests_handoff(question):
            return stop("handoff_requested", "可以提交人工工单，由客服继续处理。", True,
                        authorized_edition=authorized_edition)
        reported_code, needs_confirmation = _reported_error(question)
        if needs_confirmation:
            return stop("confirm_error_code", "请告诉我当前屏幕出现的是哪个错误码，我会按这个报错查找解法。",
                        authorized_edition=authorized_edition)
        follow_up = _match_follow_up(question)
        retry = follow_up is not None and follow_up["retry"] is not None
        requested_step = None
        context = None
        if follow_up:
            context = _follow_up_context(db, user_id, conversation_id, authorized_edition)
            if not context:
                message = ("请补充正在排查的功能、已尝试的步骤及完整报错，或提交人工工单继续排查。"
                           if retry else "请补充正在排查的功能、卡在哪一步或具体报错，我会继续查找解法。")
                return stop("needs_follow_up_context", message, retry, authorized_edition=authorized_edition)
            if not retry:
                requested_step = _requested_step(follow_up, context.step)
                if requested_step is None:
                    return stop("needs_step_position", "你刚完成了哪一步？可以告诉我步骤编号或画面上的报错。",
                                authorized_edition=authorized_edition)
                if requested_step < 1:
                    return stop("first_documented_step", "上一条引用的是第 1 步。你可以问“这一步怎么做”，或描述你卡住的位置。",
                                authorized_edition=authorized_edition)
        corpus = _edition_corpus(db, authorized_edition)
        if preview:
            corpus = preview.apply(corpus)

    code = reported_code or (context.code if context else None)
    steps = {}
    if requested_step and context:
        steps = {doc["id"]: step for doc in corpus if doc["id"] == context.primary_source
                 and (step := _numbered_step(_cited_procedure(doc["content"], context, code), requested_step))}
        corpus = [doc for doc in corpus if doc["id"] in steps]
    candidates = [doc for doc in corpus if doc["id"] not in context.seen] if retry and context else corpus
    query = f"{context.question}\n{question}" if context else question
    terms = _passage_terms(query)
    hits, mode = _search_evidence(query, candidates, code)
    alternative = None
    if not hits and retry and context and code:
        next_procedure = _unseen_error_procedure(corpus, context, code)
        if next_procedure:
            doc, alternative = next_procedure
            hits, mode = [doc], "keyword"
    if not hits:
        if requested_step:
            if follow_up and not follow_up["ordinal"]:
                return stop("requested_step_not_found",
                            f"最近的排查资料中找不到可引用的第{requested_step}步。如果问题还没解决，可以描述现在的结果，或提交人工工单。",
                            True, authorized_edition=authorized_edition)
            return stop("requested_step_not_found", f"最近的排查资料中找不到可引用的第{requested_step}步。请告诉我你在看哪份说明，或描述当前界面。",
                        authorized_edition=authorized_edition)
        if retry:
            return stop("no_new_evidence", "暂无可引用的新解法。请补充已尝试的步骤及完整报错，或提交人工工单继续排查。", True,
                        authorized_edition=authorized_edition)
        return stop("no_evidence", "当前版本的资料里没有找到可引用的解法。您可以补充具体报错，或提交人工工单。", True,
                    authorized_edition=authorized_edition)
    registry = citations.SourceRegistry()
    source_metadata = {}

    def register(hit, excerpt):
        metadata = {"procedure_id": _procedure_id(excerpt.section.text)}
        if requested_step:
            metadata["step_number"] = requested_step
        if not preview and (passage := _passage_metadata(hit["content"], excerpt.anchor)):
            metadata["passage"] = passage
        source_metadata[hit["id"]] = metadata
        return citations.build_prompt_items([{**hit, "content": excerpt.text}], registry)[0]

    evidence = []
    for hit in hits:
        if requested_step:
            excerpt = steps[hit["id"]]
        else:
            excerpt = alternative or _relevant_passage(hit["content"], terms, code)
        evidence.append(register(hit, excerpt))
    blocks = [f"《{item['title']}》\n{item['content']}" for item in evidence]
    if requested_step:
        intro = f"以下是 {selected['product']} · {selected['name']} 排查资料中的第{requested_step}步："
    elif retry:
        intro = f"以下是 {selected['product']} · {selected['name']} 尚未展示的排查资料："
    else:
        intro = f"以下是 {selected['product']} · {selected['name']} 的相关资料摘录："
    stage = "contextual_scoped_retrieval" if context else "scoped_retrieval"

    def sources():
        return [{**source, **source_metadata[source["id"]]} for source in citations.public_sources(registry)]

    reply = ProductReply(
        intro + "\n\n" + "\n\n".join(blocks), sources(), False,
        [{"kind": "observe", "count": len(hits), "stage": stage}], mode, authorized_edition,
    )
    # 草稿预览不外发。无模型配置时仍可使用原有的资料摘录。
    if preview or not os.getenv("DEEPSEEK_API_KEY", "").strip():
        return reply

    def supplement(keywords: str) -> list[dict]:
        # 复用首检的授权快照、错误码和重试排除集。一个句柄只指向一个流程。
        extra, _ = _search_evidence(keywords, candidates, code)
        more_terms = _passage_terms(keywords)
        return [
            register(doc, _relevant_passage(doc["content"], more_terms, code))
            for doc in extra if doc["id"] not in source_metadata
        ]

    instruction = "给出简短、可验证的排查建议。"
    if requested_step:
        instruction = f"只解释第{requested_step}步，不要扩展到其他步骤。"
    elif retry:
        instruction = "用户反馈上次方案无效，只介绍本轮新查到的方案。"
    generated = scoped_agent.generate(
        question, scope=f"{selected['product']} · {selected['name']}",
        original_question=context.question if context else "", instruction=instruction,
        knowledge=evidence, registry=registry, search=None if requested_step or alternative else supplement,
    )
    reply.trace.extend(generated.trace)
    reply.terminal, reply.model = generated.terminal, generated.model
    if generated.text:
        by_handle = {item["handle"]: item for item in sources()}
        reply.reply = generated.text
        reply.sources = [by_handle[handle] for handle in generated.handles]
    return reply
