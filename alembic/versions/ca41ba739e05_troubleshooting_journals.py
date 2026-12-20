"""Persist answer-specific troubleshooting journals."""

import sqlalchemy as sa
from alembic import op

from backend.database import DB_TIMESTAMP

revision = "ca41ba739e05"
down_revision = "d63680ea814d"
branch_labels = None
depends_on = None

TABLE = "troubleshooting_journals"


def upgrade():
    if not sa.inspect(op.get_bind()).has_table(TABLE):
        op.create_table(
            TABLE,
            sa.Column("message_id", sa.String(64), sa.ForeignKey("messages.id", ondelete="CASCADE"), primary_key=True),
            sa.Column("revision", sa.Integer(), nullable=False),
            sa.Column("entries", sa.JSON(), nullable=False),
            sa.Column("entry_count", sa.Integer(), nullable=False),
            sa.Column("updated_at", DB_TIMESTAMP, nullable=False),
        )


def downgrade():
    # This revision contains user-authored records with no equivalent in the
    # earlier schema. Reject downgrade before dropping a nonempty journal.
    conn = op.get_bind()
    if conn.execute(sa.text("SELECT 1 FROM troubleshooting_journals LIMIT 1")).first():
        raise RuntimeError("Cannot downgrade while troubleshooting journals exist")
    op.drop_table(TABLE)
