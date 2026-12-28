-- name: CoversHoldUser :exec
-- One writer per user at a time, so two uploads cannot both fit in the last free space.
-- Not `for update`: joining artists refers to the user while this waits for it.
select 1 from users where id = @user_id for no key update;

-- name: CoversStore :exec
insert into covers (user_id, track_id, key, image, size, digest) values (@user_id, @track_id, @key, @image, @size, @digest)
on conflict (user_id, track_id) do update set key = excluded.key, image = excluded.image, size = excluded.size, digest = excluded.digest;

-- name: CoversState :one
select exists(select 1 from covers c where c.user_id = @user_id and c.track_id = @track_id and c.digest = @digest) as same,
  (select coalesce(sum(o.size), 0)::bigint from covers o where o.user_id = @user_id and o.track_id <> @track_id)::bigint as used;
