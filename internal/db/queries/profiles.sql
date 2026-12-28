-- name: ProfilesSamePicture :one
select exists(select 1 from profile_images where user_id = @user_id and kind = @kind and digest = @digest::bytea);

-- name: ProfilesStorePicture :exec
insert into profile_images (user_id, kind, key, image, digest) values (@user_id, @kind, @key, @image, @digest)
on conflict (user_id, kind) do update set key = excluded.key, image = excluded.image, digest = excluded.digest, color = null;
