-- name: GetChatLayout :one
-- Read the revision and both ordered lists at a single statement snapshot.
SELECT coalesce(l.revision,0)::bigint AS revision,
  coalesce((SELECT jsonb_agg(jsonb_build_object('group_id',g.group_id,'name',g.name) ORDER BY g.position)
    FROM chat_groups g WHERE g.tenant_id=a.tenant_id AND g.actor_id=a.id),'[]')::jsonb AS groups,
  coalesce((SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object('room_id',p.room_id,'group_id',p.group_id)) ORDER BY p.position)
    FROM chat_placements p JOIN chat_layout_rooms v USING (tenant_id,actor_id,room_id)
    WHERE p.tenant_id=a.tenant_id AND p.actor_id=a.id),'[]')::jsonb AS placements
FROM actors a LEFT JOIN chat_layouts l ON l.tenant_id=a.tenant_id AND l.actor_id=a.id
WHERE a.tenant_id=$1 AND a.account_id=$2 AND a.kind='human';

-- name: EnsureChatLayout :exec
INSERT INTO chat_layouts (tenant_id,actor_id) VALUES ($1,$2) ON CONFLICT DO NOTHING;

-- name: AdvanceChatLayout :one
UPDATE chat_layouts SET revision=revision+1
WHERE tenant_id=$1 AND actor_id=$2 AND revision=$3
RETURNING revision;

-- name: ClearChatPlacements :exec
DELETE FROM chat_placements WHERE tenant_id=$1 AND actor_id=$2;

-- name: DeleteOmittedChatGroups :exec
DELETE FROM chat_groups WHERE tenant_id=$1 AND actor_id=$2 AND NOT (group_id=ANY(sqlc.arg(group_ids)::text[]));

-- name: SaveChatGroups :exec
INSERT INTO chat_groups (tenant_id,actor_id,group_id,name,position)
SELECT $1,$2,item->>'group_id',item->>'name',ordinality
FROM jsonb_array_elements(sqlc.arg(groups)::jsonb) WITH ORDINALITY AS entries(item,ordinality)
ON CONFLICT (tenant_id,actor_id,group_id) DO UPDATE
SET name=excluded.name,position=excluded.position,updated_at=now()
WHERE (chat_groups.name,chat_groups.position) IS DISTINCT FROM (excluded.name,excluded.position);

-- name: SaveChatPlacements :execrows
INSERT INTO chat_placements (tenant_id,actor_id,room_id,group_id,position)
SELECT v.tenant_id,v.actor_id,v.room_id,item->>'group_id',ordinality
FROM jsonb_array_elements(sqlc.arg(placements)::jsonb) WITH ORDINALITY AS entries(item,ordinality)
JOIN chat_layout_rooms v ON v.room_id=item->>'room_id'
WHERE v.tenant_id=sqlc.arg(tenant_id) AND v.actor_id=sqlc.arg(actor_id);
