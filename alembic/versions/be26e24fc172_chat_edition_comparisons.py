"""Keep a customer's two edition-specific first turns together."""

import sqlalchemy as sa
from alembic import op

from backend.database import DB_TIMESTAMP

revision = "be26e24fc172"
down_revision = "d63680ea814d"
branch_labels = None
depends_on = None

TABLE = "chat_edition_comparisons"
INDEX = "ix_chat_edition_comparisons_recent"


def upgrade():
    bind = op.get_bind()
    if not sa.inspect(bind).has_table(TABLE):
        op.create_table(
            TABLE,
            sa.Column("user_id", sa.String(255), primary_key=True),
            sa.Column("id", sa.String(32), primary_key=True),
            sa.Column("question", sa.Text(), nullable=False),
            sa.Column("product", sa.String(100), nullable=False),
            sa.Column("left_edition", sa.String(64), nullable=False),
            sa.Column("right_edition", sa.String(64), nullable=False),
            sa.Column("left_label", sa.String(100), nullable=False),
            sa.Column("right_label", sa.String(100), nullable=False),
            sa.Column("left_request", sa.String(32), nullable=False),
            sa.Column("right_request", sa.String(32), nullable=False),
            sa.Column("left_conversation", sa.String(64), sa.ForeignKey("conversations.id", ondelete="CASCADE")),
            sa.Column("right_conversation", sa.String(64), sa.ForeignKey("conversations.id", ondelete="CASCADE")),
            sa.Column("created_at", DB_TIMESTAMP, nullable=False),
        )
    if INDEX not in {index["name"] for index in sa.inspect(bind).get_indexes(TABLE)}:
        op.create_index(INDEX, TABLE, ["user_id", "created_at", "id"])


def downgrade():
    if op.get_bind().execute(sa.text("SELECT 1 FROM chat_edition_comparisons LIMIT 1")).first():
        raise RuntimeError("Cannot downgrade while saved edition comparisons exist")
    op.drop_table(TABLE)
