"""Store conversation fork provenance and creation request IDs."""

from alembic import op
import sqlalchemy as sa

from backend.database import DB_TIMESTAMP


revision = "7e64c8a92d1b"
down_revision = "d63680ea814d"
branch_labels = None
depends_on = None


def upgrade() -> None:
    connection = op.get_bind()
    inspector = sa.inspect(connection)
    name = "conversation_forks"
    index_name = "ix_conversation_forks_origin"
    index_columns = ["user_id", "origin_conversation_id", "origin_message_id", "created_at", "conversation_id"]
    columns = (
        sa.Column("user_id", sa.String(255), primary_key=True),
        sa.Column("request_id", sa.String(64), primary_key=True),
        sa.Column("conversation_id", sa.String(64), sa.ForeignKey("conversations.id", ondelete="CASCADE"), nullable=False),
        sa.Column("origin_conversation_id", sa.String(64), nullable=False),
        sa.Column("origin_message_id", sa.String(64), nullable=False),
        sa.Column("edition_id", sa.String(64), nullable=False),
        sa.Column("copied_turns", sa.Integer(), nullable=False),
        sa.Column("context_truncated", sa.Boolean(), nullable=False),
        sa.Column("created_at", DB_TIMESTAMP, nullable=False),
    )
    if not inspector.has_table(name):
        op.create_table(name, *columns, sa.UniqueConstraint("conversation_id", name="uq_conversation_forks_conversation_id"))
        op.create_index(index_name, name, index_columns)
        return

    actual = {column["name"]: column for column in inspector.get_columns(name)}
    foreign_keys = inspector.get_foreign_keys(name)
    migration = op.get_context()
    if (
        set(actual) != {column.name for column in columns}
        or any(
            actual[column.name]["nullable"] != column.nullable
            or migration.impl.compare_type(sa.Column(column.name, actual[column.name]["type"]), column)
            for column in columns
        )
        or inspector.get_pk_constraint(name)["constrained_columns"] != ["user_id", "request_id"]
        or not any(unique["column_names"] == ["conversation_id"] for unique in inspector.get_unique_constraints(name))
        or len(foreign_keys) != 1
        or foreign_keys[0]["constrained_columns"] != ["conversation_id"]
        or foreign_keys[0]["referred_table"] != "conversations"
        or foreign_keys[0]["referred_columns"] != ["id"]
        or foreign_keys[0]["options"].get("ondelete", "").upper() != "CASCADE"
    ):
        raise RuntimeError("conversation_forks 表结构不兼容，请先人工核对。")

    index = next((index for index in inspector.get_indexes(name) if index["name"] == index_name), None)
    if index is None:
        op.create_index(index_name, name, index_columns)
    elif (
        index["column_names"] != index_columns or index["unique"]
        or index.get("dialect_options", {}).get("sqlite_where") is not None
    ):
        raise RuntimeError(f"索引 {index_name} 的定义不兼容，请先人工核对。")


def downgrade() -> None:
    raise RuntimeError("会话分支记录不支持自动回退；请使用升级前的数据库备份。")
