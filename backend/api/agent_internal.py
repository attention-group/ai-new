"""Go 对话服务使用的内部 Agent 接口。"""

import hmac
import os

from fastapi import APIRouter, Depends, Header, HTTPException
from pydantic import BaseModel, Field

from backend.api.agent_stream import stream_response
from backend.api.ratelimit import enforce_chat_rate
from backend.services import chat, product_access

agent_router = APIRouter(prefix="/internal/agent", include_in_schema=False)


def require_agent_token(x_agent_token: str = Header(default="")) -> None:
    expected = os.getenv("AGENT_INTERNAL_TOKEN", "").strip()
    if not expected or not hmac.compare_digest(x_agent_token.encode(), expected.encode()):
        raise HTTPException(status_code=403, detail="无权访问 Agent 内部接口")


class HistoryMessage(BaseModel):
    role: str
    content: str


class AgentRequest(BaseModel):
    user_id: str
    message: str
    history: list[HistoryMessage] = Field(max_length=8)


@agent_router.post("/reply", dependencies=[Depends(require_agent_token)])
def reply(req: AgentRequest):
    enforce_chat_rate(req.user_id)
    text, sources, suggest, step, (summary, _) = chat.generate_reply(
        req.user_id, req.message, [item.model_dump() for item in req.history],
    )
    return {
        "reply": text, "sources": sources, "suggest_ticket": suggest,
        "trace": summary.to_dict()["events"], "terminal": summary.to_dict().get("terminal", ""), "tried_step": step,
        "model": os.getenv("DEEPSEEK_MODEL", "deepseek-chat"),
        "retrieval_mode": os.getenv("RETRIEVAL_MODE", "keyword"),
    }


@agent_router.post("/stream", dependencies=[Depends(require_agent_token)])
def stream(req: AgentRequest):
    enforce_chat_rate(req.user_id)
    messages, sources, suggest = chat.prepare_stream(
        req.user_id, req.message, [item.model_dump() for item in req.history],
    )
    return stream_response(messages, sources, suggest, metadata={
        "model": os.getenv("DEEPSEEK_MODEL", "deepseek-chat"),
        "retrieval_mode": os.getenv("RETRIEVAL_MODE", "keyword"),
    })


class ScopedDocument(BaseModel):
    id: str = Field(min_length=1, max_length=64)
    revision: str = Field(pattern=r"^[a-f0-9]{64}$")
    start_line: int = Field(default=0, ge=0, le=16 << 20)
    end_line: int = Field(default=0, ge=0, le=16 << 20)


class ScopedRequest(BaseModel):
    user_id: str = Field(min_length=1, max_length=255)
    message: str = Field(min_length=1, max_length=10000)
    edition_id: str = Field(default="", max_length=64)
    conversation_id: str = Field(default="", max_length=64)
    document: ScopedDocument | None = None


class ScopedDocumentRequest(ScopedRequest):
    document: ScopedDocument


def _answer_scoped(req: ScopedRequest):
    enforce_chat_rate(req.user_id)
    if req.document is None:
        return product_access.answer(req.user_id, req.message, req.edition_id, req.conversation_id)
    selection = product_access.DocumentSelection(
        req.document.id, req.document.revision, req.document.start_line, req.document.end_line,
    )
    try:
        return product_access.answer(req.user_id, req.message, req.edition_id, req.conversation_id, document=selection)
    except product_access.ConsultationDocumentError as exc:
        raise HTTPException(status_code=409, detail={"code": exc.code}) from exc


@agent_router.post("/scoped/reply", dependencies=[Depends(require_agent_token)])
def scoped_reply(req: ScopedRequest):
    return _answer_scoped(req).to_dict()


@agent_router.post("/scoped/stream", dependencies=[Depends(require_agent_token)])
def scoped_stream(req: ScopedRequest):
    result = _answer_scoped(req)
    return stream_response(
        [], result.sources, result.suggest_ticket, metadata={
            "trace": result.trace, "retrieval_mode": result.retrieval_mode, "terminal": result.terminal, "model": result.model,
            "edition_id": result.edition_id,
        },
        prepared_reply=result.reply,
    )


@agent_router.post("/scoped/document/reply", dependencies=[Depends(require_agent_token)])
def scoped_document_reply(req: ScopedDocumentRequest):
    return scoped_reply(req)


@agent_router.post("/scoped/document/stream", dependencies=[Depends(require_agent_token)])
def scoped_document_stream(req: ScopedDocumentRequest):
    return scoped_stream(req)
