-- name: ObjectsWillStore :exec
insert into unused_objects (name, delete_after) values (@name, now() + interval '1 hour')
on conflict (name) do update set delete_after = excluded.delete_after;

-- name: ObjectsForget :exec
delete from unused_objects where name = @name;

-- name: ObjectsUnused :many
select name from unused_objects where delete_after <= now() limit 20;

-- name: ObjectsCoverInRow :one
select key, image from covers where image is not null limit 1;

-- name: ObjectsProfileImageInRow :one
select key, image from profile_images where image is not null limit 1;

-- name: ObjectsEmptyCover :execrows
update covers set image = null where key = @key and image is not null;

-- name: ObjectsEmptyProfileImage :execrows
update profile_images set image = null where key = @key and image is not null;
