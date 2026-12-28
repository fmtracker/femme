-- name: LiveCurrent :many
select u.id as user_id, u.is_private, u.widget_hidden, a.id as artist_id, a.name as artist, t.id as track_id, t.title,
  al.id as album_id, al.title as album, n.client,
  (select null::bigint where false union all select floor(extract(epoch from n.started_at))::bigint) as started_at,
  (select '/v1/art/covers/' || c.key from covers c where c.user_id = n.user_id and c.track_id = n.track_id)::varchar as cover
from users u
left join now_playing n on n.user_id = u.id and n.expires_at > now()
left join tracks t on t.id = n.track_id
left join artists a on a.id = t.artist_id
left join albums al on al.id = n.album_id
where u.id = any(@user_ids::bigint[]);

-- name: LiveLast :many
select u.id as user_id, u.is_private, u.widget_hidden, a.id as artist_id, a.name as artist, t.id as track_id, t.title,
  al.id as album_id, al.title as album, n.client,
  (select null::bigint where false union all select floor(extract(epoch from n.listened_at))::bigint) as started_at,
  (select '/v1/art/covers/' || c.key from covers c where c.user_id = n.user_id and c.track_id = n.track_id)::varchar as cover
from users u
left join lateral (select * from scrobbles where user_id = u.id order by listened_at desc, id desc limit 1) n on true
left join tracks t on t.id = n.track_id
left join artists a on a.id = t.artist_id
left join albums al on al.id = n.album_id
where u.id = any(@user_ids::bigint[]);

-- name: LiveValidTokens :many
select t.id from tokens t join users u on u.id = t.user_id
where t.id = any(@tokens::bigint[]) and (t.expires_at is null or t.expires_at > now()) and u.suspended_at is null;
