-- name: ApiCorrectionsList :many
select id, kind, from_artist, from_title, to_artist, to_title from corrections where user_id = @user_id order by id;

-- name: ApiCorrectionsGet :one
select id, kind, from_artist, from_title, to_artist, to_title from corrections where user_id = @user_id and id = @id;
