from sqlalchemy import JSON, ForeignKey, Index, String, Text
from sqlalchemy.orm import Mapped, mapped_column

from backend.database import Base, DB_TIMESTAMP


class Conversation(Base):
    __tablename__ = "conversations"

    id: Mapped[str] = mapped_column(String(64), primary_key=True)
    user_id: Mapped[str] = mapped_column(String(255), nullable=False)
    title: Mapped[str] = mapped_column(String(255), default="")
    created_at: Mapped[float] = mapped_column(DB_TIMESTAMP, nullable=False)
    updated_at: Mapped[float] = mapped_column(DB_TIMESTAMP, nullable=False)

    def to_dict(self) -> dict:
        return {
            "id": self.id,
            "user_id": self.user_id,
            "title": self.title,
            "created_at": self.created_at,
            "updated_at": self.updated_at,
        }


class ChatTurnRequest(Base):
    __tablename__ = "chat_turn_requests"
    __table_args__ = (Index("ix_chat_turn_requests_active", "conversation_id", "lease_until"),)

    user_id: Mapped[str] = mapped_column(String(255), primary_key=True)
    request_id: Mapped[str] = mapped_column(String(64), primary_key=True)
    conversation_id: Mapped[str] = mapped_column(ForeignKey("conversations.id", ondelete="CASCADE"), nullable=False)
    fingerprint: Mapped[str] = mapped_column(String(64), nullable=False)
    owner: Mapped[str] = mapped_column(String(32), nullable=False)
    lease_until: Mapped[float] = mapped_column(DB_TIMESTAMP, nullable=False)
    response: Mapped[dict | None] = mapped_column(JSON(none_as_null=True), nullable=True)


class ChatEditionComparison(Base):
    __tablename__ = "chat_edition_comparisons"
    __table_args__ = (Index("ix_chat_edition_comparisons_recent", "user_id", "created_at", "id"),)

    user_id: Mapped[str] = mapped_column(String(255), primary_key=True)
    id: Mapped[str] = mapped_column(String(32), primary_key=True)
    question: Mapped[str] = mapped_column(Text)
    product: Mapped[str] = mapped_column(String(100))
    left_edition: Mapped[str] = mapped_column(String(64))
    right_edition: Mapped[str] = mapped_column(String(64))
    left_label: Mapped[str] = mapped_column(String(100))
    right_label: Mapped[str] = mapped_column(String(100))
    left_request: Mapped[str] = mapped_column(String(32))
    right_request: Mapped[str] = mapped_column(String(32))
    left_conversation: Mapped[str | None] = mapped_column(ForeignKey("conversations.id", ondelete="CASCADE"))
    right_conversation: Mapped[str | None] = mapped_column(ForeignKey("conversations.id", ondelete="CASCADE"))
    created_at: Mapped[float] = mapped_column(DB_TIMESTAMP)


class ConversationCreationLock(Base):
    __tablename__ = "conversation_creation_locks"

    user_id: Mapped[str] = mapped_column(String(255), primary_key=True)


class Message(Base):
    __tablename__ = "messages"
    __table_args__ = (Index("ix_messages_conversation_role_at_id", "conversation_id", "role", "at", "id"),)

    id: Mapped[str] = mapped_column(String(64), primary_key=True)
    conversation_id: Mapped[str] = mapped_column(String(255), nullable=False)
    role: Mapped[str] = mapped_column(String(255), nullable=False)  # user / assistant
    # 消息正文可能远超 VARCHAR(255)，MySQL 下必须显式声明为 Text
    content: Mapped[str] = mapped_column(Text, nullable=False)
    at: Mapped[float] = mapped_column(DB_TIMESTAMP, nullable=False)

    def to_dict(self) -> dict:
        return {
            "id": self.id,
            "conversation_id": self.conversation_id,
            "role": self.role,
            "content": self.content,
            "at": self.at,
        }


class ConversationSavedMessage(Base):
    __tablename__ = "conversation_saved_messages"
    __table_args__ = (Index("ix_conversation_saved_messages_page", "user_id", "saved_at", "message_id"),)

    user_id: Mapped[str] = mapped_column(String(255), primary_key=True)
    message_id: Mapped[str] = mapped_column(
        String(64), ForeignKey("messages.id", ondelete="CASCADE"), primary_key=True
    )
    note: Mapped[str] = mapped_column(String(500), nullable=False)
    saved_at: Mapped[float] = mapped_column(DB_TIMESTAMP, nullable=False)


class TriedStep(Base):
    __tablename__ = "tried_steps"

    id: Mapped[str] = mapped_column(String(64), primary_key=True)
    user_id: Mapped[str] = mapped_column(String(255), nullable=False)
    step: Mapped[str] = mapped_column(String(255), nullable=False)
    at: Mapped[float] = mapped_column(DB_TIMESTAMP, nullable=False)

    def to_dict(self) -> dict:
        return {"id": self.id, "user_id": self.user_id, "step": self.step, "at": self.at}
