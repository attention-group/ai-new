"""Record chat request IDs and serialize turns within a conversation."""
from alembic import op
import sqlalchemy as sa

from backend.database import DB_TIMESTAMP

revision = "1c2f5a8b90de"
down_revision = "62f03abc4971"
branch_labels = None
depends_on = None


def upgrade():
    if sa.inspect(op.get_bind()).has_table("chat_turn_requests"):
        return
    op.create_table(
        "chat_turn_requests",
        sa.Column("user_id", sa.String(255), primary_key=True),
        sa.Column("request_id", sa.String(64), primary_key=True),
        sa.Column("conversation_id", sa.String(64), sa.ForeignKey("conversations.id", ondelete="CASCADE"), nullable=False),
        sa.Column("fingerprint", sa.String(64), nullable=False),
        sa.Column("owner", sa.String(32), nullable=False),
        sa.Column("lease_until", DB_TIMESTAMP, nullable=False),
        sa.Column("response", sa.JSON(), nullable=True),
    )
    op.create_index("ix_chat_turn_requests_active", "chat_turn_requests", ["conversation_id", "lease_until"])


def downgrade():
    raise RuntimeError("不支持自动回退，以保留会话租约和已提交的问答重放结果。")
