"""Persist customer bookmarks for troubleshooting messages."""
from alembic import op
import sqlalchemy as sa

from backend.database import DB_TIMESTAMP

revision = "d63680ea814d"
down_revision = "1c2f5a8b90de"
branch_labels = None
depends_on = None

table_name = "conversation_saved_messages"
page_index = "ix_conversation_saved_messages_page"


def upgrade():
    bind = op.get_bind()
    if not sa.inspect(bind).has_table(table_name):
        op.create_table(
            table_name,
            sa.Column("user_id", sa.String(255), primary_key=True),
            sa.Column("message_id", sa.String(64), sa.ForeignKey("messages.id", ondelete="CASCADE"), primary_key=True),
            sa.Column("note", sa.String(500), nullable=False),
            sa.Column("saved_at", DB_TIMESTAMP, nullable=False),
        )
    if page_index not in {index["name"] for index in sa.inspect(bind).get_indexes(table_name)}:
        op.create_index(page_index, table_name, ["user_id", "saved_at", "message_id"])


def downgrade():
    op.drop_table(table_name)
