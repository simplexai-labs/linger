-- +goose Up
-- Canary-only experimental migration (tracked in goose_db_version_canary).
-- Uses idempotent DDL so later promotion into apps/teamhub/migrations/ on main
-- upgrades existing Canary databases without a reset.
CREATE TABLE IF NOT EXISTS chat_layouts (
    tenant_id text NOT NULL,
    actor_id text NOT NULL,
    revision bigint NOT NULL DEFAULT 0 CHECK (revision >= 0),
    PRIMARY KEY (tenant_id, actor_id),
    FOREIGN KEY (actor_id, tenant_id) REFERENCES actors(id, tenant_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS chat_groups (
    tenant_id text NOT NULL,
    actor_id text NOT NULL,
    group_id text NOT NULL,
    name text NOT NULL CHECK (btrim(name) <> ''),
    position bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, actor_id, group_id),
    FOREIGN KEY (tenant_id, actor_id) REFERENCES chat_layouts ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS chat_placements (
    tenant_id text NOT NULL,
    actor_id text NOT NULL,
    room_id text NOT NULL,
    group_id text,
    position bigint NOT NULL,
    PRIMARY KEY (tenant_id, actor_id, room_id),
    FOREIGN KEY (tenant_id, actor_id) REFERENCES chat_layouts ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, actor_id, group_id) REFERENCES chat_groups,
    FOREIGN KEY (room_id, tenant_id) REFERENCES rooms(id, tenant_id) ON DELETE CASCADE
);

-- Threads inherit access from the parent. Losing membership or deleting a
-- Room must hide its placement even if the layout has not been edited since.
CREATE OR REPLACE VIEW chat_layout_rooms AS
SELECT r.tenant_id, m.actor_id, r.id AS room_id
FROM rooms r
JOIN rooms parent ON parent.id = coalesce(r.parent_room_id, r.id) AND parent.deleted_at IS NULL
JOIN active_room_members m ON m.room_id = parent.id AND m.tenant_id = r.tenant_id
WHERE r.deleted_at IS NULL;

-- +goose Down
DROP VIEW IF EXISTS chat_layout_rooms;
DROP TABLE IF EXISTS chat_placements;
DROP TABLE IF EXISTS chat_groups;
DROP TABLE IF EXISTS chat_layouts;
