-- name: LovesTouchUser :exec
update users set taste_dirty = true where id = @user_id;

-- name: LovesAdd :exec
insert into loves (user_id, kind, item_id, loved_at) values (@user_id, @kind, @item_id, coalesce(to_timestamp(sqlc.narg('loved_at')::bigint), now())) on conflict do nothing;

-- name: LovesRemove :exec
delete from loves where user_id = @user_id and kind = @kind and item_id = @item_id;
