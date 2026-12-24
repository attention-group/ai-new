"""Record staff claims and acknowledged ticket handoffs."""

import sqlalchemy as sa
from alembic import op

from backend.database import DB_TIMESTAMP

revision = "e1a4c810a623"
down_revision = "d63680ea814d"
branch_labels = None
depends_on = None

TABLE = "ticket_assignment_events"


def upgrade():
    bind = op.get_bind()
    if sa.inspect(bind).has_table(TABLE):
        return
    op.create_table(
        TABLE,
        sa.Column("ticket_id", sa.String(64), sa.ForeignKey("tickets.id", ondelete="CASCADE"), primary_key=True),
        sa.Column("revision", sa.Integer(), primary_key=True),
        sa.Column("request_id", sa.String(64), nullable=False),
        sa.Column("action", sa.String(24), nullable=False),
        sa.Column("actor_id", sa.String(255), nullable=False),
        sa.Column("actor_name", sa.String(32), nullable=False),
        sa.Column("requested_target_id", sa.String(255), nullable=False),
        sa.Column("owner_id", sa.String(255), nullable=False),
        sa.Column("owner_name", sa.String(32), nullable=False),
        sa.Column("target_id", sa.String(255), nullable=False),
        sa.Column("target_name", sa.String(32), nullable=False),
        sa.Column("note", sa.String(500), nullable=False),
        sa.Column("created_at", DB_TIMESTAMP, nullable=False),
        sa.UniqueConstraint("ticket_id", "request_id", name="uq_ticket_assignment_request"),
    )


def downgrade():
    bind = op.get_bind()
    if bind.execute(sa.text("SELECT 1 FROM ticket_assignment_events LIMIT 1")).first():
        raise RuntimeError("Cannot downgrade while ticket assignment history exists")
    op.drop_table(TABLE)
